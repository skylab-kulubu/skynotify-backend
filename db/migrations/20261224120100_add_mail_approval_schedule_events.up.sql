-- What happens to a scheduled request (20261224120000), in its history:
--
--   dropped          its approval no longer holds: the submitter changed it,
--                    or it was not what was approved when it was due;
--   schedule_failed  it did not go out at its time, and will not by itself;
--   cancelled        the submitter or an approver cancelled it;
--   sent             its time came: task_id is the first send.
--
-- Alone in its file: a value is not used in the transaction that adds it.
SET lock_timeout = '5s';

ALTER TYPE mail_approval_event_kind ADD VALUE IF NOT EXISTS 'dropped' AFTER 'expired';
ALTER TYPE mail_approval_event_kind ADD VALUE IF NOT EXISTS 'schedule_failed' AFTER 'dropped';
ALTER TYPE mail_approval_event_kind ADD VALUE IF NOT EXISTS 'cancelled' AFTER 'schedule_failed';
ALTER TYPE mail_approval_event_kind ADD VALUE IF NOT EXISTS 'sent' AFTER 'cancelled';

RESET lock_timeout;
