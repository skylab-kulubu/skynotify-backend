-- The columns and the function go; an image from before reads neither. The
-- rows a lease made uncertain stay failed with 'uncertain: lease_expired',
-- which mail_task_status() counts failed.
SET lock_timeout = '5s';

DROP FUNCTION mail_failure_class(TEXT);

ALTER TABLE mail_queue
    DROP COLUMN failure_class,
    DROP COLUMN send_started_at;

RESET lock_timeout;
