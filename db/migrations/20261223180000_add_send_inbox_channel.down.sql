-- The items of sends made by hand go: the image of before could not say what
-- they belong to, and the column that says it is dropped. The sends stay; one
-- that went only to the inbox then reads failed (it has no mail).
SET lock_timeout = '5s';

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

DELETE FROM inbox_items WHERE task_id IS NOT NULL;

ALTER TABLE inbox_items
    DROP CONSTRAINT inbox_items_one_source,
    DROP COLUMN task_id;
ALTER TABLE inbox_items
    ALTER COLUMN notification_id SET NOT NULL;

ALTER TABLE mail_tasks
    DROP CONSTRAINT mail_tasks_channels,
    DROP COLUMN inbox_counts,
    DROP COLUMN inbox,
    DROP COLUMN channels;

RESET lock_timeout;
