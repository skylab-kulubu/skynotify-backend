-- Test mails (POST /v1/mail_tasks/test, POST /v1/news_sends/test): the mail of
-- a send that is not made yet, to a few addresses of the sender's choosing.
--
-- mail_tasks.test_send marks the queued mail of one, so that no list, count,
-- file or report of the sends has it. A test before this column is not marked.
--
-- mail_test_sends is who sent a test, when, of which template version, to how
-- many addresses and how many of them it went to. Written with the mail, and
-- also when it went to none. Its rows of the last hour are the person's hourly
-- limit too (internal/mailer/test_mail.go), one count for every process.
--
--   kind       send (a send's test) or news (a News record's).
--   task_id    the queued mail, if any; no foreign key, so the record is
--              written without a lock on mail_tasks.
--   actor_sub  who sent it, as their token named them.
--   actor_name the name their token carried then.
--
-- No address. Kept SENT_CONTENT_VIEWS_RETENTION_DAYS, then the content sweep
-- deletes it. Account erasure replaces the actor with Silinmiş kullanıcı
-- (docs/data-lifecycle.md).
--
-- Expand only: a NOT NULL column with a constant default is a catalog change,
-- and an image from before neither reads nor writes any of this.
SET lock_timeout = '5s';

ALTER TABLE mail_tasks
    ADD COLUMN test_send BOOLEAN NOT NULL DEFAULT false;

COMMENT ON COLUMN mail_tasks.test_send IS
    'A test mail (POST /mail_tasks/test, /news_sends/test): in no list, count, file or report of the sends.';

CREATE TABLE mail_test_sends
(
    id                  BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind                TEXT        NOT NULL,
    task_id             UUID,
    template_id         UUID        NOT NULL,
    template_version_id UUID,
    recipients          INT         NOT NULL,
    queued              INT         NOT NULL,
    actor_sub           TEXT        NOT NULL,
    actor_name          TEXT,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT mail_test_sends_kind CHECK (kind IN ('send', 'news')),
    CONSTRAINT mail_test_sends_counts CHECK (recipients > 0 AND queued BETWEEN 0 AND recipients),
    CONSTRAINT mail_test_sends_task CHECK (queued = 0 OR task_id IS NOT NULL)
);

COMMENT ON TABLE mail_test_sends IS
    'Each test mail: who sent it, when, of which template version, to how many addresses. No address. The last hour''s are the person''s limit. Account erasure replaces the actor.';

CREATE INDEX idx_mail_test_sends_created ON mail_test_sends (created_at);
CREATE INDEX idx_mail_test_sends_actor ON mail_test_sends (actor_sub, created_at);

RESET lock_timeout;
