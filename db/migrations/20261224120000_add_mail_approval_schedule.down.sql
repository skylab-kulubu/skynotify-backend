-- Without the columns an image from before would send an undecided request that
-- asks for a time at its approval, and an approved one that waits never. Both
-- expire, with their history saying so; nobody is mailed about it.
SET lock_timeout = '5s';

WITH ended AS (
    UPDATE mail_approvals
        SET state = 'expired', updated_at = now(), schedule_state = NULL, schedule_due_at = NULL
        WHERE (state IN ('pending', 'returned') AND scheduled_at IS NOT NULL)
            OR schedule_state = 'scheduled'
        RETURNING id)
INSERT INTO mail_approval_events (approval_id, seq, kind, note, created_at)
SELECT ended.id,
       (SELECT COALESCE(max(e.seq), 0) + 1 FROM mail_approval_events e WHERE e.approval_id = ended.id),
       'expired'::mail_approval_event_kind,
       'Zamanlanmış talep, onaylı gönderimin zamanlanması kaldırıldığı için kapatıldı; gönderim yapılmadı.',
       now()
FROM ended;

-- The deferred check of the rows just changed, before the table is altered.
SET CONSTRAINTS ALL IMMEDIATE;

ALTER TABLE mail_approvals
    DROP CONSTRAINT mail_approvals_schedule_approved,
    DROP CONSTRAINT mail_approvals_schedule_due,
    DROP CONSTRAINT mail_approvals_schedule_time,
    DROP CONSTRAINT mail_approvals_schedule_state,
    DROP COLUMN approved_hash,
    DROP COLUMN fired_at,
    DROP COLUMN fire_error,
    DROP COLUMN fire_attempts,
    DROP COLUMN schedule_due_at,
    DROP COLUMN schedule_state,
    DROP COLUMN scheduled_at;

RESET lock_timeout;
