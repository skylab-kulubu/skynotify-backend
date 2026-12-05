-- The account access gate's own record (internal/accessgate;
-- docs/account-access-gate.md): the people who may use SkyNotify no more, as
-- SkyMail keeps them (skymail-backend account_blocks). A row is written when
-- core.account.erasure_started arrives on skynotify.core or when core's
-- Erasure command reaches SkyNotify, whichever is first; /v1 refuses its
-- subject from then on, whatever token they hold, once the gate reads this
-- record (ACCOUNT_ACCESS_GATE_SOURCE=postgres).
--
--   sub_digest  SHA-256 of the person's Keycloak subject (as core's account
--               access markers keep it hashed): the erasure leaves the
--               subject itself nowhere in SkyNotify.
--   reason      erasure: core is erasing the account; it is not undone and a
--               Keycloak subject is never given again, so the row has no
--               end. disabled: the account is disabled in Keycloak (core's
--               core.account.disabled; written once SkyNotify reads that
--               event, gone with core.account.enabled). An erasure turns a
--               disabled row into an erasure row, never the other way.
--   source      what wrote it: core_event or erasure_command.
--   blocked_at  when.
--
-- No name, no address. A new table only: an image from before neither reads
-- nor writes it (docs/database-migrations.md, expand).
SET lock_timeout = '5s';

CREATE TABLE account_blocks
(
    sub_digest BYTEA       NOT NULL PRIMARY KEY,
    reason     TEXT        NOT NULL,
    source     TEXT        NOT NULL,
    blocked_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT account_blocks_sub_digest CHECK (octet_length(sub_digest) = 32),
    CONSTRAINT account_blocks_reason CHECK (reason IN ('erasure', 'disabled')),
    CONSTRAINT account_blocks_source CHECK (source IN ('core_event', 'erasure_command'))
);

RESET lock_timeout;
