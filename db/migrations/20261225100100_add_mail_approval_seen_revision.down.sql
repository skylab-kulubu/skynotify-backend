SET lock_timeout = '5s';

ALTER TABLE mail_approval_events
    DROP COLUMN seen_revision;

RESET lock_timeout;
