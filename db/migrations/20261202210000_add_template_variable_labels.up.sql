-- A Mail template's variable labels: the name a person reads for a variable,
-- in Turkish, where the panel would otherwise show `.EventUrl` or `ctaUrl`.
-- Like the Required variables they belong to the template, not to a version:
-- a label describes a variable whatever version references it, and changing
-- one records no version (so a request waiting on approval is not
-- republished). Two sets, so neither writer overwrites the other:
--
--   * seed_variable_labels — declared in the repo beside the Template key,
--     written only by the Template seed;
--   * operator_variable_labels — written in the panel; an operator's label
--     wins over the seed's for the same name, and removing it brings the
--     seed's back.
--
-- Each is a JSON array sorted by name, byte by byte, each name once:
-- [{"name": "EventUrl", "label": "Etkinlik bağlantısı", "description": null}].
--
-- Expand only: an image from before never reads or writes them.
SET lock_timeout = '5s';

CREATE FUNCTION variable_labels_valid(labels JSONB) RETURNS BOOLEAN
    LANGUAGE sql
    IMMUTABLE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE
           WHEN jsonb_typeof(labels) IS DISTINCT FROM 'array' THEN false
           ELSE NOT EXISTS (SELECT 1
                            FROM jsonb_array_elements(labels) AS entry
                            WHERE jsonb_typeof(entry) <> 'object'
                               OR jsonb_typeof(entry -> 'name') IS DISTINCT FROM 'string'
                               OR jsonb_typeof(entry -> 'label') IS DISTINCT FROM 'string'
                               OR btrim(entry ->> 'label') = ''
                               OR char_length(entry ->> 'label') > 80
                               OR COALESCE(jsonb_typeof(entry -> 'description'), 'null') NOT IN ('string', 'null')
                               OR char_length(COALESCE(entry ->> 'description', '')) > 300)
               AND required_variable_names_valid(contract_variable_names(labels))
               AND (SELECT count(DISTINCT name) = count(*) FROM unnest(contract_variable_names(labels)) AS name)
           END
$$;

ALTER TABLE templates
    ADD COLUMN seed_variable_labels     JSONB NOT NULL DEFAULT '[]',
    ADD COLUMN operator_variable_labels JSONB NOT NULL DEFAULT '[]',
    ADD CONSTRAINT templates_seed_variable_labels_valid CHECK (variable_labels_valid(seed_variable_labels)),
    ADD CONSTRAINT templates_operator_variable_labels_valid CHECK (variable_labels_valid(operator_variable_labels));

COMMENT ON COLUMN templates.seed_variable_labels IS
    'Variable labels from the repo, sorted by name: [{name, label, description}]. Written only by the Template seed.';
COMMENT ON COLUMN templates.operator_variable_labels IS
    'Variable labels operators wrote in the panel, sorted by name: [{name, label, description}]. One wins over the seed''s label of the same name.';

RESET lock_timeout;
