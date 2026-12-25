-- SkyNotify itself records what happens to a scheduled request at its time:
-- those events have no actor, and neither has an edit it makes then (a Team
-- that is led no more) or an approval it drops.
SET lock_timeout = '5s';

ALTER TABLE mail_approval_events
    -- squawk-ignore ban-drop-constraint -- the same statement adds it back wider: every event of the nine old kinds still passes
    DROP CONSTRAINT IF EXISTS mail_approval_events_actor,
    ADD CONSTRAINT mail_approval_events_actor CHECK (
        CASE
            WHEN kind IN ('expired', 'schedule_failed', 'sent') THEN actor_sub IS NULL
            WHEN kind IN ('edited', 'dropped') THEN true
            ELSE actor_sub IS NOT NULL END) NOT VALID;

RESET lock_timeout;
