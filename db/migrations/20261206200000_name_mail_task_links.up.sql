-- A tracked link's name and role (hub ticket skynotify-frontend-rewrite 22):
-- each <a> of a send is a link of its own, named as the mail writes it, and
-- the links the theme adds are told apart from the mail's own.
--
--   label        the anchor's text (blanks collapsed, at most 200
--                characters), or its image's alt text; null when the text
--                differs between recipients (personal), the image has no alt
--                text (none), and once the link's address is emptied (a year
--                on, or erased: label goes with url, url_cleared_reason).
--   label_source text, alt, none or personal; null on a row from before.
--   role         content (the mail's own link) or system (one the theme marks
--                data-skynotify-link="system"); null on a row from before, and
--                on a send whose mail carries the theme without its frame
--                mark (its links cannot be told from the theme's). Kept when
--                the address and label are emptied: the counts that stay are
--                read by it.
--
-- UNIQUE (task_id, url) goes: two buttons to one address are two rows.
-- (task_id, position) stays unique.
--
-- Expand: new nullable columns and a dropped constraint. An image from before
-- writes neither column (its rows stay null and read as from before) and
-- reads rows with the same address twice as two links of one address: its
-- redirect resolves each by its own token, and its mailer points every anchor
-- of the address at one of them (docs/database-migrations.md).
SET lock_timeout = '5s';

ALTER TABLE mail_task_links
    DROP CONSTRAINT IF EXISTS mail_task_links_task_url,
    ADD COLUMN label        TEXT,
    ADD COLUMN label_source TEXT,
    ADD COLUMN role         TEXT,
    ADD CONSTRAINT mail_task_links_label_length CHECK (label IS NULL OR char_length(label) BETWEEN 1 AND 200),
    ADD CONSTRAINT mail_task_links_label_source CHECK (label_source IN ('text', 'alt', 'none', 'personal')),
    ADD CONSTRAINT mail_task_links_label_named CHECK (label IS NULL OR label_source IN ('text', 'alt')),
    ADD CONSTRAINT mail_task_links_label_cleared CHECK (label IS NULL OR url IS NOT NULL),
    ADD CONSTRAINT mail_task_links_role CHECK (role IN ('content', 'system'));

COMMENT ON COLUMN mail_task_links.label IS
    'The link''s text, or its image''s alt text, as every recipient''s mail has it; null when personal or none, and once url is emptied.';
COMMENT ON COLUMN mail_task_links.label_source IS
    'Where label comes from: text, alt, none (an image without alt text) or personal (differs between recipients, not kept); null on a row from before.';
COMMENT ON COLUMN mail_task_links.role IS
    'content (the mail''s own link) or system (marked by the theme); null on a row from before or when the theme''s links could not be told apart. Kept when url and label are emptied.';

RESET lock_timeout;
