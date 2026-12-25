-- Scheduled sends (docs/zamanlanmis-gonderim.md): a send to a list, a Keycloak
-- group or one person that is written now and queued later. It holds no queue
-- row until it fires: its audience, their preferences and the suppressions are
-- read then.
--
--   mail_tasks.scheduled_at: when it is to go out (UTC, by this database's
--     clock). NULL for a send that went out at once; every other schedule
--     column is NULL then too.
--   schedule_state: scheduled (waiting, a failed attempt's retry included),
--     firing (a process took it and is writing its rows), fired (its rows were
--     written, in the same transaction), fire_failed (it will not go out),
--     cancelled.
--   schedule_due_at: when a process may take it: scheduled_at, then the next
--     attempt after a failed one; while firing, when the lease of the process
--     that took it runs out and another may. NULL once it is over.
--   schedule_claimed_by, schedule_claimed_at: the process firing it and since
--     when. Whatever it writes, it writes only while both are still its own.
--   fire_attempts, fire_error: how many times it was taken, and the code of
--     the last failure.
--   fired_at: when its rows were written.
--   template_version_id: the template version it was scheduled with, and goes
--     out with.
--   schedule_recipient_name, schedule_recipient_email: the one person a single
--     scheduled send goes to. A send that goes out at once keeps them on its
--     queue row; this one has none yet. Emptied when it fires.
--
-- mail_task_events: a schedule set (scheduled), changed (rescheduled) and given
-- up (schedule_failed, reason the code), with the time it is set to.
-- mail_engine_events: one a send fired and one a schedule given up.
--
-- mail_task_content_since(): from when a send's content is counted for its
-- retention: when a scheduled send fired, was given up on or was cancelled, and
-- when any other was made. It takes the send's own columns, so it reads no
-- table.
--
-- mail_task_status(): scheduled while the send waits or fires, fire_failed when
-- it was given up. A send with queue rows reads as before; one that fired and
-- wrote none (every recipient's account erased) counts its first minute from
-- when it fired.
--
-- Expand only (docs/database-migrations.md): nullable columns and one with a
-- constant default are a catalog change, the CHECKs and the foreign key are NOT
-- VALID, and the two kind CHECKs only widen. An image from before never fires a
-- scheduled send: it waits for the new one.
SET lock_timeout = '5s';

ALTER TABLE mail_tasks
    ADD COLUMN scheduled_at             TIMESTAMPTZ,
    ADD COLUMN schedule_state           TEXT,
    ADD COLUMN schedule_due_at          TIMESTAMPTZ,
    ADD COLUMN schedule_claimed_by      TEXT,
    ADD COLUMN schedule_claimed_at      TIMESTAMPTZ,
    ADD COLUMN fire_attempts            INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN fire_error               TEXT,
    ADD COLUMN fired_at                 TIMESTAMPTZ,
    ADD COLUMN template_version_id      UUID,
    ADD COLUMN schedule_recipient_name  TEXT,
    ADD COLUMN schedule_recipient_email TEXT;

ALTER TABLE mail_tasks
    ADD CONSTRAINT mail_tasks_schedule_state
        CHECK (schedule_state IN ('scheduled', 'firing', 'fired', 'fire_failed', 'cancelled')) NOT VALID,
    ADD CONSTRAINT mail_tasks_schedule_time
        CHECK ((schedule_state IS NULL) = (scheduled_at IS NULL)) NOT VALID,
    ADD CONSTRAINT mail_tasks_schedule_due
        CHECK ((COALESCE(schedule_state, '') IN ('scheduled', 'firing')) = (schedule_due_at IS NOT NULL)) NOT VALID,
    ADD CONSTRAINT mail_tasks_schedule_claim
        CHECK ((COALESCE(schedule_state, '') = 'firing') = (schedule_claimed_by IS NOT NULL AND schedule_claimed_at IS NOT NULL)) NOT VALID,
    ADD CONSTRAINT mail_tasks_template_version
        FOREIGN KEY (template_id, template_version_id) REFERENCES template_versions (template_id, id) NOT VALID;

COMMENT ON COLUMN mail_tasks.scheduled_at IS
    'When a scheduled send is to go out; NULL for a send that went out at once.';
COMMENT ON COLUMN mail_tasks.schedule_state IS
    'scheduled, firing, fired, fire_failed or cancelled; NULL for a send that went out at once.';
COMMENT ON COLUMN mail_tasks.schedule_due_at IS
    'When a process may take the scheduled send: its time, its next attempt, or while firing the end of the lease.';
COMMENT ON COLUMN mail_tasks.fire_error IS
    'The code of a scheduled send''s last failed attempt; NULL once it fired.';
COMMENT ON COLUMN mail_tasks.template_version_id IS
    'The template version a scheduled send goes out with; NULL for a send that went out at once.';
COMMENT ON COLUMN mail_tasks.schedule_recipient_email IS
    'The one recipient of a scheduled single send until it fires (then its queue row has it).';

ALTER TABLE mail_task_events
    ADD COLUMN scheduled_at TIMESTAMPTZ;

COMMENT ON COLUMN mail_task_events.scheduled_at IS
    'scheduled and rescheduled: the time the send was set to go out.';

ALTER TABLE mail_task_events
    -- squawk-ignore ban-drop-constraint -- the same statement adds it back wider: the five old kinds still pass
    DROP CONSTRAINT mail_task_events_kind,
    ADD CONSTRAINT mail_task_events_kind CHECK (kind IN ('paused', 'resumed', 'cancelled', 'retried', 'retry_requested',
                                                         'scheduled', 'rescheduled', 'schedule_failed')) NOT VALID,
    -- squawk-ignore ban-drop-constraint -- the same statement adds it back: every reason the five old kinds could carry still passes
    DROP CONSTRAINT mail_task_events_reason,
    ADD CONSTRAINT mail_task_events_reason CHECK (
        (kind = 'paused' AND reason IS NOT NULL AND reason IN ('operator', 'failure_rate'))
            OR (kind = 'retry_requested' AND (reason IS NULL OR reason = 'with_uncertain'))
            OR (kind = 'schedule_failed' AND reason IS NOT NULL)
            OR (kind NOT IN ('paused', 'retry_requested', 'schedule_failed') AND reason IS NULL)) NOT VALID;

COMMENT ON TABLE mail_task_events IS
    'A send''s schedule (set, changed, given up), pauses, resumes, cancels and retries of its failures (who), and the mailer''s retries (counted by the hour); GET /v1/mail_tasks/{id}/events.';

ALTER TABLE mail_engine_events
    -- squawk-ignore ban-drop-constraint -- the same statement adds it back wider: the four old kinds still pass
    DROP CONSTRAINT mail_engine_events_kind,
    ADD CONSTRAINT mail_engine_events_kind CHECK (kind IN ('throttle', 'failure_pause', 'retry_requested', 'uncertain',
                                                           'schedule_fired', 'schedule_fire_failed')) NOT VALID;

COMMENT ON TABLE mail_engine_events IS
    'The sender engine''s throttles, failure rate pauses, retries by hand, uncertain rows, and scheduled sends fired and given up, counted for the last 24 hours; no person, address or send. Kept 90 days.';

CREATE FUNCTION mail_task_content_since(state TEXT, created TIMESTAMPTZ, scheduled TIMESTAMPTZ, fired TIMESTAMPTZ,
                                        cancelled TIMESTAMPTZ) RETURNS TIMESTAMPTZ
    LANGUAGE sql
    IMMUTABLE
    PARALLEL SAFE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE state
           WHEN 'fired' THEN fired
           WHEN 'cancelled' THEN cancelled
           WHEN 'scheduled' THEN scheduled
           WHEN 'firing' THEN scheduled
           WHEN 'fire_failed' THEN scheduled
           ELSE created
           END
$$;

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
           ELSE COALESCE((SELECT CASE
                                     WHEN mt.schedule_state IN ('scheduled', 'firing') THEN 'scheduled'
                                     WHEN mt.schedule_state = 'fire_failed' THEN 'fire_failed'
                                     WHEN mt.schedule_state = 'cancelled' THEN 'failed'
                                     WHEN COALESCE(mt.fired_at, mt.created_at) > now() - INTERVAL '1 minute' THEN 'sending'
                                     END
                          FROM mail_tasks mt
                          WHERE mt.id = for_task), 'failed')
           END
$$;

RESET lock_timeout;
