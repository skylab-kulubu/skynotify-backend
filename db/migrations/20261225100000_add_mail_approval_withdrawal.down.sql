-- The values stay: Postgres drops none. A withdrawn request reads declined,
-- the state an image from before lets its submitter resubmit; its history
-- still says withdrawn.
SET lock_timeout = '5s';

UPDATE mail_approvals SET state = 'declined' WHERE state = 'withdrawn';

RESET lock_timeout;
