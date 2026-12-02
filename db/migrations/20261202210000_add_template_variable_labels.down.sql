-- The labels go; the rows and every version stay as they are, so no mail
-- changes. The panel shows each variable by its name again.
ALTER TABLE templates
    DROP CONSTRAINT IF EXISTS templates_operator_variable_labels_valid,
    DROP CONSTRAINT IF EXISTS templates_seed_variable_labels_valid,
    DROP COLUMN IF EXISTS operator_variable_labels,
    DROP COLUMN IF EXISTS seed_variable_labels;

DROP FUNCTION IF EXISTS variable_labels_valid(JSONB);
