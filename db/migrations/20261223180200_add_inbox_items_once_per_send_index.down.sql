-- One statement, outside a transaction, like up.
DROP INDEX CONCURRENTLY IF EXISTS idx_inbox_items_once_per_send;
