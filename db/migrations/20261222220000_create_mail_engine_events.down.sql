-- The counts go; nothing else reads them. An image from before writes none.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS mail_engine_events;

RESET lock_timeout;
