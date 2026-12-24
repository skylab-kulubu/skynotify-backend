-- Replaced by idx_mail_tasks_news_audience_live (20261224110000).
-- squawk-ignore require-lock-timeout -- a SET in the same file would put the drop in a transaction, and its lock blocks no read or write
DROP INDEX CONCURRENTLY IF EXISTS idx_mail_tasks_news_audience_open;
