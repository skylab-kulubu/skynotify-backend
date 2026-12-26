-- mail_task_kind() gives what it gave, faster: it repeats mail_task_bulk()'s
-- rule instead of calling it. PostgreSQL plans a function called inside another
-- again on every call, and the summary and the send list ask every send's kind.
-- Whoever changes mail_task_bulk() changes this too
-- (TestMailTaskKindFollowsMailTaskBulk).
--
-- Expand only: the function is replaced by an equal one, no table is touched.
SET lock_timeout = '5s';

CREATE OR REPLACE FUNCTION mail_task_kind(for_task UUID) RETURNS TEXT
    LANGUAGE sql
    STABLE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE
           WHEN mt.mail_list_id IS NOT NULL
               OR mt.form_source_id IS NOT NULL
               OR mt.source_kind IS NOT NULL
               OR EXISTS (SELECT 1 FROM mail_approval_tasks mat WHERE mat.task_id = mt.id)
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
