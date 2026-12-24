-- The types stay as they are now; their history, who changed them and their
-- sample variables go. An inbox text kept for a type that does not go to the
-- inbox stays in notification_variants, where the image before never kept one
-- and does not read it.
SET lock_timeout = '5s';

DROP TABLE notification_type_revisions;

ALTER TABLE notification_types
    DROP COLUMN revision,
    DROP COLUMN seeded_revision,
    DROP COLUMN operator_changed_at,
    DROP COLUMN operator_changed_by,
    DROP COLUMN sample_variables;

RESET lock_timeout;
