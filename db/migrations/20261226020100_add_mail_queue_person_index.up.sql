-- One row a person and send (20261226020000): two processes letting two of a
-- person's rows go at once leave one, and the dispatcher finds who a send
-- mailed already without reading the send.
--
-- CONCURRENTLY: building it does not hold back the queue's writes. It cannot
-- run in a transaction, so this file holds this statement alone and has no
-- lock_timeout (docs/database-migrations.md, expand; a failed build leaves an
-- INVALID index of this name: dirty version).
-- squawk-ignore require-lock-timeout -- a SET in the same file would put the build in a transaction, and its lock blocks no read or write
CREATE UNIQUE INDEX CONCURRENTLY idx_mail_queue_task_person
    ON mail_queue (task_id, person_sub)
    WHERE person_sub IS NOT NULL;
