-- Drops the drafts of the sends, with what their authors wrote in them. An image
-- from before neither reads nor writes either table.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS mail_task_draft_sends;
DROP TABLE IF EXISTS mail_task_drafts;

RESET lock_timeout;
