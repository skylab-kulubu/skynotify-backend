-- The mails sent since a moment (BounceRate, the suppression page's rates of
-- the last days). idx_mail_queue_sent_created_at is on created_at, so it
-- cannot tell them: the query read every mail ever sent.
--
-- CONCURRENTLY: building it does not hold back the queue's writes. It cannot
-- run in a transaction, so this file holds this statement alone and has no
-- lock_timeout (docs/database-migrations.md, expand; a failed build leaves an
-- INVALID index of this name: dirty version).
-- squawk-ignore require-lock-timeout -- a SET in the same file would put the build in a transaction, and its lock blocks no read or write
CREATE INDEX CONCURRENTLY idx_mail_queue_sent_at
    ON mail_queue (sent_at)
    WHERE status = 'sent';
