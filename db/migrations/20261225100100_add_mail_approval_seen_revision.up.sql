-- The revision (the seq of the request's last event) its decider said they
-- decided on, on the event of an approval, a return, a rejection, an
-- acceptance or a refusal of an edit. NULL when the decision did not say, and
-- on every other event: a decision made on what its decider may not have seen
-- can be told from one that was held to it.
--
-- Expand only: a nullable column, which an image from before neither reads
-- nor writes.
SET lock_timeout = '5s';

ALTER TABLE mail_approval_events
    ADD COLUMN seen_revision INT;

COMMENT ON COLUMN mail_approval_events.seen_revision IS
    'approved, returned, rejected, accepted, declined: the revision the decider said they decided on; NULL when they did not say.';

RESET lock_timeout;
