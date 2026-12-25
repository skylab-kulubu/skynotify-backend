-- A draft keeps where its send is to go, and what its inbox items are to say
-- (docs/gonderim-taslagi.md), as its author left them: both NULL when nothing
-- was said, which sends mail alone. Checked when the draft is sent.
SET lock_timeout = '5s';

ALTER TABLE mail_task_drafts
    ADD COLUMN channels TEXT[],
    ADD COLUMN inbox    JSONB;

COMMENT ON COLUMN mail_task_drafts.channels IS
    'Where the send is to go: email, inbox. NULL when it was not said (email).';
COMMENT ON COLUMN mail_task_drafts.inbox IS
    'What the send''s inbox items are to say: {title, summary, link}; NULL for nothing.';

RESET lock_timeout;
