-- Drops who approved the News sends core sent and core's keys: a retry of a
-- key is then refused by the record's audience (409 news_send.already_sent)
-- instead of answered again. An image from before neither reads nor writes
-- the table.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS news_send_approvals;

RESET lock_timeout;
