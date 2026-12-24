-- News sends approved in core (POST /v1/news_sends/approved): core's service
-- account mails a News record that was approved in the Panel, so the send
-- never goes through Mail onayı. One row a send says where it was approved,
-- by whom, who submitted it, and holds core's Idempotency-Key.
--
--   task_id          the send.
--   sent_by          the calling service account's subject; a key is its own.
--   idempotency_key  core's key; the same key answers the same send again,
--                    as long as the send is kept (not 72 hours as on
--                    mail_task_idempotency_keys: core retries for a day and
--                    its people read the result later).
--   request_sha256   the request the key was used with; another one is 422.
--   approved_in      core.
--   approved_by      who approved it (Keycloak subject).
--   requested_by     who submitted it; null when core no longer knows.
--   self_approved    the approver approved their own submission.
--   expected_version the record version core published; mail_tasks
--                    .source_version is the one that was mailed.
--   result           the answer given, for a retry: ids and counts only.
--
-- Account erasure replaces approved_by and requested_by with Silinmiş
-- kullanıcı (docs/data-lifecycle.md). A send that is deleted takes its row
-- with it.
--
-- A new table only: an image from before neither reads nor writes it
-- (docs/database-migrations.md, expand).
SET lock_timeout = '5s';

CREATE TABLE news_send_approvals
(
    task_id          UUID PRIMARY KEY REFERENCES mail_tasks (id) ON DELETE CASCADE,
    sent_by          TEXT        NOT NULL,
    idempotency_key  TEXT        NOT NULL,
    request_sha256   TEXT        NOT NULL,
    approved_in      TEXT        NOT NULL,
    approved_by      TEXT        NOT NULL,
    requested_by     TEXT,
    self_approved    BOOLEAN     NOT NULL,
    expected_version INTEGER     NOT NULL,
    result           JSONB       NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT news_send_approvals_key UNIQUE (sent_by, idempotency_key),
    CONSTRAINT news_send_approvals_key_length CHECK (length(idempotency_key) BETWEEN 1 AND 255),
    CONSTRAINT news_send_approvals_approved_in CHECK (approved_in IN ('core')),
    CONSTRAINT news_send_approvals_expected_version CHECK (expected_version > 0)
);

COMMENT ON TABLE news_send_approvals IS
    'News sends approved in core (POST /v1/news_sends/approved): approver, submitter and core''s Idempotency-Key. Account erasure replaces the two people.';

RESET lock_timeout;
