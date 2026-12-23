-- Two people may edit one scheduled send. mail_tasks.schedule_revision counts
-- its edits, from 1: an edit names the revision it was made from, and is
-- refused when the send has changed since.
--
-- mail_task_status(): a scheduled send cancelled before its time reads
-- cancelled, not failed: nothing went wrong with it. One cancelled after it
-- went out reads by its recipients, as any send does.
--
-- Expand only: a NOT NULL column with a constant default is a catalog change,
-- and an image from before neither reads nor writes it.
SET lock_timeout = '5s';

ALTER TABLE mail_tasks
    ADD COLUMN schedule_revision INTEGER NOT NULL DEFAULT 1;

COMMENT ON COLUMN mail_tasks.schedule_revision IS
    'How many times a scheduled send was written, its edits included: what PATCH /mail_tasks/{id}/schedule compares revision with.';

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
                                     WHEN COALESCE(mt.fired_at, mt.created_at) > now() - INTERVAL '1 minute' THEN 'sending'
                                     END
                          FROM mail_tasks mt
                          WHERE mt.id = for_task), 'failed')
           END
$$;

RESET lock_timeout;
