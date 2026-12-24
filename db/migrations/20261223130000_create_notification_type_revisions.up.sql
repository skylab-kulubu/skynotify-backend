-- An operator may change a notification type's channels and inbox text
-- (PATCH /v1/notification_types/{key}), and the Template seed no longer
-- writes over that change unasked.
--
-- notification_types:
--   revision             goes up by one with every write that changes the
--                        type; an operator's write names the one it read.
--   seeded_revision      the last revision the Template seed wrote, or found
--                        as it wants it.
--   operator_changed_at, operator_changed_by (a Keycloak subject)
--                        set while the type is as an operator left it; a
--                        seed that goes through empties both. A seed that
--                        would change what the operator set is refused while
--                        they are set, unless it is forced.
--   sample_variables     one notification's variables as an example: the
--                        names an operator's inbox text may use, and what a
--                        preview is rendered with.
--
-- notification_type_revisions: every revision whole (snapshot: category,
--   required, default_channels, lane, inbox, sample_variables), who wrote it
--   and when. Account erasure puts Silinmiş kullanıcı in the author's place.
--   Every type starts with revision 1, the seed's, as it is now.
--
-- Defaulted and nullable columns and a new table: an image from before this
-- one neither reads nor writes them (docs/database-migrations.md, expand). A
-- type such an image writes after a rollback keeps its revision number.
SET lock_timeout = '5s';

ALTER TABLE notification_types
    ADD COLUMN revision            INTEGER NOT NULL DEFAULT 1,
    ADD COLUMN seeded_revision     INTEGER,
    ADD COLUMN operator_changed_at TIMESTAMPTZ,
    ADD COLUMN operator_changed_by TEXT,
    ADD COLUMN sample_variables    JSONB;

CREATE TABLE notification_type_revisions
(
    type        TEXT        NOT NULL REFERENCES notification_types (key) ON DELETE CASCADE,
    revision    INTEGER     NOT NULL,
    author_kind TEXT        NOT NULL
        CONSTRAINT notification_type_revisions_author_kind CHECK (author_kind IN ('seed', 'operator')),
    author_sub  TEXT,
    author_name TEXT,
    snapshot    JSONB       NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (type, revision)
);

COMMENT ON TABLE notification_type_revisions IS
    'Every revision of a notification type whole: its category, required, default channels, lane, inbox text and sample variables, who wrote it (the Template seed or an operator) and when.';
COMMENT ON COLUMN notification_type_revisions.author_sub IS
    'The writer''s Keycloak subject; Silinmiş kullanıcı after their account erasure.';

INSERT INTO notification_type_revisions (type, revision, author_kind, snapshot, created_at)
SELECT t.key,
       1,
       'seed',
       jsonb_build_object(
               'category', t.category,
               'required', t.required,
               'default_channels', to_jsonb(t.default_channels),
               'lane', t.lane,
               'inbox', CASE
                            WHEN v.type IS NOT NULL
                                THEN jsonb_build_object('title', v.title, 'summary', v.summary, 'link', v.link) END,
               'sample_variables', NULL::jsonb),
       t.updated_at
FROM notification_types t
         LEFT JOIN notification_variants v ON v.type = t.key AND v.channel = 'inbox';

UPDATE notification_types
SET seeded_revision = 1;

RESET lock_timeout;
