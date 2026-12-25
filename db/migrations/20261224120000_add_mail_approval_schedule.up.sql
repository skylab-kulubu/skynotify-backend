-- A Mail onayı request can go out at a time (docs/zamanlanmis-gonderim.md,
-- "Mail onayı"). The time lives on the request: its sends are made when they
-- go out, by the same path an approval sends with, and until then there are
-- none to pause, retry or send by mistake.
--
--   scheduled_at     when it is to go out; NULL for at the approval. On an
--                    undecided request it is what the submitter asks for.
--   schedule_state   NULL while undecided, and for one sent at its approval;
--                    scheduled (approved, waiting), fired, cancelled, or
--                    fire_failed: given up, and on an undecided request its
--                    time came before an approval.
--   schedule_due_at  when it is tried next.
--   fire_attempts, fire_error  the failed attempts and why the last failed.
--   fired_at         when its sends were made.
--   approved_hash    SHA-256 of what was approved. A request that is not that
--                    any more is not sent: it waits for an approval again.
--
-- Expand only: an image from before writes none of it, and never sends one
-- that waits. It would send an undecided request at its approval, whatever
-- time it asks for: docs/zamanlanmis-gonderim.md, "Göç ve geri dönüş".
SET lock_timeout = '5s';

ALTER TABLE mail_approvals
    ADD COLUMN scheduled_at    TIMESTAMPTZ,
    ADD COLUMN schedule_state  TEXT,
    ADD COLUMN schedule_due_at TIMESTAMPTZ,
    ADD COLUMN fire_attempts   INT NOT NULL DEFAULT 0,
    ADD COLUMN fire_error      TEXT,
    ADD COLUMN fired_at        TIMESTAMPTZ,
    ADD COLUMN approved_hash   BYTEA,
    ADD CONSTRAINT mail_approvals_schedule_state
        CHECK (schedule_state IN ('scheduled', 'fired', 'fire_failed', 'cancelled')) NOT VALID,
    ADD CONSTRAINT mail_approvals_schedule_time
        CHECK (schedule_state IS NULL OR scheduled_at IS NOT NULL) NOT VALID,
    ADD CONSTRAINT mail_approvals_schedule_due
        CHECK ((COALESCE(schedule_state, '') = 'scheduled') = (schedule_due_at IS NOT NULL)) NOT VALID,
    ADD CONSTRAINT mail_approvals_schedule_approved
        CHECK (COALESCE(schedule_state, '') <> 'scheduled' OR (state = 'approved' AND approved_hash IS NOT NULL)) NOT VALID;

COMMENT ON COLUMN mail_approvals.scheduled_at IS
    'When the request goes out once approved; NULL for at its approval.';
COMMENT ON COLUMN mail_approvals.schedule_state IS
    'scheduled, fired, fire_failed or cancelled; NULL while undecided and for one sent at its approval.';
COMMENT ON COLUMN mail_approvals.approved_hash IS
    'SHA-256 of what was approved: one that differs when it is due is not sent.';

RESET lock_timeout;
