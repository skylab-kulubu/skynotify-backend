-- Who downloaded a CSV file (GET /v1/mail_tasks/{id}/recipients.csv,
-- /v1/mail_tasks.csv, /v1/suppressions.csv): written before the file's first
-- byte is sent, as a read of a person's mail history is
-- (recipient_history_views).
--
--   kind       recipients (one send's people), sends (the send list with its
--              totals) or suppressions (the suppression list).
--   task_id    the send, for recipients; no foreign key, so the record is
--              written without a lock on mail_tasks.
--   filters    what narrowed the file, by query parameter. A search text or
--              a sender can be a person: only that one was given is kept
--              (true), never its value.
--   row_count  how many rows the file had to hold when it was asked for.
--   actor_sub  who downloaded it, as their token named them.
--   actor_name the name their token carried then.
--
-- Kept SENT_CONTENT_VIEWS_RETENTION_DAYS, then the content sweep deletes it.
-- Account erasure replaces the actor with Silinmiş kullanıcı
-- (docs/data-lifecycle.md).
--
-- A new table only: an image from before neither reads nor writes it
-- (docs/database-migrations.md, expand).
SET lock_timeout = '5s';

CREATE TABLE csv_downloads
(
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind       TEXT        NOT NULL,
    task_id    UUID,
    filters    JSONB       NOT NULL DEFAULT '{}',
    row_count  BIGINT      NOT NULL,
    actor_sub  TEXT,
    actor_name TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT csv_downloads_kind CHECK (kind IN ('recipients', 'sends', 'suppressions')),
    CONSTRAINT csv_downloads_task CHECK ((kind = 'recipients') = (task_id IS NOT NULL)),
    CONSTRAINT csv_downloads_row_count CHECK (row_count >= 0)
);

COMMENT ON TABLE csv_downloads IS
    'Each CSV download of a send''s recipients, the send list or the suppression list: who, when, how many rows. No address. Account erasure replaces the actor.';

CREATE INDEX idx_csv_downloads_created ON csv_downloads (created_at);
CREATE INDEX idx_csv_downloads_actor ON csv_downloads (actor_sub);

RESET lock_timeout;
