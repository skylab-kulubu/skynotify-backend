-- One live send per News record and audience: a scheduled one counts from when
-- it is scheduled, a cancelled one never, and one that could not go out at its
-- time (fire_failed) no longer, so the record can be sent or scheduled again to
-- the same audience. The next migration drops the index it replaces,
-- idx_mail_tasks_news_audience_open.
--
-- CONCURRENTLY, alone in its file, as 20261031120100.
-- squawk-ignore require-lock-timeout -- a SET in the same file would put the build in a transaction, and its lock blocks no read or write
CREATE UNIQUE INDEX CONCURRENTLY idx_mail_tasks_news_audience_live
    ON mail_tasks (source_ref, source_audience)
    WHERE source_ref IS NOT NULL AND cancelled_at IS NULL AND schedule_state IS DISTINCT FROM 'fire_failed';
