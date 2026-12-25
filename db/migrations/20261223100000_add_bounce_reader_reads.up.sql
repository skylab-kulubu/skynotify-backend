-- When the NDR reader last read a sender mailbox to the end, and since when
-- it has every report that came there. last_polled_at also moves with a poll
-- that failed, so it cannot say whether the reports are still recorded.
--
--   last_read_at   the last poll that read the mailbox to the end.
--   records_since  30 days before the first such poll: the mailbox keeps a
--                  report 30 days and the first poll reads all of it. A
--                  mailbox not read for 30 days or more starts again: what
--                  was deleted meanwhile was never read.
--
-- Both are NULL until the next poll that reads to the end, a few minutes
-- after the new image starts. Expand only: the image from before neither
-- reads nor writes them.
SET lock_timeout = '5s';

ALTER TABLE mail_bounce_reader_state
    ADD COLUMN last_read_at  TIMESTAMPTZ,
    ADD COLUMN records_since TIMESTAMPTZ;

RESET lock_timeout;
