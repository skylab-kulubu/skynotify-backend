-- "Retry the failed" (motor 05; POST /v1/mail_tasks/{id}/retry-failed,
-- docs/delivery-failures.md): an operator puts a bulk send's transient
-- failures (and, with the role that oversees every send, its uncertain rows)
-- back to pending.
--
-- mail_queue.manual_retries: how many times a person put the row back; at 3
--   it is not put back again.
-- mail_queue.last_failure: the row's error before it was last put back, so a
--   report still says why it failed (error is cleared for the new attempts).
-- mail_tasks.retry_rounds: how many times the send's failures were retried.
-- mail_task_events: a retry is written as retry_requested, by whoever asked,
--   count the rows put back, reason with_uncertain when the uncertain rows
--   were asked for too (null otherwise).
--
-- Expand only: two columns with a constant default and a nullable one are a
-- catalog change; the CHECK on manual_retries is NOT VALID (nothing is
-- scanned); the events' two CHECKs only widen, so every row already there
-- passes them and an image from before writes nothing they refuse. An image
-- from before neither reads nor writes the new columns (sqlc lists its
-- columns).
SET lock_timeout = '5s';

ALTER TABLE mail_queue
    ADD COLUMN manual_retries SMALLINT NOT NULL DEFAULT 0,
    ADD COLUMN last_failure TEXT;

ALTER TABLE mail_queue
    ADD CONSTRAINT mail_queue_manual_retries CHECK (manual_retries BETWEEN 0 AND 3) NOT VALID;

ALTER TABLE mail_tasks
    ADD COLUMN retry_rounds SMALLINT NOT NULL DEFAULT 0;

ALTER TABLE mail_task_events
    DROP CONSTRAINT mail_task_events_kind,
    ADD CONSTRAINT mail_task_events_kind CHECK (kind IN ('paused', 'resumed', 'cancelled', 'retried', 'retry_requested')),
    DROP CONSTRAINT mail_task_events_reason,
    ADD CONSTRAINT mail_task_events_reason CHECK (
        (kind = 'paused' AND reason IS NOT NULL AND reason IN ('operator', 'failure_rate'))
            OR (kind = 'retry_requested' AND (reason IS NULL OR reason = 'with_uncertain'))
            OR (kind NOT IN ('paused', 'retry_requested') AND reason IS NULL));

COMMENT ON COLUMN mail_queue.manual_retries IS
    'How many times a person put the failed row back to pending (POST /v1/mail_tasks/{id}/retry-failed); at most 3.';
COMMENT ON COLUMN mail_queue.last_failure IS
    'The row''s error before it was last put back to pending by a retry of its send''s failures; null for a row never put back.';
COMMENT ON COLUMN mail_tasks.retry_rounds IS
    'How many times the send''s failures were put back to pending (POST /v1/mail_tasks/{id}/retry-failed).';
COMMENT ON TABLE mail_task_events IS
    'A send''s pauses, resumes, cancels and retries of its failures (who), and the mailer''s retries (counted by the hour); GET /v1/mail_tasks/{id}/events.';

RESET lock_timeout;
