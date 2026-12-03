-- The columns go; an image from before reads none of them. Rows put back to
-- pending stay pending and are sent as any row.
--
-- The events' kind and reason CHECKs stay as wide as up made them: the
-- retry_requested events written meanwhile stay, and an UPDATE of one (Account
-- erasure replaces its actor) must still pass. An image from before never
-- writes the kind. A second up drops and adds them again by name.
SET lock_timeout = '5s';

ALTER TABLE mail_queue
    DROP COLUMN manual_retries,
    DROP COLUMN last_failure;

ALTER TABLE mail_tasks
    DROP COLUMN retry_rounds;

COMMENT ON TABLE mail_task_events IS
    'A send''s pauses, resumes, cancels (who) and retries (counted by the hour); GET /v1/mail_tasks/{id}/events.';

RESET lock_timeout;
