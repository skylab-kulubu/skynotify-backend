-- The revision (the seq of the request's last event) an approver said they
-- decided on, on the event of an approval, a return or a rejection. NULL when
-- the decision did not say, and on every other event: a decision made on what
-- its approver may not have seen can be told from one that was held to it.
--
-- Expand only: a nullable column, which an image from before neither reads
-- nor writes.
SET lock_timeout = '5s';

ALTER TABLE mail_approval_events
    ADD COLUMN seen_revision INT;

COMMENT ON COLUMN mail_approval_events.seen_revision IS
    'approved, returned, rejected: the revision the approver said they decided on; NULL when they did not say.';

RESET lock_timeout;
