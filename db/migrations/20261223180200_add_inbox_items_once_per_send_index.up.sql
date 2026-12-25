-- One item a person a send, whatever writes it; a send's items by it too.
--
-- CONCURRENTLY, one statement in its own file, no lock_timeout, and the same
-- recovery from a failed build as 20261012130100 (docs/database-migrations.md,
-- dirty version).
-- squawk-ignore require-lock-timeout -- a SET in the same file would put the build in a transaction, and its lock blocks no read or write
CREATE UNIQUE INDEX CONCURRENTLY idx_inbox_items_once_per_send
    ON inbox_items (task_id, user_id)
    WHERE task_id IS NOT NULL;
