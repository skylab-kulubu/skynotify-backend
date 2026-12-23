-- The scheduled sends a process may take, by when: what every process asks for
-- every 30 seconds (ClaimDueSchedule), and few of a table that gets a row for
-- every login code. A send leaves the index when it fires, is given up or is
-- cancelled.
--
-- CONCURRENTLY, one statement in its own file, no lock_timeout, and the same
-- recovery from a failed build as 20261012130100 (docs/database-migrations.md,
-- dirty version).
-- squawk-ignore require-lock-timeout -- a SET in the same file would put the build in a transaction, and its lock blocks no read or write
CREATE INDEX CONCURRENTLY idx_mail_tasks_schedule_due
    ON mail_tasks (schedule_due_at)
    WHERE schedule_state IN ('scheduled', 'firing');
