-- Nothing is masked any more (Yusuf, 2026-11-24; ADR-0074 addendum 2026-11-24
-- item 3): skynotify:mails:read reads every send's content as sent, a code or
-- a one-time link included, and the content sweep no longer masks a sensitive
-- send. Each opening of a sensitive send's mail is still recorded
-- (sent_content_views), now also of mail opened as sent: masked_by 'none'.
-- 'variables' and 'patterns' stay for the sends masked until now, which stay
-- masked (the raw mail was not kept).
--
-- Expand only: an image from before writes 'variables' or 'patterns' alone
-- and reads 'none' as any text. The columns, the trigger and the functions of
-- masking (20261013140000 and after) stay for that image, and go in a later
-- contract.
SET lock_timeout = '5s';

ALTER TABLE sent_content_views
    DROP CONSTRAINT sent_content_views_masked_by_check,
    ADD CONSTRAINT sent_content_views_masked_by_check CHECK (masked_by IN ('variables', 'patterns', 'none'));

COMMENT ON TABLE sent_content_views IS
    'Each opening of a sensitive send''s content — as sent (masked_by none), or masked by an older release: who, which send and queue row, when. Account erasure replaces the actor.';

RESET lock_timeout;
