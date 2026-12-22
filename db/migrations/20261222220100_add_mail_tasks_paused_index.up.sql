-- The paused sends, counted by reason for the engine's state (GET
-- /v1/mail_tasks/summary, /v1/metrics): few of a table that gets a row for
-- every login code.
--
-- CONCURRENTLY, one statement in its own file, no lock_timeout, and the same
-- recovery from a failed build as 20261012130100 (docs/database-migrations.md,
-- dirty version).
-- squawk-ignore require-lock-timeout -- a SET in the same file would put the build in a transaction, and its lock blocks no read or write
CREATE INDEX CONCURRENTLY idx_mail_tasks_paused
    ON mail_tasks (paused_reason)
    WHERE paused_at IS NOT NULL;
