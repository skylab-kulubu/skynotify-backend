-- Drops the record of the test mails and their mark: the tests then show among
-- the sends. An image from before neither reads nor writes either.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS mail_test_sends;

ALTER TABLE mail_tasks
    DROP COLUMN IF EXISTS test_send;

RESET lock_timeout;
