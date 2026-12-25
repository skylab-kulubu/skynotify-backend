-- A send made by hand may go to the people's inboxes (inbox_items) too, or
-- only there (docs/inbox.md, "Elle gönderim").
--
-- mail_tasks: channels says where the send goes (email, inbox); inbox is the
-- text its items carry ({title, summary, link}), emptied with the send's
-- content; inbox_counts what was written ({written, skipped}), kept after the
-- items expire.
--
-- inbox_items: an item belongs to a notification or to a send, never both.
-- The two checks and the foreign key are validated in 20261223180100, and one
-- item a person a send is held by the index of 20261223180200.
--
-- mail_task_status(): a send that wrote no mail and did write items reads
-- sent. One with mail reads by its recipients, as before.
--
-- Expand only: an image from before writes neither column, so its sends are
-- e-mail, and reads an item without a notification as any other (it lists
-- the item's own type, text and link).
SET lock_timeout = '5s';

ALTER TABLE mail_tasks
    ADD COLUMN channels     TEXT[] NOT NULL DEFAULT '{email}',
    ADD COLUMN inbox        JSONB,
    ADD COLUMN inbox_counts JSONB,
    ADD CONSTRAINT mail_tasks_channels
        CHECK (cardinality(channels) > 0 AND channels <@ '{email,inbox}'::text[]) NOT VALID;

COMMENT ON COLUMN mail_tasks.channels IS
    'Where the send goes: email, inbox (the people''s in-app inbox), or both.';
COMMENT ON COLUMN mail_tasks.inbox IS
    'The text of the send''s inbox items: {title, summary, link}; NULL without the inbox channel, and once the send''s content is cleared.';
COMMENT ON COLUMN mail_tasks.inbox_counts IS
    'How many inbox items the send wrote and whom it skipped, by why: {written, skipped}; NULL until they are written.';

-- squawk-ignore ban-drop-not-null -- the image of before scans a NULL notification_id into a UUID as zero and never shows it
ALTER TABLE inbox_items ALTER COLUMN notification_id DROP NOT NULL;
ALTER TABLE inbox_items
    ADD COLUMN task_id UUID;
ALTER TABLE inbox_items
    ADD CONSTRAINT inbox_items_task_id_fkey
        FOREIGN KEY (task_id) REFERENCES mail_tasks (id) ON DELETE CASCADE NOT VALID,
    ADD CONSTRAINT inbox_items_one_source
        CHECK (num_nonnulls(notification_id, task_id) = 1) NOT VALID;

COMMENT ON COLUMN inbox_items.task_id IS
    'The send made by hand the item belongs to; NULL for a notification''s item.';

CREATE OR REPLACE FUNCTION mail_task_status(for_task UUID) RETURNS TEXT
    LANGUAGE sql
    STABLE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE
           WHEN EXISTS (SELECT 1
                        FROM mail_queue
                        WHERE task_id = for_task
                          AND status = 'failed'
                          AND COALESCE(error, '') NOT LIKE 'reserved\_domain:%'
                          AND COALESCE(error, '') NOT LIKE 'suppressed:%'
                          AND COALESCE(error, '') NOT IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled'))
               THEN 'failed'
           WHEN EXISTS (SELECT 1 FROM mail_queue WHERE task_id = for_task AND status IN ('pending', 'processing'))
               THEN 'sending'
           WHEN EXISTS (SELECT 1 FROM mail_queue WHERE task_id = for_task AND status = 'sent')
               THEN 'sent'
           WHEN EXISTS (SELECT 1 FROM mail_queue WHERE task_id = for_task)
               THEN 'failed'
           ELSE COALESCE((SELECT CASE
                                     WHEN mt.schedule_state IN ('scheduled', 'firing') THEN 'scheduled'
                                     WHEN mt.schedule_state = 'fire_failed' THEN 'fire_failed'
                                     WHEN mt.schedule_state = 'cancelled' THEN 'cancelled'
                                     WHEN COALESCE((mt.inbox_counts ->> 'written')::int, 0) > 0 THEN 'sent'
                                     WHEN COALESCE(mt.fired_at, mt.created_at) > now() - INTERVAL '1 minute' THEN 'sending'
                                     END
                          FROM mail_tasks mt
                          WHERE mt.id = for_task), 'failed')
           END
$$;

RESET lock_timeout;
