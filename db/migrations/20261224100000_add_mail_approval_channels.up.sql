-- A request for approval names where its send goes, as a direct send does
-- (mail_tasks.channels, 20261223180000; docs/inbox.md, "Mail onayından geçen
-- gönderim"): the approver sees it, may change it, and the approval writes it
-- on the sends.
--
--   mail_approvals.channels  email, inbox, or both.
--   mail_approvals.inbox     what the inbox items say ({title, summary,
--                            link}); NULL without the inbox channel, and once
--                            an account erasure emptied a text naming the
--                            person: the request is then not sent until the
--                            text is written again.
--
-- Expand only: an image from before writes neither column, so its requests
-- are e-mail. It reads neither either: a request to the inbox it approves
-- goes out as mail alone. MANUAL_INBOX_CHANNEL stays off until every replica
-- runs the new image.
SET lock_timeout = '5s';

ALTER TABLE mail_approvals
    ADD COLUMN channels TEXT[] NOT NULL DEFAULT '{email}',
    ADD COLUMN inbox    JSONB,
    ADD CONSTRAINT mail_approvals_channels
        CHECK (cardinality(channels) > 0 AND channels <@ '{email,inbox}'::text[]) NOT VALID;

COMMENT ON COLUMN mail_approvals.channels IS
    'Where the send goes once approved: email, inbox (the people''s in-app inbox), or both.';
COMMENT ON COLUMN mail_approvals.inbox IS
    'What the send''s inbox items are to say: {title, summary, link}; NULL without the inbox channel, or once the text was erased.';

RESET lock_timeout;
