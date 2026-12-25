-- The push channel (docs/push.md): a type may go by push, and a notification
-- writes one delivery for each phone of each person it reaches. Nothing
-- sends them yet.
--
-- notification_types.default_channels may hold push, only next to inbox: a
--   push says what the person's inbox item says.
--
-- push_deliveries: one notification for one phone. title, body and data are
--   the inbox item's text as the phone will get it (data: type, inbox_id
--   and, but for event.message, link). user_id is the person the notification is for; the row goes with
--   the phone's registration, so a phone that changes accounts takes none
--   along. status is pending until done_at says how it ended: sent, validated
--   (checked, shown nowhere), failed (error_code) or expired. next_attempt_at
--   and lease_until are the sender's. A pending row is not sent past
--   expires_at (at most 3 days), and a finished one is deleted 7 days later.
--
-- A check that lets one more value in and a new table: an image from before
-- this one neither reads nor writes the table, and leaves out a channel it
-- does not know (docs/notifications.md).
SET lock_timeout = '5s';

ALTER TABLE notification_types
    -- squawk-ignore ban-drop-constraint -- replaced below, in the same transaction, by one that lets push in too
    DROP CONSTRAINT notification_types_channels;
ALTER TABLE notification_types
    -- squawk-ignore constraint-missing-not-valid -- the table holds a few dozen rows, so checking them takes no time
    ADD CONSTRAINT notification_types_channels CHECK (cardinality(default_channels) >= 1
        AND default_channels <@ ARRAY ['email', 'inbox', 'push']::text[]
        AND (NOT 'push' = ANY (default_channels) OR 'inbox' = ANY (default_channels)));

CREATE TABLE push_deliveries
(
    id              UUID PRIMARY KEY     DEFAULT gen_random_uuid(),
    notification_id UUID        NOT NULL REFERENCES notifications (id) ON DELETE CASCADE,
    device_id       UUID        NOT NULL REFERENCES device_registrations (id) ON DELETE CASCADE,
    user_id         UUID        NOT NULL,
    title           TEXT        NOT NULL,
    body            TEXT        NOT NULL,
    data            JSONB       NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'pending'
        CONSTRAINT push_deliveries_status CHECK (status IN ('pending', 'sent', 'validated', 'failed', 'expired')),
    attempts        INT         NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_until     TIMESTAMPTZ,
    expires_at      TIMESTAMPTZ NOT NULL,
    error_code      TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at         TIMESTAMPTZ,
    CONSTRAINT push_deliveries_once UNIQUE (notification_id, device_id),
    CONSTRAINT push_deliveries_done CHECK ((status = 'pending') = (done_at IS NULL)),
    CONSTRAINT push_deliveries_three_days CHECK (expires_at <= created_at + interval '3 days')
);

CREATE INDEX idx_push_deliveries_due ON push_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX idx_push_deliveries_device ON push_deliveries (device_id);

COMMENT ON TABLE push_deliveries IS
    'One notification for one phone: the inbox item''s text, and how the sending went. Gone with the phone''s registration, 7 days after it ended, or with account erasure.';
COMMENT ON COLUMN push_deliveries.user_id IS
    'The Keycloak subject of the person the notification is for: never sent to a phone that is someone else''s by then.';

RESET lock_timeout;
