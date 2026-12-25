-- One statement, outside a transaction. It finds no two sends of one record and
-- audience: 20261224110200's down cancelled those that could not go out.
CREATE UNIQUE INDEX CONCURRENTLY idx_mail_tasks_news_audience_open
    ON mail_tasks (source_ref, source_audience)
    WHERE source_ref IS NOT NULL AND cancelled_at IS NULL;
