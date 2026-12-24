-- Reads the rows there are against the check of 20261224100000. A validation
-- lets reads and writes go on.
SET lock_timeout = '5s';

ALTER TABLE mail_approvals VALIDATE CONSTRAINT mail_approvals_channels;

RESET lock_timeout;
