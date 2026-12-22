-- The columns go, and with them every schedule. A send scheduled and not yet
-- fired has no queue row, so without its columns nothing would ever send it:
-- it is cancelled first, by nobody, and reads as a cancelled send. One given up
-- reads failed, as it wrote nothing.
--
-- The events' and the engine events' CHECKs stay as wide as up made them: the
-- events written meanwhile stay, and an UPDATE of one (Account erasure replaces
-- its actor) must still pass. An image from before never writes the new kinds.
-- A second up drops and adds them again by name.
SET lock_timeout = '5s';

CREATE OR REPLACE FUNCTION mail_task_status(for_task UUID) RETURNS TEXT
    LANGUAGE sql
    STABLE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE
           WHEN EXISTS (SELECT 1
                        FROM mail_queue
                        WHERE task_id = for_task
                          AND status = 'failed'
                          AND COALESCE(error, '') NOT LIKE 'reserved\_domain:%'
                          AND COALESCE(error, '') NOT LIKE 'suppressed:%'
                          AND COALESCE(error, '') NOT IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled'))
               THEN 'failed'
           WHEN EXISTS (SELECT 1 FROM mail_queue WHERE task_id = for_task AND status IN ('pending', 'processing'))
               THEN 'sending'
           WHEN EXISTS (SELECT 1 FROM mail_queue WHERE task_id = for_task AND status = 'sent')
               THEN 'sent'
           WHEN EXISTS (SELECT 1 FROM mail_queue WHERE task_id = for_task)
               THEN 'failed'
           WHEN (SELECT created_at FROM mail_tasks WHERE id = for_task) > now() - INTERVAL '1 minute'
               THEN 'sending'
           ELSE 'failed'
           END
$$;

UPDATE mail_tasks
SET cancelled_at = now()
WHERE schedule_state IN ('scheduled', 'firing')
  AND cancelled_at IS NULL;

DROP FUNCTION mail_task_content_since(TEXT, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ);

ALTER TABLE mail_task_events
    DROP COLUMN scheduled_at;

ALTER TABLE mail_tasks
    DROP CONSTRAINT mail_tasks_template_version,
    DROP CONSTRAINT mail_tasks_schedule_claim,
    DROP CONSTRAINT mail_tasks_schedule_due,
    DROP CONSTRAINT mail_tasks_schedule_time,
    DROP CONSTRAINT mail_tasks_schedule_state,
    DROP COLUMN schedule_recipient_email,
    DROP COLUMN schedule_recipient_name,
    DROP COLUMN template_version_id,
    DROP COLUMN fired_at,
    DROP COLUMN fire_error,
    DROP COLUMN fire_attempts,
    DROP COLUMN schedule_claimed_at,
    DROP COLUMN schedule_claimed_by,
    DROP COLUMN schedule_due_at,
    DROP COLUMN schedule_state,
    DROP COLUMN scheduled_at;

COMMENT ON TABLE mail_task_events IS
    'A send''s pauses, resumes, cancels and retries of its failures (who), and the mailer''s retries (counted by the hour); GET /v1/mail_tasks/{id}/events.';

COMMENT ON TABLE mail_engine_events IS
    'The sender engine''s throttles, failure rate pauses, retries by hand and uncertain rows, counted for the last 24 hours; no person, address or send. Kept 90 days.';

RESET lock_timeout;
