-- A submitter takes their own pending Mail onayı request back: withdrawn is
-- the request's state and the event that says so in its history. It is no
-- rejection and no declined edit, so neither state says it.
--
-- Expand only. Alone in its file: a value is not used in the transaction that
-- adds it.
SET lock_timeout = '5s';

ALTER TYPE mail_approval_state ADD VALUE IF NOT EXISTS 'withdrawn' AFTER 'expired';
ALTER TYPE mail_approval_event_kind ADD VALUE IF NOT EXISTS 'withdrawn' AFTER 'expired';

RESET lock_timeout;
