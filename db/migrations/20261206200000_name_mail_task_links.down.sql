-- The columns go. UNIQUE (task_id, url) does not come back: the image after
-- may have written two rows of one address (two buttons), and an image from
-- before reads them as two links of one address (its redirect resolves each
-- by its own token).
SET lock_timeout = '5s';

ALTER TABLE mail_task_links
    DROP CONSTRAINT IF EXISTS mail_task_links_role,
    DROP CONSTRAINT IF EXISTS mail_task_links_label_cleared,
    DROP CONSTRAINT IF EXISTS mail_task_links_label_named,
    DROP CONSTRAINT IF EXISTS mail_task_links_label_source,
    DROP CONSTRAINT IF EXISTS mail_task_links_label_length,
    DROP COLUMN IF EXISTS role,
    DROP COLUMN IF EXISTS label_source,
    DROP COLUMN IF EXISTS label;

RESET lock_timeout;
