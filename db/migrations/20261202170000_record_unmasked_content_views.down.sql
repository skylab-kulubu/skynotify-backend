-- Back to 'variables' and 'patterns' alone for what is written from now on.
-- The records of mail opened as sent (masked_by 'none') stay: the constraint
-- comes back NOT VALID, so they are not checked.
SET lock_timeout = '5s';

ALTER TABLE sent_content_views
    DROP CONSTRAINT sent_content_views_masked_by_check,
    ADD CONSTRAINT sent_content_views_masked_by_check CHECK (masked_by IN ('variables', 'patterns')) NOT VALID;

COMMENT ON TABLE sent_content_views IS
    'Each opening of a sensitive send''s masked content: who, which send and queue row, when. Account erasure replaces the actor.';

RESET lock_timeout;
