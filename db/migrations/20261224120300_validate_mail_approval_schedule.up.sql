-- Reads the rows there are against the checks of 20261224120000 and
-- 20261224120200. A validation lets reads and writes go on.
SET lock_timeout = '5s';

ALTER TABLE mail_approvals VALIDATE CONSTRAINT mail_approvals_schedule_state;
ALTER TABLE mail_approvals VALIDATE CONSTRAINT mail_approvals_schedule_time;
ALTER TABLE mail_approvals VALIDATE CONSTRAINT mail_approvals_schedule_due;
ALTER TABLE mail_approvals VALIDATE CONSTRAINT mail_approvals_schedule_approved;
ALTER TABLE mail_approval_events VALIDATE CONSTRAINT mail_approval_events_actor;

RESET lock_timeout;
