-- The status a send is listed and counted under (GET /mail_tasks?status=,
-- /mail_tasks/report, /mail_tasks.csv, the summary's send_counts):
-- mail_task_status(), except for a send whose every recipient was skipped on
-- purpose (a reserved domain, a suppressed or unsubscribed address, a
-- preference, a cancelled send). Nobody was tried, so nothing went wrong and
-- it is not among the failed: 'cancelled' when someone cancelled it, 'sent'
-- when it wrote inbox items (as a send without a mail is), else 'skipped'.
--
-- mail_task_status() itself is unchanged, 'failed' for such a send: a panel
-- from before this knows no other word for it.
--
-- The body is mail_task_status()'s with another fourth branch, not a call to
-- it: PostgreSQL plans a function called inside another again on every call,
-- which made counting 20,000 sends take half a minute. Whoever changes one
-- changes the other (TestMailTaskListStatusFollowsMailTaskStatus).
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
               THEN COALESCE((SELECT CASE
                                         WHEN mt.cancelled_at IS NOT NULL THEN 'cancelled'
                                         WHEN COALESCE((mt.inbox_counts ->> 'written')::int, 0) > 0 THEN 'sent'
                                         END
                              FROM mail_tasks mt
                              WHERE mt.id = for_task), 'skipped')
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
