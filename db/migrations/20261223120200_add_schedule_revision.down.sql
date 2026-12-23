-- 20261223120000's mail_task_status(): a cancelled scheduled send reads failed.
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
                                     WHEN mt.schedule_state = 'cancelled' THEN 'failed'
                                     WHEN COALESCE(mt.fired_at, mt.created_at) > now() - INTERVAL '1 minute' THEN 'sending'
                                     END
                          FROM mail_tasks mt
                          WHERE mt.id = for_task), 'failed')
           END
$$;

ALTER TABLE mail_tasks
    DROP COLUMN IF EXISTS schedule_revision;

RESET lock_timeout;
