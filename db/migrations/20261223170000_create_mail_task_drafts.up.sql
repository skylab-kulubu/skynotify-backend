-- Drafts of a send (GET, PUT, DELETE /v1/mail_task_drafts; docs/gonderim-taslagi.md):
-- the send form as its author left it, for the author alone.
--
-- mail_task_drafts:
--   id              chosen by the client, so a PUT repeated after a lost answer
--                   makes no second draft.
--   owner_sub       whose draft it is, as their token named them. Nobody else
--                   reads, changes, sends or deletes it.
--   template_id     no foreign key, like the audience: a draft holds what its
--                   author chose, and sending it checks that it is still there.
--   mail_list_id    an internal list or a Keycloak group; or
--   recipients      the people, [{"email", "full_name"}], up to 100.
--   body_variables, tracking, purpose ... own_event_statement, scheduled_at
--                   what the send would be asked with.
--   revision        counts the writes, from 1. A write, and the send, name the
--                   one they read, and are refused when it has moved on.
--
-- mail_task_draft_sends is that a draft was sent, with the Idempotency-Key and
-- the answer, written in the transaction that queues the send and deletes the
-- draft: a retry after a lost answer gets the answer again and sends nothing.
-- No address and no content.
--
-- A draft nobody has written for 30 days is deleted by the content sweep; so is
-- the record of a sent one after 72 hours. Account erasure deletes both of the
-- erased person, and takes them out of anyone else's draft
-- (docs/data-lifecycle.md).
--
-- Expand only: two new tables, which an image from before neither reads nor
-- writes.
SET lock_timeout = '5s';

CREATE TABLE mail_task_drafts
(
    id                        UUID PRIMARY KEY,
    owner_sub                 TEXT        NOT NULL,
    template_id               UUID,
    mail_list_id              UUID,
    recipients                JSONB       NOT NULL DEFAULT '[]'::jsonb,
    body_variables            JSONB       NOT NULL DEFAULT '{}'::jsonb,
    tracking                  BOOLEAN     NOT NULL DEFAULT false,
    purpose                   TEXT,
    category                  TEXT,
    transactional_statement   BOOLEAN,
    commercial_content_absent BOOLEAN,
    own_event_statement       BOOLEAN,
    scheduled_at              TIMESTAMPTZ,
    revision                  INTEGER     NOT NULL DEFAULT 1,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT mail_task_drafts_recipients CHECK (jsonb_typeof(recipients) = 'array'),
    CONSTRAINT mail_task_drafts_one_audience CHECK (mail_list_id IS NULL OR recipients = '[]'::jsonb)
);

COMMENT ON TABLE mail_task_drafts IS
    'Drafts of a send, for their owner alone. Deleted when sent, and 30 days after the last write.';

CREATE INDEX idx_mail_task_drafts_owner ON mail_task_drafts (owner_sub, updated_at);
CREATE INDEX idx_mail_task_drafts_updated ON mail_task_drafts (updated_at);

CREATE TABLE mail_task_draft_sends
(
    draft_id        UUID PRIMARY KEY,
    owner_sub       TEXT        NOT NULL,
    idempotency_key TEXT        NOT NULL,
    result          JSONB       NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT mail_task_draft_sends_key UNIQUE (owner_sub, idempotency_key)
);

COMMENT ON TABLE mail_task_draft_sends IS
    'Drafts that were sent, with the Idempotency-Key and its answer. Kept 72 hours.';

CREATE INDEX idx_mail_task_draft_sends_created ON mail_task_draft_sends (created_at);

RESET lock_timeout;
