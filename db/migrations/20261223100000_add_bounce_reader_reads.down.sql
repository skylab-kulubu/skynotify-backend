-- Drops when each mailbox was last read to the end: an image from before
-- neither reads nor writes it.
SET lock_timeout = '5s';

ALTER TABLE mail_bounce_reader_state
    DROP COLUMN IF EXISTS last_read_at,
    DROP COLUMN IF EXISTS records_since;

RESET lock_timeout;
