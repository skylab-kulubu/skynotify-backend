-- A person's phones (docs/devices.md): what /v1/me/devices writes and a push
-- will be addressed to. Nothing is sent yet.
--
-- id is the UUID the app made for its installation. token is the address the
-- phone gave (token_kind: a Firebase Installation ID or an FCM token): it is
-- never served or logged. A row is one person's: an id or a token that comes
-- with another account moves to it. The unique index is over the token's MD5,
-- since a token may be longer than a B-tree entry can be. os_permission is
-- what the person let the phone show. last_seen_at is the last PUT; a row not
-- seen for 270 days is deleted, and account erasure deletes a person's rows.
--
-- A new table only: an image from before neither reads nor writes it
-- (docs/database-migrations.md, expand).
SET lock_timeout = '5s';

CREATE TABLE device_registrations
(
    id            UUID PRIMARY KEY,
    user_id       UUID        NOT NULL,
    app           TEXT        NOT NULL
        CONSTRAINT device_registrations_app CHECK (app IN ('skyapp')),
    platform      TEXT        NOT NULL
        CONSTRAINT device_registrations_platform CHECK (platform IN ('ios', 'android')),
    token_kind    TEXT        NOT NULL
        CONSTRAINT device_registrations_token_kind CHECK (token_kind IN ('fid', 'fcm_token')),
    token         TEXT        NOT NULL
        CONSTRAINT device_registrations_token CHECK (char_length(token) BETWEEN 1 AND 4096),
    os_permission TEXT        NOT NULL
        CONSTRAINT device_registrations_os_permission CHECK (os_permission IN ('granted', 'provisional', 'denied', 'unknown')),
    app_version   TEXT        NOT NULL DEFAULT ''
        CONSTRAINT device_registrations_app_version CHECK (char_length(app_version) <= 64),
    locale        TEXT        NOT NULL DEFAULT ''
        CONSTRAINT device_registrations_locale CHECK (char_length(locale) <= 35),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX device_registrations_token_once ON device_registrations (app, md5(token));
CREATE INDEX idx_device_registrations_user ON device_registrations (user_id);

COMMENT ON TABLE device_registrations IS
    'A person''s phones (/v1/me/devices). token is never served or logged; a row goes on sign-out, 270 days after last_seen_at or with account erasure.';
COMMENT ON COLUMN device_registrations.user_id IS
    'The person''s Keycloak subject. Only that person reads or deletes the row.';

RESET lock_timeout;
