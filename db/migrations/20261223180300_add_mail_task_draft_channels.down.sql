-- A draft that was to go to the inbox alone would go out as mail once the
-- columns are gone: it is deleted. One to both stays, a draft of its mail.
SET lock_timeout = '5s';

DELETE FROM mail_task_drafts WHERE 'inbox' = ANY (channels) AND NOT 'email' = ANY (channels);

ALTER TABLE mail_task_drafts
    DROP COLUMN inbox,
    DROP COLUMN channels;

RESET lock_timeout;
