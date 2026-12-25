SET lock_timeout = '5s';

ALTER TABLE mail_approvals
    DROP COLUMN from_form;

RESET lock_timeout;
