-- As 20261124200000 made it.
SET lock_timeout = '5s';

CREATE OR REPLACE FUNCTION mail_task_kind(for_task UUID) RETURNS TEXT
    LANGUAGE sql
    STABLE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE
           WHEN mail_task_bulk(mt.id) OR mt.source_kind IS NOT NULL
               THEN 'bulk'
           WHEN mt.notification_id IS NOT NULL
               OR COALESCE(mt.sent_by_service,
                           mt.erase_after_send
                               OR EXISTS (SELECT 1 FROM mail_queue q WHERE q.task_id = mt.id AND q.priority > 0))
               THEN 'system'
           ELSE 'single'
           END
FROM mail_tasks mt
WHERE mt.id = for_task
$$;

RESET lock_timeout;
