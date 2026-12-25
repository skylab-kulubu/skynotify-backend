-- A News record can be scheduled (POST /v1/news_sends/scheduled): its send holds
-- the record as it was scheduled, and gets its numbers when it fires. Nothing of
-- the tables changes; down is what undoes a scheduled News send.
SET lock_timeout = '5s';

COMMENT ON COLUMN mail_tasks.source_counts IS
    'A News send''s numbers, written with its rows; NULL for a scheduled one that has not gone out.';

RESET lock_timeout;
