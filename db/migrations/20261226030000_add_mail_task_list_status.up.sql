-- The status a send is listed and counted under (GET /mail_tasks?status=,
-- /mail_tasks/report, /mail_tasks.csv, the summary's send_counts):
-- mail_task_status(), except for a send whose every recipient was skipped on
-- purpose (a reserved domain, a suppressed or unsubscribed address, a
-- preference, a cancelled send). Nobody was tried, so nothing went wrong: it
-- is 'skipped' here, not among the failed.
--
-- mail_task_status() itself is unchanged, 'failed' for such a send: a panel
-- from before this knows no other word for it.
--
-- Expand only: a new function, no table is touched; an image from before does
-- not call it.
SET lock_timeout = '5s';

CREATE FUNCTION mail_task_list_status(for_task UUID) RETURNS TEXT
    LANGUAGE sql
    STABLE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE
           WHEN s.status = 'failed'
               AND EXISTS (SELECT 1 FROM mail_queue WHERE task_id = for_task)
               AND NOT EXISTS (SELECT 1
                               FROM mail_queue
                               WHERE task_id = for_task
                                 AND NOT (COALESCE(status, 'pending') = 'failed'
                                   AND (COALESCE(error, '') LIKE 'reserved\_domain:%'
                                       OR COALESCE(error, '') LIKE 'suppressed:%'
                                       OR COALESCE(error, '') IN ('preference: opted_out', 'preference: inactive',
                                                                  'preference: ambiguous', 'cancelled'))))
               THEN 'skipped'
           ELSE s.status
           END
FROM (SELECT mail_task_status(for_task) AS status) s
$$;

RESET lock_timeout;
