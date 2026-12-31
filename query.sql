-- name: CreateTemplate :one
INSERT INTO templates (name, subject, html_content, plain_text_content, react_email_content, key)
VALUES ($1, $2, $3, $4, $5, sqlc.narg(key)::text)
RETURNING *;

-- name: GetTemplateByKey :one
SELECT *
FROM templates
WHERE key = $1
  AND archived_at IS NULL;

-- name: UpsertTemplateByKey :one
INSERT INTO templates (key, name, subject, html_content, plain_text_content, react_email_content, system,
                       contract_required_variables, content_sensitive, sensitive_variables, seed_variable_labels)
VALUES (sqlc.arg(key)::text,
        sqlc.arg(name)::text,
        sqlc.arg(subject)::text,
        sqlc.arg(html_content)::text,
        sqlc.arg(plain_text_content)::text,
        sqlc.arg(react_email_content)::text,
        sqlc.arg(system)::boolean,
        COALESCE(sqlc.narg(contract_required_variables)::jsonb, '[]'),
        sqlc.narg(content_sensitive)::boolean,
        sqlc.narg(sensitive_variables)::text[],
        COALESCE(sqlc.narg(seed_variable_labels)::jsonb, '[]'))
-- The seed writes everything it sends, the subject included. It is the
-- caller that keeps an operator's change — the subject too — from being
-- overwritten: it refuses the seed before it gets here unless it is forced
-- (ADR-0047), which is what replaced leaving the subject alone on every seed.
ON CONFLICT (key) DO UPDATE
    SET name                = EXCLUDED.name,
        subject             = EXCLUDED.subject,
        html_content        = EXCLUDED.html_content,
        plain_text_content  = EXCLUDED.plain_text_content,
        react_email_content = EXCLUDED.react_email_content,
        system              = EXCLUDED.system,
        -- Whether a send's content is sensitive is the seed's too: a seed
        -- that says (true or false) sets it, a seed that does not (NULL)
        -- leaves it.
        content_sensitive   = COALESCE(sqlc.narg(content_sensitive)::boolean, templates.content_sensitive),
        -- So are the variables that carry a credential (masked whole until
        -- masking stopped; kept): a seed that sends a list (sorted, each name once,
        -- by the caller; [] clears it) replaces it, a seed that sends none
        -- (NULL) leaves it.
        sensitive_variables = COALESCE(sqlc.narg(sensitive_variables)::text[], templates.sensitive_variables),
        -- The contract set is the seed's, like the key: a seed that sends one
        -- replaces it (sorted, each name once, by the caller), a seed that
        -- sends none (NULL) leaves it. A name the contract now declares leaves
        -- the operators' set, so the two never share one and it shows as
        -- locked.
        contract_required_variables = COALESCE(sqlc.narg(contract_required_variables)::jsonb,
                                               templates.contract_required_variables),
        operator_required_variables = ARRAY(SELECT name
                                            FROM unnest(templates.operator_required_variables) AS name
                                            WHERE name <> ALL (contract_variable_names(
                                                    COALESCE(sqlc.narg(contract_required_variables)::jsonb,
                                                             templates.contract_required_variables)))
                                            ORDER BY name COLLATE "C"),
        -- So are the repo's variable labels: a seed that sends them (sorted,
        -- each name once, by the caller) replaces the seed's set, a seed that
        -- sends none (NULL) leaves it. The operators' labels are theirs and
        -- stay: one wins over the seed's of the same name when served.
        seed_variable_labels = COALESCE(sqlc.narg(seed_variable_labels)::jsonb, templates.seed_variable_labels),
        archived_at         = NULL,
        archived_by         = NULL,
        -- A seed that goes through settles any seed refused before it.
        seed_refused_at             = NULL,
        seed_refused_rules          = NULL,
        seed_refused_payload_sha256 = NULL,
        updated_at          = NOW()
RETURNING *;

-- Keeps on a template that a Template seed was refused, and why. Refusing the
-- content refused last time again keeps when it was first refused; other
-- content starts over. Nothing that is sent changes, so updated_at stays.
-- name: RecordSeedRefusal :exec
UPDATE templates
SET seed_refused_at             = CASE
                                      WHEN seed_refused_payload_sha256 = sqlc.arg(payload_sha256)::text
                                          THEN seed_refused_at
                                      ELSE NOW()
    END,
    seed_refused_rules          = sqlc.arg(rules)::text[],
    seed_refused_payload_sha256 = sqlc.arg(payload_sha256)::text
WHERE id = sqlc.arg(id);

-- name: GetTemplateById :one
SELECT *
FROM templates
WHERE id = $1
  AND archived_at IS NULL;

-- name: GetTemplateByIdIncludingArchived :one
SELECT *
FROM templates
WHERE id = $1;

-- A NULL search lists every template; else those whose name, key or subject
-- contains it, as skynotify_search_fold() compares them (as do the counts and the other lifecycles).
-- name: GetAllTemplates :many
SELECT *
FROM templates
WHERE archived_at IS NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY created_at DESC
LIMIT $1 OFFSET $2;

-- name: CountTemplates :one
SELECT count(*)
FROM templates
WHERE archived_at IS NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0);

-- name: GetArchivedTemplates :many
SELECT *
FROM templates
WHERE archived_at IS NOT NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY archived_at DESC
LIMIT $1 OFFSET $2;

-- name: CountArchivedTemplates :one
SELECT count(*)
FROM templates
WHERE archived_at IS NOT NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0);

-- name: GetAllTemplatesIncludingArchived :many
SELECT *
FROM templates
WHERE (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY created_at DESC
LIMIT $1 OFFSET $2;

-- name: CountAllTemplatesIncludingArchived :one
SELECT count(*)
FROM templates
WHERE (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0);

-- name: UpdateTemplate :one
UPDATE templates
SET name                = $2,
    subject             = $3,
    html_content        = $4,
    plain_text_content  = $5,
    react_email_content = $6,
    key                 = sqlc.narg(key)::text,
    updated_at          = NOW()
WHERE id = $1
  AND archived_at IS NULL
RETURNING *;

-- name: ArchiveTemplate :one
UPDATE templates
SET archived_by = CASE
                      WHEN archived_at IS NULL THEN sqlc.narg(archived_by)::text
                      ELSE archived_by
                  END,
    archived_at = COALESCE(archived_at, NOW()),
    updated_at = CASE WHEN archived_at IS NULL THEN NOW() ELSE updated_at END
WHERE id = sqlc.arg(id)
  AND system = false
RETURNING *;

-- Required variable sets are sorted byte by byte (COLLATE "C"), the order the
-- handler sorts a contract set in and a missing list comes in, whatever the
-- database's collation.
--
-- Marks a variable of a template in use as required by operators. A name
-- already in either set changes nothing: one the contract declares is required
-- already, and stays the contract's. Takes the row's lock, so the caller can
-- check the body against the sets it returns before committing.
-- Sets whether the content of the template's sends is shown, as the panel
-- does; like a Required variable, a setting of the row: no version, and
-- updated_at stays. An archived template is not found.
-- name: SetTemplateContentSensitive :one
UPDATE templates
SET content_sensitive = sqlc.arg(content_sensitive)::boolean
WHERE id = sqlc.arg(id)
  AND archived_at IS NULL
RETURNING *;

-- name: RecordTemplateContentSensitiveEvent :exec
INSERT INTO template_content_sensitive_events (template_id, actor_kind, actor_sub, actor_name, old_value, new_value)
VALUES (sqlc.arg(template_id), sqlc.arg(actor_kind), sqlc.narg(actor_sub), sqlc.narg(actor_name),
        sqlc.narg(old_value), sqlc.narg(new_value));

-- A template's content_sensitive changes, newest first.
-- name: ListTemplateContentSensitiveEvents :many
SELECT id, template_id, actor_kind, actor_sub, actor_name, old_value, new_value, created_at
FROM template_content_sensitive_events
WHERE template_id = sqlc.arg(template_id)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountTemplateContentSensitiveEvents :one
SELECT count(*)
FROM template_content_sensitive_events
WHERE template_id = sqlc.arg(template_id);

-- name: AddOperatorRequiredVariable :one
UPDATE templates
SET operator_required_variables = CASE
                                      WHEN sqlc.arg(name)::text = ANY (contract_variable_names(contract_required_variables))
                                          THEN operator_required_variables
                                      ELSE ARRAY(SELECT DISTINCT n COLLATE "C"
                                                 FROM unnest(array_append(operator_required_variables, sqlc.arg(name)::text)) AS n
                                                 ORDER BY n COLLATE "C")
    END
WHERE id = sqlc.arg(id)
  AND archived_at IS NULL
RETURNING *;

-- Releases a variable operators marked. It cannot release a contract one: the
-- sets never share a name, so a contract name is simply not in the operators'
-- set, and the caller sees it in the contract set it returns.
-- name: RemoveOperatorRequiredVariable :one
UPDATE templates
SET operator_required_variables = array_remove(operator_required_variables, sqlc.arg(name)::text)
WHERE id = sqlc.arg(id)
  AND archived_at IS NULL
RETURNING *;

-- Writes an operator's label for a variable of a template in use, replacing
-- the one they wrote before; the set stays sorted by name, byte by byte. Like
-- a Required variable, a setting of the row: no version, and updated_at stays.
-- name: SetOperatorVariableLabel :one
UPDATE templates
SET operator_variable_labels = (SELECT COALESCE(jsonb_agg(entry ORDER BY entry ->> 'name' COLLATE "C"), '[]')
                                FROM (SELECT entry
                                      FROM jsonb_array_elements(templates.operator_variable_labels) AS entry
                                      WHERE entry ->> 'name' <> sqlc.arg(name)::text
                                      UNION ALL
                                      SELECT jsonb_build_object('name', sqlc.arg(name)::text,
                                                                'label', sqlc.arg(label)::text,
                                                                'description', sqlc.narg(description)::text)) AS entries)
WHERE id = sqlc.arg(id)
  AND archived_at IS NULL
RETURNING *;

-- Removes an operator's label, so the seed's (if any) shows again. A name
-- with no operator's label changes nothing.
-- name: RemoveOperatorVariableLabel :one
UPDATE templates
SET operator_variable_labels = (SELECT COALESCE(jsonb_agg(entry ORDER BY entry ->> 'name' COLLATE "C"), '[]')
                                FROM jsonb_array_elements(templates.operator_variable_labels) AS entry
                                WHERE entry ->> 'name' <> sqlc.arg(name)::text)
WHERE id = sqlc.arg(id)
  AND archived_at IS NULL
RETURNING *;

-- name: RestoreTemplate :one
UPDATE templates
SET archived_at = NULL,
    archived_by = NULL,
    updated_at = CASE WHEN archived_at IS NULL THEN updated_at ELSE NOW() END
WHERE id = $1
RETURNING *;


-- Records what a template row now holds as a new Mail template version,
-- published at once, and makes the row a copy of it. This is the expand step
-- for the writers that still write the row directly — the old panel's create
-- and edit, and the Template seed's by-key upsert: each runs this after its
-- row write, in the same transaction, so the version is what the row ended up
-- with, not what the request asked for.
--
-- Those writers send a subject, a render and at most a JSX source, so the
-- version starts from the published one and replaces only what they changed:
--   * The name, the subject and the render are the row's.
--   * If the body — html_content, plain_text_content and the JSX source — is
--     the published version's, the Main source and every source stay as they
--     were: the old panel sends a stored body back untouched when only the
--     wording around it changed.
--   * Otherwise the body is new. react_email_content with a JSX source in it
--     (template_jsx_source decides) makes JSX the Main source with that text;
--     without one — the seed's pointer comment, or nothing — html_content is
--     the HTML source and the Main source.
--   * Sources in the other Authoring modes are carried over.
-- A row with no published version yet — written before versions were kept,
-- or by the old binary between the migration and this one — is taken as it
-- now is. When the result is the published version over again, nothing is
-- recorded: the write changed nothing a version holds.
--
-- The version is numbered after the template's last one; the row write before
-- this holds the row's lock, so two writers cannot take the same number. Its
-- base is the version the row was a copy of until now. A Template seed's
-- version also keeps the subject the seed sent, requested_subject.
--
-- Affects one row when a version was recorded and none when not.
-- name: RecordTemplateRowAsVersion :execrows
WITH written AS (SELECT t.id,
                        t.name,
                        t.subject,
                        t.html_content,
                        t.plain_text_content,
                        t.published_version_id,
                        template_jsx_source(t.react_email_content) AS jsx_source
                 FROM templates t
                 WHERE t.id = sqlc.arg(template_id)),
     candidate AS (SELECT w.id                                                        AS template_id,
                          w.name,
                          w.subject,
                          COALESCE(w.jsx_source, p.jsx_source)                        AS jsx_source,
                          p.visual_source,
                          CASE
                              WHEN body.kept OR w.jsx_source IS NOT NULL THEN p.html_source
                              ELSE w.html_content
                              END                                                     AS html_source,
                          CASE
                              WHEN body.kept THEN p.main_mode
                              WHEN w.jsx_source IS NOT NULL THEN 'jsx'::authoring_mode
                              ELSE 'html'::authoring_mode
                              END                                                     AS main_mode,
                          w.html_content,
                          w.plain_text_content,
                          p.id                                                        AS published_id,
                          (p.name, p.subject, p.jsx_source, p.visual_source, p.html_source, p.main_mode,
                           p.html_content, p.plain_text_content)                      AS published_content
                   FROM written w
                            LEFT JOIN template_versions p ON p.id = w.published_version_id
                            CROSS JOIN LATERAL (SELECT p.id IS NOT NULL
                                                           AND w.html_content = p.html_content
                                                           AND w.plain_text_content = p.plain_text_content
                                                           AND w.jsx_source IS NOT DISTINCT FROM p.jsx_source AS kept) body),
     version AS (
         INSERT INTO template_versions (template_id, seq, name, subject, jsx_source, visual_source, html_source, main_mode,
                                        html_content, plain_text_content, author_kind, author_sub, author_name,
                                        requested_subject, published_at, base_version_id)
             SELECT c.template_id,
                    COALESCE((SELECT max(v.seq) FROM template_versions v WHERE v.template_id = c.template_id), 0) + 1,
                    c.name,
                    c.subject,
                    c.jsx_source,
                    c.visual_source,
                    c.html_source,
                    c.main_mode,
                    c.html_content,
                    c.plain_text_content,
                    sqlc.arg(author_kind)::template_author_kind,
                    sqlc.narg(author_sub)::text,
                    sqlc.narg(author_name)::text,
                    sqlc.narg(requested_subject)::text,
                    NOW(),
                    c.published_id
             FROM candidate c
             WHERE c.published_id IS NULL
                OR (c.name, c.subject, c.jsx_source, c.visual_source, c.html_source, c.main_mode,
                    c.html_content, c.plain_text_content) IS DISTINCT FROM c.published_content
             RETURNING id, template_id)
UPDATE templates t
SET published_version_id = version.id
FROM version
WHERE t.id = version.template_id;

-- A template's Mail template versions, newest first, without their sources or
-- render. A NULL published lists every version; true only published ones,
-- false only drafts, discarded ones included.
-- name: ListTemplateVersions :many
SELECT *
FROM template_version_summaries
WHERE template_id = $1
  AND (sqlc.narg(published)::boolean IS NULL OR (published_at IS NOT NULL) = sqlc.narg(published)::boolean)
ORDER BY seq DESC
LIMIT $2 OFFSET $3;

-- name: CountTemplateVersions :one
SELECT count(*)
FROM template_versions
WHERE template_id = $1
  AND (sqlc.narg(published)::boolean IS NULL OR (published_at IS NOT NULL) = sqlc.narg(published)::boolean);

-- One version of one template, whole. A version of another template is not
-- found here.
-- name: GetTemplateVersion :one
SELECT sqlc.embed(s),
       v.jsx_source,
       v.visual_source,
       v.html_source,
       v.html_content,
       v.plain_text_content
FROM template_version_summaries s
         JOIN template_versions v ON v.id = s.id
WHERE s.template_id = sqlc.arg(template_id)
  AND s.id = sqlc.arg(id);

-- Takes a template row's lock for a write that does not change the row first —
-- saving a draft, restoring a version, publishing, discarding. A version is
-- numbered after the lock is taken, and the old panel's and the seed's writes
-- take the same lock by updating the row, so every writer of one template
-- numbers its version in turn. An archived template is not found here, as it
-- is not for any other write.
-- name: LockTemplate :one
SELECT *
FROM templates
WHERE id = $1
  AND archived_at IS NULL
    FOR UPDATE;

-- Takes the lock of the template a Template key names, archived or not, so
-- the seed's upsert can judge the template before it writes: every other
-- writer of the template waits until it has. No row: the key is new.
-- name: LockTemplateByKey :one
SELECT *
FROM templates
WHERE key = $1
    FOR UPDATE;

-- The last version a Template seed wrote of a template. Seed versions are
-- always published, so this is the seed's last word on the template.
-- name: LastTemplateSeedVersion :one
SELECT *
FROM template_version_summaries
WHERE template_id = $1
  AND author_kind = 'template_seed'
ORDER BY seq DESC
LIMIT 1;

-- An operator's versions of a template numbered after the given one, oldest
-- first, drafts included and discarded drafts left out: operator work a seed
-- written after them would pass over.
-- name: ListOperatorVersionsAfter :many
SELECT *
FROM template_version_summaries
WHERE template_id = sqlc.arg(template_id)
  AND author_kind = 'operator'
  AND discarded_at IS NULL
  AND seq > sqlc.arg(after_seq)::int
ORDER BY seq;

-- name: GetTemplateVersionSummary :one
SELECT *
FROM template_version_summaries
WHERE template_id = $1
  AND id = $2;

-- Each operator's draft in progress on the given templates, newest first: the
-- newest version an operator wrote of a template, when it is neither published
-- nor discarded. An operator's later version supersedes their earlier drafts,
-- so those are not listed, and discarding their newest leaves them none; a
-- draft that someone else's publish made stale still is listed, until its
-- author writes again or discards it.
-- name: ListTemplateDrafts :many
SELECT *
FROM template_version_summaries s
WHERE s.id IN (SELECT DISTINCT ON (v.template_id, v.author_sub) v.id
               FROM template_versions v
               WHERE v.template_id = ANY (sqlc.arg(template_ids)::uuid[])
                 AND v.author_kind = 'operator'
               ORDER BY v.template_id, v.author_sub, v.seq DESC)
  AND s.published_at IS NULL
  AND s.discarded_at IS NULL
ORDER BY s.template_id, s.seq DESC;

-- The Authoring mode of each template's Main source as it is sent: its
-- published version's.
-- name: ListPublishedMainModes :many
SELECT t.id AS template_id, v.main_mode
FROM templates t
         JOIN template_versions v ON v.id = t.published_version_id
WHERE t.id = ANY (sqlc.arg(template_ids)::uuid[]);

-- Whether text is a JSX source by the rule the migration and the old panel's
-- writes read react_email_content with: something other than whitespace and
-- comments is left in it.
-- name: IsJSXSource :one
SELECT (template_jsx_source(sqlc.arg(content)::text) IS NOT NULL)::boolean AS is_source;

-- Writes an operator's draft, numbered after the template's last version,
-- unless the version it continues holds exactly this content already —
-- name, subject, every source, Main source and render, a Visual document compared
-- as JSON rather than as text. Returns the draft it wrote, or the version it
-- would have repeated, and whether it wrote one. The caller holds the template
-- row's lock (LockTemplate).
-- name: RecordTemplateDraft :one
WITH repeated AS (SELECT v.id
                  FROM template_versions v
                  WHERE v.id = sqlc.narg(continued_id)::uuid
                    AND (v.name, v.subject, v.jsx_source, v.visual_source, v.html_source, v.main_mode, v.html_content,
                         v.plain_text_content)
                      IS NOT DISTINCT FROM
                        (sqlc.arg(name)::text, sqlc.arg(subject)::text, sqlc.narg(jsx_source)::text, sqlc.narg(visual_source)::jsonb,
                         sqlc.narg(html_source)::text, sqlc.arg(main_mode)::authoring_mode, sqlc.arg(html_content)::text,
                         sqlc.arg(plain_text_content)::text)),
     written AS (
         INSERT INTO template_versions (template_id, seq, name, subject, jsx_source, visual_source, html_source, main_mode,
                                        html_content, plain_text_content, author_kind, author_sub, author_name,
                                        base_version_id)
             SELECT sqlc.arg(template_id)::uuid,
                    COALESCE((SELECT max(v.seq) FROM template_versions v WHERE v.template_id = sqlc.arg(template_id)::uuid),
                             0) + 1,
                    sqlc.arg(name)::text,
                    sqlc.arg(subject)::text,
                    sqlc.narg(jsx_source)::text,
                    sqlc.narg(visual_source)::jsonb,
                    sqlc.narg(html_source)::text,
                    sqlc.arg(main_mode)::authoring_mode,
                    sqlc.arg(html_content)::text,
                    sqlc.arg(plain_text_content)::text,
                    'operator',
                    sqlc.narg(author_sub)::text,
                    sqlc.narg(author_name)::text,
                    sqlc.narg(base_version_id)::uuid
             WHERE NOT EXISTS (SELECT 1 FROM repeated)
             RETURNING id)
SELECT id, true AS written
FROM written
UNION ALL
SELECT id, false AS written
FROM repeated;

-- Publishes a draft: marks it published and copies it onto the template row,
-- which the send path reads — its name, subject and render. react_email_content,
-- the column the old panel edits, gets the JSX source only when JSX is the
-- Main source, and an empty string otherwise. The old panel re-renders any JSX
-- it finds there and saves that render as the body, and the expand step would
-- then make JSX the Main source: a JSX source kept beside another Main source
-- would reach live mail without anyone choosing it. With nothing there, the
-- old panel refuses to save (it never saves an empty JSX source), so a
-- template whose Main source is not JSX is edited in the editor only. The
-- caller holds the row's lock and has checked that the version is a draft of
-- this template.
-- name: PublishTemplateDraft :one
WITH published AS (
    UPDATE template_versions v
        SET published_at = NOW()
        WHERE v.id = sqlc.arg(version_id)
            AND v.template_id = sqlc.arg(template_id)
            AND v.published_at IS NULL
            AND v.discarded_at IS NULL
        RETURNING v.id, v.template_id, v.name, v.subject, v.jsx_source, v.main_mode, v.html_content, v.plain_text_content)
UPDATE templates t
SET name                 = p.name,
    subject              = p.subject,
    html_content         = p.html_content,
    plain_text_content   = p.plain_text_content,
    react_email_content  = CASE WHEN p.main_mode = 'jsx' THEN p.jsx_source ELSE '' END,
    published_version_id = p.id,
    updated_at           = NOW()
FROM published p
WHERE t.id = p.template_id
RETURNING t.*;

-- Discards a draft: it stays in the history, but it is nobody's draft in
-- progress any more and it is never published. A draft discarded already
-- keeps the time it was. The caller holds the template row's lock and has
-- checked that the version is a draft of this template.
-- name: DiscardTemplateDraft :exec
UPDATE template_versions
SET discarded_at = COALESCE(discarded_at, NOW())
WHERE template_id = sqlc.arg(template_id)
  AND id = sqlc.arg(id)
  AND published_at IS NULL;

-- name: CreateMailingList :one
INSERT INTO mailing_lists (name)
VALUES ($1)
RETURNING *;

-- name: GetMailingListById :one
SELECT *
FROM mailing_lists
WHERE id = $1
  AND archived_at IS NULL;

-- name: GetMailingListByIdIncludingArchived :one
SELECT *
FROM mailing_lists
WHERE id = $1;

-- A NULL search lists every list; else those whose name or description
-- contains it, as skynotify_search_fold() compares them (as do the counts and the other lifecycles).
-- name: GetAllMailingLists :many
SELECT *
FROM mailing_lists
WHERE archived_at IS NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(description, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY created_at DESC
LIMIT $1 OFFSET $2;

-- name: CountMailingLists :one
SELECT count(*)
FROM mailing_lists
WHERE archived_at IS NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(description, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0);

-- name: GetArchivedMailingLists :many
SELECT *
FROM mailing_lists
WHERE archived_at IS NOT NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(description, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY archived_at DESC
LIMIT $1 OFFSET $2;

-- name: CountArchivedMailingLists :one
SELECT count(*)
FROM mailing_lists
WHERE archived_at IS NOT NULL
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(description, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0);

-- name: GetAllMailingListsIncludingArchived :many
SELECT *
FROM mailing_lists
WHERE (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(description, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY created_at DESC
LIMIT $1 OFFSET $2;

-- name: CountAllMailingListsIncludingArchived :one
SELECT count(*)
FROM mailing_lists
WHERE (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(description, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0);

-- name: UpdateMailingList :one
UPDATE mailing_lists
SET name       = $2,
    updated_at = NOW()
WHERE id = $1
  AND archived_at IS NULL
RETURNING *;

-- name: ArchiveMailingList :one
UPDATE mailing_lists
SET archived_by = CASE
                      WHEN archived_at IS NULL THEN sqlc.narg(archived_by)::text
                      ELSE archived_by
                  END,
    archived_at = COALESCE(archived_at, NOW()),
    updated_at = CASE WHEN archived_at IS NULL THEN NOW() ELSE updated_at END
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: RestoreMailingList :one
UPDATE mailing_lists
SET archived_at = NULL,
    archived_by = NULL,
    updated_at = CASE WHEN archived_at IS NULL THEN updated_at ELSE NOW() END
WHERE id = $1
RETURNING *;


-- name: AddRecipientToMailingList :one
WITH target_list AS (
    SELECT mailing_lists.id
    FROM mailing_lists
    WHERE mailing_lists.id = sqlc.arg(mail_list_id)
      AND archived_at IS NULL
), recipient AS (
    INSERT INTO recipients (full_name, email)
        SELECT sqlc.arg(full_name), sqlc.arg(email) FROM target_list
        ON CONFLICT (email) DO UPDATE SET full_name = EXCLUDED.full_name
        RETURNING id, full_name, email, created_at, updated_at),
     association AS (
         INSERT INTO mailing_list_recipients (mail_list_id, recipient_id)
             SELECT sqlc.arg(mail_list_id), id FROM recipient
             ON CONFLICT DO NOTHING)
SELECT *
FROM recipient;

-- name: GetRecipientsByMailingListId :many
SELECT r.*
FROM recipients r
         JOIN mailing_list_recipients mlr ON r.id = mlr.recipient_id
         JOIN mailing_lists ml ON ml.id = mlr.mail_list_id
WHERE mlr.mail_list_id = $1
  AND ml.archived_at IS NULL
ORDER BY r.created_at DESC
LIMIT $2 OFFSET $3;

-- A list's addresses, for the bulk preference check before its send is
-- queued (mailer, preference_gate.go): the send's insert reads the list
-- again, in its transaction.
-- name: GetMailingListAddresses :many
SELECT r.email
FROM recipients r
         JOIN mailing_list_recipients mlr ON r.id = mlr.recipient_id
WHERE mlr.mail_list_id = $1;

-- name: CountRecipientsByMailingListId :one
SELECT count(*)
FROM recipients r
         JOIN mailing_list_recipients mlr ON r.id = mlr.recipient_id
         JOIN mailing_lists ml ON ml.id = mlr.mail_list_id
WHERE mlr.mail_list_id = $1
  AND ml.archived_at IS NULL;

-- An archived list's recipients too, read as they were (GET
-- /mailing_lists/{id}/recipients?lifecycle=all); every write and send still
-- reads the current list only.
-- name: GetRecipientsByMailingListIdIncludingArchived :many
SELECT r.*
FROM recipients r
         JOIN mailing_list_recipients mlr ON r.id = mlr.recipient_id
WHERE mlr.mail_list_id = $1
ORDER BY r.created_at DESC
LIMIT $2 OFFSET $3;

-- name: CountRecipientsByMailingListIdIncludingArchived :one
SELECT count(*)
FROM recipients r
         JOIN mailing_list_recipients mlr ON r.id = mlr.recipient_id
WHERE mlr.mail_list_id = $1;

-- name: GetRecipients :many
SELECT *
FROM recipients
ORDER BY created_at DESC
LIMIT $1 OFFSET $2;

-- name: CountRecipients :one
SELECT count(*)
FROM recipients;

-- name: GetRecipientByEmail :one
SELECT *
FROM recipients
WHERE email = $1;

-- name: UpdateRecipient :one
UPDATE recipients
SET full_name  = $2,
    email      = $3,
    updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: RemoveRecipientFromMailingListByID :exec
DELETE
FROM mailing_list_recipients
WHERE mail_list_id = $1
  AND recipient_id = $2;

-- Takes up to max_rows due rows of the system lane (priority above 0: single
-- mail a person is waiting for) for one process, leased to it: claimed_by
-- names the process, claimed_at starts the lease. The process asks for as
-- many rows as it has idle workers, the system lane first, so no row waits
-- taken in a process's memory and no system row waits behind a bulk one. The
-- lane is written out, not a parameter, so the planner reads the lane's own
-- index (idx_mail_queue_pending_system) whatever plan it keeps.
-- name: ProcessSystemQueueItems :many
UPDATE mail_queue
SET status     = 'processing',
    claimed_at = NOW(),
    claimed_by = sqlc.arg(claimed_by)::text
WHERE id IN (SELECT id
             FROM mail_queue
             WHERE status = 'pending'
               AND priority > 0
               AND next_attempt_at <= NOW()
             ORDER BY next_attempt_at, created_at
             LIMIT sqlc.arg(max_rows)::int FOR UPDATE SKIP LOCKED)
RETURNING *;

-- The same for the bulk lane (lists, groups, approved sends), which reads
-- idx_mail_queue_pending_bulk. The sends that wait share the lane: each gives
-- one row in turn, so a small send does not wait for a large one queued before
-- it to end, and a send alone has the whole lane. The rows of one operation are
-- one send, by their mail_tasks.created_at: an approved send to named people is
-- a mail_tasks row a person, written together. The turn goes from after, the
-- created_at of the send that gave the last row (mailer, budget.go), to the
-- older sends and then from the newest again: a send queued meanwhile waits for
-- the next round, so none is passed over for ever. Within a send the rows go
-- oldest due first; they are due at one instant, so the id orders them.
-- GetConsentGateNextRows and GetPreferenceGateNextRows foresee this order: the
-- three change together. Every due row is read to order them, and only those
-- taken are locked: read again by their id, in case another take had them. The
-- status is compared as text there so that no index of the pending rows fits:
-- the statistics know nothing of a send just queued, and with them the planner
-- would go through all its rows again for each one. The process asks for no more rows than the
-- send budget leaves room for (SendWindowCounts), under LockSendBudget. A
-- paused send's pending rows are parked (ParkPendingRows) and never due; a
-- row of a paused or cancelled send taken all the same is handed to
-- GetHeldTasks (mailer, bulk_guard.go). A claim starts with no send start
-- (send_started_at): one an earlier claim or an image left behind never makes
-- this claim's row uncertain before its own send begins.
-- name: ProcessBulkQueueItems :many
WITH next AS (SELECT due.id,
                     due.send_created_at,
                     row_number() OVER (ORDER BY due.turn, due.send_created_at >= sqlc.arg(after)::timestamptz,
                         due.send_created_at DESC) AS place
              FROM (SELECT d.id,
                           mt.created_at AS send_created_at,
                           row_number() OVER (PARTITION BY mt.created_at
                               ORDER BY d.next_attempt_at, d.created_at, d.id) AS turn
                    FROM mail_queue d
                             JOIN mail_tasks mt ON mt.id = d.task_id
                    WHERE d.status = 'pending'
                      AND d.priority <= 0
                      AND d.next_attempt_at <= NOW()) due),
     taken AS MATERIALIZED (SELECT q.id, next.send_created_at, next.place
                            FROM next
                                     JOIN mail_queue q ON q.id = next.id
                            WHERE q.status::text = 'pending'
                              AND q.next_attempt_at <= NOW()
                            ORDER BY next.place
                            LIMIT sqlc.arg(max_rows)::int FOR UPDATE OF q SKIP LOCKED)
UPDATE mail_queue
SET status          = 'processing',
    claimed_at      = NOW(),
    claimed_by      = sqlc.arg(claimed_by)::text,
    send_started_at = NULL
FROM taken
WHERE mail_queue.id = taken.id
RETURNING sqlc.embed(mail_queue), taken.send_created_at, taken.place;

-- The instant until which the bulk lane takes nothing: a throttling reply of
-- the relay held it (HoldBulkLane). No row: never held.
-- name: BulkLaneHeldUntil :one
SELECT held_until, reason
FROM mail_bulk_holds
WHERE id;

-- Holds the bulk lane until held_until, or keeps the later hold already
-- written: every process's bulk lane reads it.
-- name: HoldBulkLane :one
INSERT INTO mail_bulk_holds (id, held_until, reason, held_at)
VALUES (TRUE, sqlc.arg(held_until)::timestamptz, sqlc.arg(reason)::text, now())
ON CONFLICT (id) DO UPDATE
    SET held_until = GREATEST(mail_bulk_holds.held_until, EXCLUDED.held_until),
        reason     = CASE
                         WHEN EXCLUDED.held_until >= mail_bulk_holds.held_until THEN EXCLUDED.reason
                         ELSE mail_bulk_holds.reason END,
        held_at    = now()
RETURNING held_until;

-- Puts a row the relay throttled back to pending, delay_seconds from now,
-- with its reply as the error and no attempt counted: the reply is about the
-- account's pace, not the recipient. throttles counts
-- such replies: past maxRowThrottles the row's attempts count (bulk_guard.go).
-- The relay refused the mail, so its send did not begin: send_started_at goes.
-- name: DeferThrottledMailQueueItem :execrows
UPDATE mail_queue
SET status          = 'pending',
    throttles       = throttles + 1,
    error           = sqlc.narg(error)::text,
    next_attempt_at = NOW() + (sqlc.arg(delay_seconds)::int * INTERVAL '1 second'),
    claimed_at      = NULL,
    claimed_by      = NULL,
    send_started_at = NULL
WHERE id = sqlc.arg(id)
  AND status = 'processing'
  AND claimed_by = sqlc.arg(claimed_by)::text
  AND claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- Counts one recipient of a send that failed for good at the relay, and
-- pauses the send ('failure_rate') once at least min_failures of its
-- recipients failed so since it was queued or last resumed, and they are at
-- least min_percent of those the relay answered for good: those failures
-- plus every recipient sent since it was queued (a resume clears the
-- failures, not the sent). min_failures 0 counts without ever pausing. A
-- cancelled or already paused send is counted and left as it is.
-- name: CountTaskSendFailure :one
UPDATE mail_tasks mt
SET send_failures = mt.send_failures + 1,
    paused_at     = CASE WHEN pause.now THEN now() ELSE mt.paused_at END,
    paused_reason = CASE WHEN pause.now THEN 'failure_rate' ELSE mt.paused_reason END,
    paused_by     = CASE WHEN pause.now THEN NULL ELSE mt.paused_by END
FROM (SELECT t.id,
             (t.paused_at IS NULL
                 AND t.cancelled_at IS NULL
                 AND sqlc.arg(min_failures)::int > 0
                 AND t.send_failures + 1 >= sqlc.arg(min_failures)::int
                 AND (t.send_failures + 1) * 100 >= sqlc.arg(min_percent)::int * (t.send_failures + 1 +
                                                                                 (SELECT count(*)
                                                                                  FROM mail_queue q
                                                                                  WHERE q.task_id = t.id
                                                                                    AND q.status = 'sent')))::boolean AS now
      FROM mail_tasks t
      WHERE t.id = sqlc.arg(task_id)) pause
WHERE mt.id = pause.id
RETURNING mt.send_failures, pause.now AS paused;

-- What the task controls (pause, resume, cancel) need to know about a send:
-- whether it is one (bulk: its rows are in the bulk lane), who sent it, and
-- whether any of its rows are still to be sent.
-- name: GetMailTaskControl :one
SELECT mt.id,
       mt.sent_by,
       mt.paused_at,
       mt.cancelled_at,
       mt.schedule_state,
       (EXISTS (SELECT 1 FROM mail_queue q WHERE q.task_id = mt.id AND q.priority <= 0)
           OR 'inbox' = ANY (mt.channels))::boolean AS bulk,
       EXISTS (SELECT 1
               FROM mail_queue q
               WHERE q.task_id = mt.id
                 AND q.status IN ('pending', 'processing'))::boolean AS unfinished
FROM mail_tasks mt
WHERE mt.id = sqlc.arg(id)
    FOR UPDATE OF mt;

-- Pauses a send by an operator; a paused send stays paused, as it was. Its
-- pending rows are parked: never due until it is resumed.
-- name: PauseMailTask :execrows
WITH parked AS (
    UPDATE mail_queue
        SET next_attempt_at = TIMESTAMPTZ '2999-01-01 00:00:00+00'
        WHERE task_id = sqlc.arg(id)
            AND status = 'pending'
            AND EXISTS (SELECT 1
                        FROM mail_tasks pt
                        WHERE pt.id = sqlc.arg(id)
                          AND pt.paused_at IS NULL
                          AND pt.cancelled_at IS NULL))
UPDATE mail_tasks mt
SET paused_at     = now(),
    paused_reason = 'operator',
    paused_by     = sqlc.arg(paused_by)::text
WHERE mt.id = sqlc.arg(id)
  AND mt.paused_at IS NULL
  AND mt.cancelled_at IS NULL;

-- Resumes a paused send: its parked rows are due now, its failures so far
-- are accepted, the failure rate counts afresh.
-- name: ResumeMailTask :execrows
WITH unparked AS (
    UPDATE mail_queue
        SET next_attempt_at = NOW()
        WHERE task_id = sqlc.arg(id)
            AND status = 'pending'
            AND next_attempt_at >= TIMESTAMPTZ '2999-01-01 00:00:00+00'
            AND EXISTS (SELECT 1
                        FROM mail_tasks rt
                        WHERE rt.id = sqlc.arg(id)
                          AND rt.paused_at IS NOT NULL
                          AND rt.cancelled_at IS NULL))
UPDATE mail_tasks mt
SET paused_at     = NULL,
    paused_reason = NULL,
    paused_by     = NULL,
    send_failures = 0
WHERE mt.id = sqlc.arg(id)
  AND mt.paused_at IS NOT NULL
  AND mt.cancelled_at IS NULL;

-- Cancels a send: no more of its rows are taken, and its pending rows are
-- written failed with 'cancelled' (CancelPendingRows). Rows being sent finish.
-- name: CancelMailTask :execrows
UPDATE mail_tasks
SET cancelled_at  = now(),
    cancelled_by  = sqlc.arg(cancelled_by)::text,
    paused_at     = NULL,
    paused_reason = NULL,
    paused_by     = NULL
WHERE id = sqlc.arg(id)
  AND cancelled_at IS NULL;

-- Writes one of a send's own events (mail_task_events): a schedule set,
-- changed or given up (scheduled, rescheduled, schedule_failed), a pause, a
-- resume, a cancel or a retry of its failures (retry_requested), with who did
-- it (null for SkyNotify: a send its failure rate paused, a schedule given
-- up). count is a cancel's skipped recipients, a retry's rows put back;
-- scheduled_at the time a schedule was set to.
-- name: RecordMailTaskEvent :exec
INSERT INTO mail_task_events (task_id, kind, reason, actor_sub, actor_name, count, scheduled_at)
VALUES (sqlc.arg(task_id), sqlc.arg(kind)::text, sqlc.narg(reason)::text, sqlc.narg(actor_sub)::text,
        sqlc.narg(actor_name)::text, sqlc.narg(count)::int, sqlc.narg(scheduled_at)::timestamptz);

-- A send's own events, oldest first (GET /mail_tasks/{id}/events).
-- name: ListMailTaskEvents :many
SELECT id, kind, reason, actor_sub, actor_name, count, created_at, last_at, scheduled_at
FROM mail_task_events
WHERE task_id = sqlc.arg(task_id)
ORDER BY created_at, id;

-- What GET /mail_tasks/{id}/events reads from the send's own rows: who
-- queued it and when, its recipients by outcome, when the last of them was
-- answered, the definite failures reported after sending (a report that the
-- delivery failed, naming the row's own address; a delay is not one). With no
-- row, the times are the send's.
-- skipped is what mail_task_status() does not count as a failure (a reserved
-- domain, a suppressed address, core's no), cancelled apart; failed is the
-- rest of the failed rows. retried counts the recipients tried more than
-- once. last_outcome_at is the latest of a row's sending, claim (a failed
-- row keeps the claim that failed it) and queueing: once no row is pending
-- or processing, about when the send finished.
-- name: GetMailTaskEventFacts :one
SELECT mt.id,
       mt.sent_by,
       mt.sent_by_service,
       -- core made it itself: one a person scheduled and core approved a newer
       -- version of is the person's.
       EXISTS (SELECT 1 FROM news_send_approvals a WHERE a.task_id = mt.id AND a.sent_by = mt.sent_by)::boolean AS approved_in_core,
       mt.created_at,
       mt.erase_after_send,
       mt.paused_at,
       mt.paused_reason,
       mt.paused_by,
       mt.cancelled_at,
       mt.cancelled_by,
       mt.schedule_state,
       mt.fired_at,
       rc.recipients,
       rc.first_queued_at,
       rc.unfinished,
       rc.sent,
       rc.failed,
       rc.skipped,
       rc.cancelled,
       rc.retried,
       rc.last_outcome_at,
       returned.bounced,
       returned.last_bounced_at
FROM mail_tasks mt
         CROSS JOIN LATERAL (SELECT count(*)                                                       AS recipients,
                                    COALESCE(min(q.created_at), mt.created_at)::timestamptz        AS first_queued_at,
                                    count(*) FILTER (WHERE q.status IN ('pending', 'processing'))  AS unfinished,
                                    count(*) FILTER (WHERE q.status = 'sent')                      AS sent,
                                    count(*) FILTER (WHERE q.status = 'failed' AND NOT (
                                        COALESCE(q.error, '') LIKE 'reserved\_domain:%'
                                            OR COALESCE(q.error, '') LIKE 'suppressed:%'
                                            OR COALESCE(q.error, '') IN ('preference: opted_out', 'preference: inactive',
                                                                         'preference: ambiguous', 'cancelled'))) AS failed,
                                    count(*) FILTER (WHERE q.status = 'failed' AND (
                                        COALESCE(q.error, '') LIKE 'reserved\_domain:%'
                                            OR COALESCE(q.error, '') LIKE 'suppressed:%'
                                            OR COALESCE(q.error, '') IN ('preference: opted_out', 'preference: inactive',
                                                                         'preference: ambiguous')))  AS skipped,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'cancelled') AS cancelled,
                                    count(*) FILTER (WHERE q.attempts > 1
                                        OR (q.attempts = 1 AND q.status <> 'failed'))               AS retried,
                                    COALESCE(max(GREATEST(q.sent_at, q.claimed_at, q.created_at)),
                                             mt.created_at)::timestamptz                           AS last_outcome_at
                             FROM mail_queue q
                             WHERE q.task_id = mt.id) rc
         CROSS JOIN LATERAL (SELECT count(DISTINCT b.queue_id)   AS bounced,
                                    COALESCE(max(b.received_at), mt.created_at)::timestamptz AS last_bounced_at
                             FROM mail_queue q
                                      JOIN mail_bounces b ON b.queue_id = q.id
                             WHERE q.task_id = mt.id
                               AND b.action = 'failed'
                               AND b.recipient_matched) returned
WHERE mt.id = sqlc.arg(id);

-- The Mail onayı request a send was queued from, and its submitter as the
-- request names them (Silinmiş kullanıcı once erased). No row: a direct send.
-- name: GetMailTaskApprovalSource :one
SELECT a.id, a.submitter_sub, a.submitter_name
FROM mail_approval_tasks mat
         JOIN mail_approvals a ON a.id = mat.approval_id
WHERE mat.task_id = sqlc.arg(task_id);

-- Puts off the rows of a bulk take that panicked and was rolled back, ids[i] by
-- delay_seconds[i] (internal/mailer/panics.go): one of them is at fault. Only
-- the rows still due: a paused send's parked ones stay parked.
-- name: PostponePendingRows :execrows
UPDATE mail_queue q
SET next_attempt_at = NOW() + p.delay * INTERVAL '1 second'
FROM (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(delay_seconds)::int[]) AS delay) p
WHERE q.id = p.id
  AND q.status = 'pending'
  AND q.next_attempt_at <= NOW();

-- Parks a paused send's pending rows: never due until it is resumed
-- (ResumeMailTask). For a send its failure rate paused. Runs after the pause
-- is committed: a send an operator resumed since is left as it is.
-- name: ParkPendingRows :execrows
UPDATE mail_queue
SET next_attempt_at = TIMESTAMPTZ '2999-01-01 00:00:00+00'
WHERE task_id = sqlc.arg(task_id)
  AND status = 'pending'
  AND EXISTS (SELECT 1
              FROM mail_tasks mt
              WHERE mt.id = sqlc.arg(task_id)
                AND mt.paused_at IS NOT NULL
                AND mt.cancelled_at IS NULL);

-- Which of the sends of rows just taken are paused or cancelled: their rows
-- go back parked, or are written cancelled, instead of being sent (a retry
-- or an expired lease put one back after the pause or the cancel).
-- name: GetHeldTasks :many
SELECT id, (cancelled_at IS NOT NULL)::boolean AS cancelled
FROM mail_tasks
WHERE id = ANY (sqlc.arg(ids)::uuid[])
  AND (paused_at IS NOT NULL OR cancelled_at IS NOT NULL);

-- Puts rows this process took back, parked (their send is paused), nothing
-- tried and nothing counted. A row whose send was resumed since GetHeldTasks
-- read it goes back due at once instead. A resume committed while the take
-- is still open never sees these rows (they are 'processing' to it);
-- UnparkResumedRows finds them on the reaper's turn.
-- name: ParkClaimedRows :execrows
UPDATE mail_queue q
SET status          = 'pending',
    claimed_at      = NULL,
    claimed_by      = NULL,
    next_attempt_at = CASE
                          WHEN EXISTS (SELECT 1
                                       FROM mail_tasks mt
                                       WHERE mt.id = q.task_id
                                         AND mt.paused_at IS NOT NULL
                                         AND mt.cancelled_at IS NULL)
                              THEN TIMESTAMPTZ '2999-01-01 00:00:00+00'
                          ELSE NOW() END
WHERE q.id = ANY (sqlc.arg(ids)::uuid[])
  AND q.status = 'processing'
  AND q.claimed_by = sqlc.arg(claimed_by)::text;

-- Puts back due the parked rows of sends that are neither paused nor
-- cancelled: rows a take parked while an operator resumed the send
-- (ParkClaimedRows), or a failure rate pause parked after the resume. The
-- reaper runs it each turn.
-- name: UnparkResumedRows :execrows
UPDATE mail_queue q
SET next_attempt_at = NOW()
FROM mail_tasks mt
WHERE mt.id = q.task_id
  AND mt.paused_at IS NULL
  AND mt.cancelled_at IS NULL
  AND q.status = 'pending'
  AND q.next_attempt_at >= TIMESTAMPTZ '2999-01-01 00:00:00+00';

-- Writes rows this process took failed with 'cancelled' (their send was
-- cancelled), nothing tried. A cancelled row of a News send gives up its
-- source_ref: its recipient never got the record's mail, so a later send of
-- the record goes to them (ListNewsSourceAddresses, idx_mail_queue_news_once).
-- Not a row whose last attempt, or the one it was put back by hand after, was
-- uncertain or got no answer ('send failed:', mailer.SendFailedPrefix), nor one
-- put back more than once (only its last failure is known): a mail of it may
-- have gone out, so it keeps its source_ref and nobody gets the record twice.
-- name: CancelClaimedRows :execrows
UPDATE mail_queue
SET status        = 'failed',
    error         = 'cancelled',
    failure_class = 'cancelled',
    claimed_at = NULL,
    claimed_by = NULL,
    source_ref = CASE
                     WHEN starts_with(COALESCE(error, ''), 'send failed:') THEN source_ref
                     WHEN manual_retries = 0 OR (manual_retries = 1 AND last_failure NOT LIKE 'uncertain:%'
                         AND NOT starts_with(last_failure, 'send failed:')) THEN NULL
                     ELSE source_ref END
WHERE id = ANY (sqlc.arg(ids)::uuid[])
  AND status = 'processing'
  AND claimed_by = sqlc.arg(claimed_by)::text;

-- Writes the pending rows of cancelled sends failed with 'cancelled', nothing
-- tried: at the cancel, and on the reaper's turn for a row a retry or an
-- expired lease put back to pending since. task_id NULL sweeps every
-- cancelled send. As CancelClaimedRows, a cancelled row gives up its
-- source_ref unless a mail of it may have gone out.
-- name: CancelPendingRows :execrows
UPDATE mail_queue q
SET status        = 'failed',
    error         = 'cancelled',
    failure_class = 'cancelled',
    claimed_at = NULL,
    claimed_by = NULL,
    source_ref = CASE
                     WHEN starts_with(COALESCE(q.error, ''), 'send failed:') THEN q.source_ref
                     WHEN q.manual_retries = 0 OR (q.manual_retries = 1 AND q.last_failure NOT LIKE 'uncertain:%'
                         AND NOT starts_with(q.last_failure, 'send failed:')) THEN NULL
                     ELSE q.source_ref END
FROM mail_tasks mt
WHERE mt.id = q.task_id
  AND mt.cancelled_at IS NOT NULL
  AND (sqlc.narg(task_id)::uuid IS NULL OR mt.id = sqlc.narg(task_id)::uuid)
  AND q.status = 'pending';

-- What a retry of a send's failures (POST /mail_tasks/{id}/retry-failed)
-- needs to know about the send, its row locked: two retries of one
-- send run one after the other, and the second finds the rows the first put
-- back pending. A cancel or the content sweep waits for it, or it for them.
-- window_passed: queued more than window_days ago (a scheduled send, when it
-- fired).
-- name: GetMailTaskRetryControl :one
SELECT mt.id,
       mt.sent_by,
       mt.paused_at,
       mt.cancelled_at,
       (mt.content_cleared_at IS NOT NULL OR mt.content_masked_at IS NOT NULL)::boolean    AS content_gone,
       (COALESCE(mt.fired_at, mt.created_at) < now() - make_interval(days => sqlc.arg(window_days)::int))::boolean AS window_passed,
       EXISTS (SELECT 1 FROM mail_queue q WHERE q.task_id = mt.id AND q.priority <= 0)::boolean AS bulk
FROM mail_tasks mt
WHERE mt.id = sqlc.arg(id)
    FOR UPDATE OF mt;

-- Puts a send's failed bulk rows worth another try back to pending: the
-- transient ones, and the uncertain ones when asked (the mail may have gone
-- out). Never a row refused for good, suppressed, said no to,
-- reserved, unrendered or cancelled. Not a row put back max_manual_retries
-- times already, nor one whose mail is gone (Account erasure emptied its
-- address or its body) or whose Mail attachment is (its file is emptied when
-- it fails: it would go without it), nor one to an address suppressed since
-- it failed (SuppressRetryRows writes it so, once a retry put something
-- back). Nor a News send's row that gave up its source_ref
-- (ReleaseNewsFailedRows): its recipient gets the record from another send.
-- Each starts its automatic attempts afresh, due now or, its send
-- paused, parked until it is resumed; the claim and the send start of the
-- attempt that failed it go, its error is kept in last_failure.
-- name: RequeueFailedRows :execrows
UPDATE mail_queue q
SET status          = 'pending',
    attempts        = 0,
    throttles       = 0,
    next_attempt_at = CASE
                          WHEN sqlc.arg(paused)::boolean THEN TIMESTAMPTZ '2999-01-01 00:00:00+00'
                          ELSE NOW() END,
    last_failure    = q.error,
    error           = NULL,
    failure_class   = NULL,
    manual_retries  = q.manual_retries + 1,
    claimed_at      = NULL,
    claimed_by      = NULL,
    send_started_at = NULL
WHERE q.task_id = sqlc.arg(task_id)
  AND q.status = 'failed'
  AND q.priority <= 0
  AND (COALESCE(q.failure_class, mail_failure_class(q.error)) = 'transient'
    OR (sqlc.arg(include_uncertain)::boolean AND COALESCE(q.failure_class, mail_failure_class(q.error)) = 'uncertain'))
  AND q.manual_retries < sqlc.arg(max_manual_retries)::int
  AND q.recipient_email <> ''
  AND q.subject <> ''
  AND NOT EXISTS (SELECT 1 FROM mail_attachments a WHERE a.queue_id = q.id)
  AND NOT EXISTS (SELECT 1 FROM mail_suppressions s WHERE s.address = lower(btrim(q.recipient_email)))
  AND (q.source_ref IS NOT NULL
    OR NOT EXISTS (SELECT 1 FROM mail_tasks mt WHERE mt.id = q.task_id AND mt.source_ref IS NOT NULL));

-- Writes suppressed the transient rows a retry left only because their
-- address was suppressed since they failed (a hard bounce, a refusal for
-- good): rows RequeueFailedRows would otherwise have put back. Run only after
-- a retry put something back. Never an uncertain row: its first send may
-- still answer (a late sent or refusal lands on its claim), and it would read
-- suppressed for a mail that may have gone. The error becomes the
-- suppression's, as queueing writes it; last_failure keeps the one before.
-- name: SuppressRetryRows :execrows
UPDATE mail_queue q
SET error         = 'suppressed: ' || s.source || ' ' || s.reason_code,
    failure_class = 'suppressed',
    last_failure  = q.error
FROM mail_suppressions s
WHERE q.task_id = sqlc.arg(task_id)
  AND q.status = 'failed'
  AND q.priority <= 0
  AND COALESCE(q.failure_class, mail_failure_class(q.error)) = 'transient'
  AND q.manual_retries < sqlc.arg(max_manual_retries)::int
  AND q.recipient_email <> ''
  AND q.subject <> ''
  AND NOT EXISTS (SELECT 1 FROM mail_attachments a WHERE a.queue_id = q.id)
  AND s.address = lower(btrim(q.recipient_email));

-- The failed rows a retry left, each counted once: by class, except the rows
-- of a retried class (transient, and uncertain when asked) that it could not
-- put back, counted by why (content_gone, attachment_gone, exhausted, in that
-- order; then an address suppressed since: suppressed for a transient row,
-- written so only when the retry put something back; uncertain for an
-- uncertain one, never rewritten). uncertain counts the uncertain rows not
-- asked for too.
-- name: CountRetryLeft :one
WITH f AS (SELECT COALESCE(q.failure_class, mail_failure_class(q.error))                       AS class,
                  (q.recipient_email = '' OR q.subject = '')                                    AS content_gone,
                  EXISTS (SELECT 1 FROM mail_attachments a WHERE a.queue_id = q.id)             AS attached,
                  q.manual_retries >= sqlc.arg(max_manual_retries)::int                         AS exhausted,
                  EXISTS (SELECT 1
                          FROM mail_suppressions s
                          WHERE s.address = lower(btrim(q.recipient_email)))                    AS address_suppressed
           FROM mail_queue q
           WHERE q.task_id = sqlc.arg(task_id)
             AND q.status = 'failed'),
     r AS (SELECT f.*,
                  (f.class = 'transient' OR (sqlc.arg(include_uncertain)::boolean AND f.class = 'uncertain')) AS retried
           FROM f),
     w AS (SELECT r.*, (retried AND NOT content_gone AND NOT attached AND NOT exhausted) AS eligible
           FROM r)
SELECT count(*) FILTER (WHERE class = 'permanent')                                        AS permanent,
       count(*) FILTER (WHERE class = 'suppressed'
           OR (class = 'transient' AND eligible AND address_suppressed))                  AS suppressed,
       count(*) FILTER (WHERE class = 'preference')                                       AS preference,
       count(*) FILTER (WHERE class = 'same_person')                                      AS same_person,
       count(*) FILTER (WHERE class = 'reserved')                                         AS reserved,
       count(*) FILTER (WHERE class = 'render')                                           AS render,
       count(*) FILTER (WHERE class = 'cancelled')                                        AS cancelled,
       count(*) FILTER (WHERE class = 'uncertain'
           AND (NOT retried OR (eligible AND address_suppressed)))                        AS uncertain,
       count(*) FILTER (WHERE retried AND content_gone)                                   AS content_gone,
       count(*) FILTER (WHERE retried AND NOT content_gone AND attached)                  AS attachment_gone,
       count(*) FILTER (WHERE retried AND NOT content_gone AND NOT attached AND exhausted) AS exhausted
FROM w;

-- Counts a retry of a send's failures: one round more, and its failure rate
-- counts afresh (as a resume): the failures it put back would otherwise pause
-- the send again at once.
-- name: StartMailTaskRetryRound :one
UPDATE mail_tasks
SET retry_rounds  = retry_rounds + 1,
    send_failures = 0
WHERE id = sqlc.arg(id)
RETURNING retry_rounds;

-- What GET /mail_tasks/{id} tells of a retry: the rounds so far, and the
-- recipients a retry would put back now: retryable without the uncertain
-- ones, retryable_uncertain the uncertain ones include_uncertain would add.
-- Both 0 when the send refuses a retry (cancelled, its content gone, queued
-- more than window_days ago; a single mail has no bulk row). The rows are
-- those RequeueFailedRows takes.
-- name: GetMailTaskRetryState :one
SELECT mt.retry_rounds,
       (CASE WHEN refused.now THEN 0 ELSE eligible.transient END)::bigint AS retryable,
       (CASE WHEN refused.now THEN 0 ELSE eligible.uncertain END)::bigint AS retryable_uncertain
FROM mail_tasks mt
         CROSS JOIN LATERAL (SELECT (mt.cancelled_at IS NOT NULL
             OR mt.content_cleared_at IS NOT NULL
             OR mt.content_masked_at IS NOT NULL
             OR COALESCE(mt.fired_at, mt.created_at) < now() - make_interval(days => sqlc.arg(window_days)::int)) AS now) refused
         CROSS JOIN LATERAL (SELECT count(*) FILTER (WHERE COALESCE(q.failure_class, mail_failure_class(q.error)) = 'transient') AS transient,
                                    count(*) FILTER (WHERE COALESCE(q.failure_class, mail_failure_class(q.error)) = 'uncertain') AS uncertain
                             FROM mail_queue q
                             WHERE q.task_id = mt.id
                               AND q.status = 'failed'
                               AND q.priority <= 0
                               AND q.manual_retries < sqlc.arg(max_manual_retries)::int
                               AND q.recipient_email <> ''
                               AND q.subject <> ''
                               AND NOT EXISTS (SELECT 1 FROM mail_attachments a WHERE a.queue_id = q.id)
                               AND NOT EXISTS (SELECT 1
                                               FROM mail_suppressions s
                                               WHERE s.address = lower(btrim(q.recipient_email)))) eligible
WHERE mt.id = sqlc.arg(id);

-- The database's clock: the one clock every process's send budget reads, so
-- replicas whose clocks differ still count in the same windows. The
-- statement's time, not the transaction's (NOW()), so a budget read later in
-- a transaction reads the instant it counts at.
-- name: DatabaseNow :one
SELECT statement_timestamp()::timestamptz AS now;

-- Serialises the bulk lane's take across processes: under it a process reads
-- the send windows, takes as many bulk rows as they leave room for and counts
-- them, and the next process reads its count. Held to the end of the
-- transaction. Never waited for: false when another process holds it, and
-- the bulk lane skips that turn, so a process stuck holding it never holds up
-- another's dispatcher (nor its single mail). The system lane never takes it.
-- name: LockSendBudget :one
SELECT pg_try_advisory_xact_lock(hashtextextended('skynotify-backend send budget', 0)) AS locked;

-- The send windows a budget reads at one instant: the minutes starting at or
-- after minute_since (the current minute and the one before it) and the
-- hours starting at or after hour_since (every hour of the last 24).
-- name: SendWindowCounts :many
SELECT span_seconds, starts_at, lane, taken
FROM mail_send_windows
WHERE (span_seconds = 60 AND starts_at >= sqlc.arg(minute_since)::timestamptz)
   OR (span_seconds = 3600 AND starts_at >= sqlc.arg(hour_since)::timestamptz);

-- Counts taken rows of one lane in the minute starting at minute_start and
-- the hour starting at hour_start.
-- name: CountSends :exec
INSERT INTO mail_send_windows (span_seconds, starts_at, lane, taken)
VALUES (60, sqlc.arg(minute_start)::timestamptz, sqlc.arg(lane)::smallint, sqlc.arg(taken)::int),
       (3600, sqlc.arg(hour_start)::timestamptz, sqlc.arg(lane)::smallint, sqlc.arg(taken)::int)
ON CONFLICT (span_seconds, starts_at, lane) DO UPDATE
    SET taken = mail_send_windows.taken + EXCLUDED.taken;

-- Drops send windows no budget reads any more: those that started before
-- before (two days back, well past the last 24 hours).
-- name: PruneSendWindows :execrows
DELETE
FROM mail_send_windows
WHERE starts_at < sqlc.arg(before)::timestamptz;

-- A processing row without claimed_at was taken by an image from before the
-- lease, or comes from a dump made before it. Its lease starts now, the first
-- time a process sees it: the image that took it may be sending it still.
-- name: StartLeaseOnUnclaimedJobs :execrows
UPDATE mail_queue
SET claimed_at = NOW()
WHERE status = 'processing'
  AND claimed_at IS NULL;

-- Writes one of the engine's events: throttle, failure_pause,
-- retry_requested, uncertain, schedule_fired or schedule_fire_failed
-- (ResetDeadJobs writes uncertain itself too).
-- name: RecordMailEngineEvent :exec
INSERT INTO mail_engine_events (kind)
VALUES (sqlc.arg(kind)::text);

-- Deletes up to batch_size of the engine's events older than retention_days.
-- name: DeleteOldMailEngineEvents :execrows
DELETE
FROM mail_engine_events
WHERE id IN (SELECT e.id
             FROM mail_engine_events e
             WHERE e.created_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
             ORDER BY e.created_at
             LIMIT sqlc.arg(batch_size)::int);

-- The engine as it stands (GET /mail_tasks/summary, /v1/metrics): each lane's
-- rows still to go out, for how long its longest waiting row has been due (-1
-- when none is; a paused send's rows are parked, never due), the sends paused by reason,
-- the bulk rows of the last window_days made uncertain, those a retry of
-- their send's failures would put back now (GetMailTaskRetryState's rule, the
-- uncertain ones apart), the scheduled sends still to go out and when the first
-- of them is due (a failed attempt's retry included), and the engine's events
-- of the last 24 hours. Counts and times only. Each part reads an index of its
-- own rows.
-- name: GetMailEngineState :one
WITH failed AS (SELECT q.id,
                       q.task_id,
                       COALESCE(q.failure_class, mail_failure_class(q.error)) AS class,
                       q.recipient_email,
                       (q.manual_retries < sqlc.arg(max_manual_retries)::int
                           AND q.recipient_email <> ''
                           AND q.subject <> '')                               AS kept
                FROM mail_queue q
                WHERE q.status = 'failed'
                  AND q.priority <= 0
                  AND q.created_at >= now() - make_interval(days => sqlc.arg(window_days)::int)
                  AND NOT EXISTS (SELECT 1 FROM mail_tasks t WHERE t.id = q.task_id AND t.test_send)),
     events AS (SELECT kind
                FROM mail_engine_events
                WHERE created_at >= now() - interval '24 hours')
SELECT (SELECT count(*) FROM mail_queue WHERE status = 'pending' AND priority <= 0)    AS bulk_pending,
       (SELECT count(*) FROM mail_queue WHERE status = 'pending' AND priority > 0)     AS system_pending,
       (SELECT count(*) FROM mail_queue WHERE status = 'processing' AND priority <= 0) AS bulk_processing,
       (SELECT count(*) FROM mail_queue WHERE status = 'processing' AND priority > 0)  AS system_processing,
       COALESCE((SELECT EXTRACT(EPOCH FROM clock_timestamp() - min(next_attempt_at))
                 FROM mail_queue
                 WHERE status = 'pending' AND priority <= 0 AND next_attempt_at <= now()), -1)::float8 AS bulk_oldest_seconds,
       COALESCE((SELECT EXTRACT(EPOCH FROM clock_timestamp() - min(next_attempt_at))
                 FROM mail_queue
                 WHERE status = 'pending' AND priority > 0 AND next_attempt_at <= now()), -1)::float8  AS system_oldest_seconds,
       (SELECT count(*) FROM mail_tasks WHERE paused_at IS NOT NULL AND paused_reason = 'operator')     AS paused_operator,
       (SELECT count(*) FROM mail_tasks WHERE paused_at IS NOT NULL AND paused_reason = 'failure_rate') AS paused_failure_rate,
       (SELECT count(*) FROM failed WHERE class = 'uncertain')                         AS uncertain,
       (SELECT count(*)
        FROM failed f
                 JOIN mail_tasks mt ON mt.id = f.task_id
        WHERE f.class = 'transient'
          AND f.kept
          AND mt.cancelled_at IS NULL
          AND mt.content_cleared_at IS NULL
          AND mt.content_masked_at IS NULL
          AND COALESCE(mt.fired_at, mt.created_at) >= now() - make_interval(days => sqlc.arg(window_days)::int)
          AND NOT EXISTS (SELECT 1 FROM mail_attachments a WHERE a.queue_id = f.id)
          AND NOT EXISTS (SELECT 1 FROM mail_suppressions s WHERE s.address = lower(btrim(f.recipient_email)))) AS retryable,
       (SELECT count(*) FROM events WHERE kind = 'throttle')                           AS throttles,
       (SELECT count(*) FROM events WHERE kind = 'failure_pause')                      AS failure_pauses,
       (SELECT count(*) FROM events WHERE kind = 'retry_requested')                    AS retry_requests,
       (SELECT count(*) FROM events WHERE kind = 'uncertain')                          AS uncertain_events,
       -- An approved Mail onayı request waits on the request, with no send yet.
       ((SELECT count(*) FROM mail_tasks WHERE schedule_state = 'scheduled')
           + (SELECT count(*) FROM mail_approvals WHERE schedule_state = 'scheduled'))::bigint AS schedules_waiting,
       (SELECT count(*) FROM mail_tasks WHERE schedule_state = 'firing')               AS schedules_firing,
       -- By its time, not schedule_due_at: that moves on with every attempt and
       -- every process that takes it, and a send Keycloak or core keeps waiting
       -- would never count.
       ((SELECT count(*)
         FROM mail_tasks
         WHERE schedule_state IN ('scheduled', 'firing')
           AND scheduled_at <= now())
           + (SELECT count(*)
              FROM mail_approvals
              WHERE schedule_state = 'scheduled'
                AND scheduled_at <= now()))::bigint                                    AS schedules_due,
       ((SELECT count(*)
         FROM mail_tasks
         WHERE schedule_state IN ('scheduled', 'firing')
           AND schedule_due_at < now() + interval '7 days')
           + (SELECT count(*)
              FROM mail_approvals
              WHERE schedule_state = 'scheduled'
                AND schedule_due_at < now() + interval '7 days'))::bigint              AS schedules_next_week,
       (SELECT due.schedule_due_at
        FROM (SELECT mt.schedule_due_at
              FROM mail_tasks mt
              WHERE mt.schedule_state IN ('scheduled', 'firing')
              UNION ALL
              SELECT a.schedule_due_at
              FROM mail_approvals a
              WHERE a.schedule_state = 'scheduled') due
        ORDER BY due.schedule_due_at
        LIMIT 1)                                                                       AS next_schedule_at,
       (SELECT count(*) FROM events WHERE kind = 'schedule_fired')                     AS schedules_fired,
       (SELECT count(*) FROM events WHERE kind = 'schedule_fire_failed')               AS schedule_failures;

-- Puts back to pending the processing rows whose lease has run out: the
-- process that took them is gone, or a restored dump holds them so. A row
-- another process took within the lease is left to it. A bulk row whose send
-- began (send_started_at) is not put back: the mail may have gone out, so it
-- is written failed, uncertain, and keeps its claim, so that the claim's own
-- late outcome of sent still lands (SetMailQueueItemSent). The system lane is
-- put back as ever: a login code is worth a second mail. Each row made
-- uncertain is one of the engine's events (mail_engine_events).
-- name: ResetDeadJobs :one
WITH reset AS (
    UPDATE mail_queue
        SET status        = CASE
                                WHEN priority <= 0 AND send_started_at IS NOT NULL THEN 'failed'::mail_queue_status
                                ELSE 'pending'::mail_queue_status END,
            error         = CASE
                                WHEN priority <= 0 AND send_started_at IS NOT NULL THEN 'uncertain: lease_expired'
                                ELSE error END,
            failure_class = CASE
                                WHEN priority <= 0 AND send_started_at IS NOT NULL THEN 'uncertain'
                                ELSE failure_class END,
            claimed_at    = CASE WHEN priority <= 0 AND send_started_at IS NOT NULL THEN claimed_at END,
            claimed_by    = CASE WHEN priority <= 0 AND send_started_at IS NOT NULL THEN claimed_by END
        WHERE status = 'processing'
            AND claimed_at < NOW() - (sqlc.arg(lease_seconds)::int * INTERVAL '1 second')
        RETURNING status),
     event AS (
         INSERT INTO mail_engine_events (kind)
             SELECT 'uncertain' FROM reset WHERE reset.status = 'failed')
SELECT count(*) FILTER (WHERE status = 'pending') AS pending,
       count(*) FILTER (WHERE status = 'failed')  AS uncertain
FROM reset;

-- Stamps the start of a bulk row's send, right before the relay is dialled
-- or Graph is asked: from here on a lease that runs out makes the row
-- uncertain instead of pending (ResetDeadJobs). Fenced like the outcomes;
-- zero rows: the claim is no longer this process's, and the mail is not sent.
-- name: StampMailQueueSendStarted :execrows
UPDATE mail_queue
SET send_started_at = NOW()
WHERE id = sqlc.arg(id)
  AND status = 'processing'
  AND claimed_by = sqlc.arg(claimed_by)::text
  AND claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- Gives back a row this process took and never began to send: at shutdown,
-- a row the dispatcher handed to the workers' channel that no worker took.
-- It is pending again at once, with its attempts and due time as they were,
-- so another process sends it without waiting out the lease. Fenced like the
-- outcomes: only this claim of the row. Also a row whose send was cut off at
-- shutdown before the relay took the connection (a dialError): nothing went
-- out, so its send start goes too.
-- name: ReleaseMailQueueItem :execrows
UPDATE mail_queue
SET status          = 'pending',
    claimed_at      = NULL,
    claimed_by      = NULL,
    send_started_at = NULL
WHERE id = sqlc.arg(id)
  AND status = 'processing'
  AND claimed_by = sqlc.arg(claimed_by)::text
  AND claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- After a restore from backup (docs/data-lifecycle.md, Backup and restore),
-- the queue as the dump held it: the rows still to go out, pending or
-- processing, that were queued before the restore instant. A row without
-- created_at counts as one of them: SkyNotify stamps every row it queues, so
-- only the dump can hold such a row. left_queued is the rest of the queue,
-- queued since, which is never touched. Counts and times only.
-- name: CountRestoredQueueItems :one
WITH queued AS (SELECT task_id,
                       status,
                       created_at,
                       (created_at IS NULL OR created_at < sqlc.arg(before)::timestamptz) AS restored
                FROM mail_queue
                WHERE status IN ('pending', 'processing'))
SELECT count(*) FILTER (WHERE restored AND status = 'pending')    AS pending,
       count(*) FILTER (WHERE restored AND status = 'processing') AS processing,
       count(DISTINCT task_id) FILTER (WHERE restored)            AS tasks,
       (SELECT created_at FROM queued WHERE restored AND created_at IS NOT NULL
        ORDER BY created_at LIMIT 1)                              AS oldest,
       (SELECT created_at FROM queued WHERE restored AND created_at IS NOT NULL
        ORDER BY created_at DESC LIMIT 1)                         AS newest,
       count(*) FILTER (WHERE restored AND created_at IS NULL)    AS undated,
       count(*) FILTER (WHERE NOT restored)                       AS left_queued
FROM queued;

-- Closes the rows CountRestoredQueueItems counts as restored without sending
-- them: failed, with the error the send's page shows. mail_task_status then
-- reports their sends as failed. attempts is left as it was: nothing tried
-- them. Their class is permanent: never tried again on their own, as the
-- restore closes them so that nothing the dump held goes out. It counts what
-- it closed by the status each row had.
--
-- before is by the row's own time: a scheduled send the dump held fires after
-- the restore with rows of its own time, so its schedule is closed instead
-- (CloseRestoredSchedules).
-- name: CloseRestoredQueueItems :one
WITH closing AS (SELECT id, status AS was
                 FROM mail_queue
                 WHERE status IN ('pending', 'processing')
                   AND (created_at IS NULL OR created_at < sqlc.arg(before)::timestamptz)
                 FOR UPDATE),
     closed AS (UPDATE mail_queue q
                SET status        = 'failed',
                    error         = sqlc.arg(error)::text,
                    failure_class = 'permanent'
                FROM closing c
                WHERE q.id = c.id
                RETURNING c.was, q.task_id, q.created_at)
SELECT count(*) FILTER (WHERE was = 'pending')    AS pending,
       count(*) FILTER (WHERE was = 'processing') AS processing,
       count(DISTINCT task_id)                     AS tasks,
       (SELECT created_at FROM closed WHERE created_at IS NOT NULL
        ORDER BY created_at LIMIT 1)               AS oldest,
       (SELECT created_at FROM closed WHERE created_at IS NOT NULL
        ORDER BY created_at DESC LIMIT 1)          AS newest,
       count(*) FILTER (WHERE created_at IS NULL)  AS undated
FROM closed;

-- The scheduled sends a restored dump held, set before the restore instant.
-- waiting: those that would still fire. fired_rows and fired_sends: what a
-- process that ran since the restore already wrote for them: rows still to go
-- out, of sends that fired at or after it (the sender is paused through a
-- restore, but a paused process fires schedules).
-- name: CountRestoredSchedules :one
SELECT ((SELECT count(*)
         FROM mail_tasks mt
         WHERE mt.schedule_state IN ('scheduled', 'firing')
           AND mt.created_at < sqlc.arg(before)::timestamptz)
    + (SELECT count(*)
       FROM mail_approvals a
       WHERE a.schedule_state = 'scheduled'
         AND a.created_at < sqlc.arg(before)::timestamptz))::bigint AS waiting,
       count(q.id)                                                  AS fired_rows,
       count(DISTINCT q.task_id)                                    AS fired_sends
FROM mail_tasks mt
         JOIN mail_queue q ON q.task_id = mt.id AND q.status IN ('pending', 'processing')
WHERE (mt.schedule_state = 'fired'
    AND mt.created_at < sqlc.arg(before)::timestamptz
    AND mt.fired_at >= sqlc.arg(before)::timestamptz)
   OR EXISTS (SELECT 1
              FROM mail_approval_tasks s
                       JOIN mail_approvals a ON a.id = s.approval_id
              WHERE s.task_id = mt.id
                AND a.schedule_state = 'fired'
                AND a.created_at < sqlc.arg(before)::timestamptz
                AND a.fired_at >= sqlc.arg(before)::timestamptz);

-- Closes what CountRestoredSchedules counts: the schedules are given up with
-- error, and the rows of the fired ones written failed as
-- CloseRestoredQueueItems writes a restored row. A process firing one of them
-- right now holds its row: this waits, and then finds it fired or not.
-- name: CloseRestoredSchedules :one
WITH closed AS (UPDATE mail_tasks
    SET schedule_state = 'fire_failed',
        fire_error = 'restored',
        schedule_due_at = NULL,
        schedule_claimed_by = NULL,
        schedule_claimed_at = NULL
    WHERE schedule_state IN ('scheduled', 'firing')
        AND created_at < sqlc.arg(before)::timestamptz
    RETURNING id),
     told AS (INSERT INTO mail_task_events (task_id, kind, reason)
         SELECT id, 'schedule_failed', 'restored'
         FROM closed),
     requests AS (UPDATE mail_approvals
         SET schedule_state = 'fire_failed',
             fire_error = 'restored',
             schedule_due_at = NULL
         WHERE schedule_state = 'scheduled'
             AND created_at < sqlc.arg(before)::timestamptz
         RETURNING id),
     requests_told AS (INSERT INTO mail_approval_events (approval_id, seq, kind, note, created_at)
         SELECT r.id,
                (SELECT COALESCE(max(e.seq), 0) + 1 FROM mail_approval_events e WHERE e.approval_id = r.id),
                'schedule_failed',
                'Yedekten geri yüklendiği için gönderilmedi.',
                now()
         FROM requests r)
SELECT ((SELECT count(*) FROM closed) + (SELECT count(*) FROM requests))::bigint AS waiting;

-- name: CloseRestoredScheduleRows :one
WITH closed AS (UPDATE mail_queue q
    SET status = 'failed',
        error = sqlc.arg(error)::text,
        failure_class = 'permanent'
    FROM mail_tasks mt
    WHERE mt.id = q.task_id
        AND ((mt.schedule_state = 'fired'
            AND mt.created_at < sqlc.arg(before)::timestamptz
            AND mt.fired_at >= sqlc.arg(before)::timestamptz)
            OR EXISTS (SELECT 1
                       FROM mail_approval_tasks s
                                JOIN mail_approvals a ON a.id = s.approval_id
                       WHERE s.task_id = mt.id
                         AND a.schedule_state = 'fired'
                         AND a.created_at < sqlc.arg(before)::timestamptz
                         AND a.fired_at >= sqlc.arg(before)::timestamptz))
        AND q.status IN ('pending', 'processing')
    RETURNING q.task_id)
SELECT count(*) AS fired_rows, count(DISTINCT task_id) AS fired_sends
FROM closed;

-- The three outcomes of a send are written only by the claim that holds the
-- row: still processing, claimed by this process, at the claimed_at the claim
-- returned. A claim whose lease ran out changes nothing once the row was put
-- back or taken again, by another process or by this one (claimed_at differs
-- then); zero rows says so. A sent or failed row keeps its claim: the process
-- that finished it. One exception: a bulk row its lease made uncertain
-- (ResetDeadJobs) keeps the claim that began its send, and that claim's late
-- sent still lands: the row is sent, not uncertain any more.
-- name: SetMailQueueItemSent :execrows
UPDATE mail_queue
SET status        = 'sent',
    error         = NULL,
    failure_class = NULL,
    sent_at       = NOW()
WHERE id = sqlc.arg(id)
  AND (status = 'processing' OR (status = 'failed' AND failure_class = 'uncertain'))
  AND claimed_by = sqlc.arg(claimed_by)::text
  AND claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- failure_class: transient (the attempts ran out) or permanent (the relay
-- or Graph refused the address), docs/delivery-failures.md. As with sent, the
-- claim that began an uncertain row's send still writes its late refusal: the
-- mail did not go out, and the row says why.
-- name: SetMailQueueItemFailed :execrows
UPDATE mail_queue
SET status        = 'failed',
    attempts      = attempts + 1,
    error         = sqlc.narg(error)::text,
    failure_class = sqlc.arg(failure_class)::text
WHERE id = sqlc.arg(id)
  AND (status = 'processing' OR (status = 'failed' AND failure_class = 'uncertain'))
  AND claimed_by = sqlc.arg(claimed_by)::text
  AND claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- Puts a row back to pending for another attempt, and counts the retry in
-- its send's retried event of the hour (mail_task_events): one row a send
-- and hour, so GET /mail_tasks/{id}/events tells when the relay kept failing.
-- The relay did not take the mail, so its send did not begin:
-- send_started_at goes, and the next claim stamps its own.
-- name: RescheduleMailQueueItem :one
WITH retried AS (
    UPDATE mail_queue q
        SET status = 'pending',
            attempts = q.attempts + 1,
            error = sqlc.narg(error)::text,
            next_attempt_at = NOW() + (sqlc.arg(delay_seconds)::int * INTERVAL '1 second'),
            claimed_at = NULL,
            claimed_by = NULL,
            send_started_at = NULL
        WHERE q.id = sqlc.arg(id)
            AND q.status = 'processing'
            AND q.claimed_by = sqlc.arg(claimed_by)::text
            AND q.claimed_at = sqlc.arg(claimed_at)::timestamptz
        RETURNING q.task_id, q.attempts),
     counted AS (
         INSERT INTO mail_task_events (task_id, kind, count, hour)
             SELECT task_id, 'retried', 1, date_trunc('hour', now(), 'UTC')
             FROM retried
             ON CONFLICT (task_id, hour) WHERE kind = 'retried'
                 DO UPDATE SET count = mail_task_events.count + 1,
                     last_at = now())
SELECT attempts
FROM retried;

-- content_sensitive_at_send is whether the send is sensitive as it is
-- queued: 'true' when its template's key is locked sensitive
-- (template_key_content_locked) whatever the template says, else the
-- template's content_sensitive ('unset' for NULL). It never changes after:
-- mail_task_content_sensitive() reads it first (20261020120000).
-- name: CreateMailTask :one
WITH active_source AS (
    SELECT t.id AS template_id, ml.id AS mail_list_id,
           CASE WHEN template_key_content_locked(t.key) THEN 'true' ELSE COALESCE(t.content_sensitive::text, 'unset') END AS content_sensitive
    FROM templates t
             JOIN mailing_lists ml ON ml.id = sqlc.narg(mail_list_id)::uuid
    WHERE t.id = sqlc.narg(template_id)::uuid
      AND t.archived_at IS NULL
      AND ml.archived_at IS NULL
), inserted_task AS (
    INSERT INTO mail_tasks (sent_by, template_id, mail_list_id, body_variables, content_sensitive_at_send,
                            tracking_requested, purpose, category, transactional_statement, commercial_content_absent,
                            own_event_statement)
        SELECT sqlc.arg(sent_by), template_id, mail_list_id, sqlc.arg(body_variables), content_sensitive,
               sqlc.arg(tracking_requested)::boolean, sqlc.narg(purpose)::text, sqlc.narg(category)::text,
               sqlc.narg(transactional_statement)::boolean, sqlc.narg(commercial_content_absent)::boolean,
               sqlc.narg(own_event_statement)::boolean
        FROM active_source
        RETURNING *
)
SELECT it.id               AS task_id,
       it.body_variables,
       t.name              AS template_name,
       t.subject           AS template_subject,
       t.html_content,
       t.plain_text_content
FROM inserted_task it
         JOIN templates t ON it.template_id = t.id;

-- Everyone on an internal list, as a send to it reads them when it queues
-- its rows.
-- name: ListMailingListAudience :many
SELECT r.full_name, r.email
FROM mailing_list_recipients mlr
         JOIN recipients r ON r.id = mlr.recipient_id
WHERE mlr.mail_list_id = $1;

-- A send's rows. Every row queued here is an e-mail: the channel is left to
-- its default ('email'); a channel that queues its own rows names it.
-- recipient_sub is the recipient's Keycloak subject when the send knew it.
-- tracking_token is the recipient's token when the row is tracked, and
-- tracking_skip_reason why not when the send asked for tracking.
-- list_unsubscribe_url is the recipient's one-click unsubscribe link when
-- core gave one (List-Unsubscribe).
-- name: CreateMailQueueItems :copyfrom
INSERT INTO mail_queue (
    task_id, recipient_full_name, recipient_email,
    subject, body, body_html, priority, recipient_sub,
    tracking_token, tracking_skip_reason, suppressed_but_sent,
    list_unsubscribe_url, source_ref, preference_checked_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- The people among subs whose accounts core is erasing or has erased (an
-- account_blocks row with reason erasure; a disabled account is not one).
-- Queueing and the inbox write nothing to them: Keycloak keeps a person in
-- their Groups until the erasure's last step, and a row written after
-- SkyNotify's own erasure would never be erased.
-- name: GetErasedPeople :many
SELECT person::uuid AS sub
FROM unnest(sqlc.arg(subs)::uuid[]) AS person
WHERE EXISTS (SELECT 1
              FROM account_blocks b
              WHERE b.reason = 'erasure'
                AND b.sub_digest = sha256(convert_to(person::text, 'UTF8')));

-- A recipient whose mail did not render, say a template that slices an empty
-- full name, is written failed, with the render error the send's page shows:
-- the send's other recipients are queued and mail_task_status reports the
-- send failed. Nothing was tried, so attempts stays 0.
-- name: CreateFailedMailQueueItem :exec
INSERT INTO mail_queue (
    task_id, recipient_full_name, recipient_email,
    subject, body, priority, status, error, recipient_sub, failure_class
) VALUES (
    sqlc.arg(task_id), sqlc.arg(recipient_full_name), sqlc.arg(recipient_email),
    '', '', sqlc.arg(priority), 'failed', sqlc.arg(error)::text, sqlc.narg(recipient_sub)::uuid,
    sqlc.arg(failure_class)::text
);

-- Whether a tracked send's links may be counted: whether its template is a
-- System template, and whether its content is sensitive by the one definition
-- the content panel uses (mail_task_content_sensitive: the
-- template says so now or said so when the send was queued, or its key is
-- locked sensitive). The pixel does not depend on it. A send without a
-- template counts as both.
-- name: GetMailTaskClickExclusion :one
SELECT COALESCE(t.system, true)::boolean                                       AS system_template,
       (t.id IS NULL OR mail_task_content_sensitive(mt.id))::boolean AS content_sensitive
FROM mail_tasks mt
         LEFT JOIN templates t ON t.id = mt.template_id
WHERE mt.id = sqlc.arg(task_id);

-- A tracked send's links that are the same for every recipient, each with
-- its own token (open and click tracking), its label and role (one row per
-- <a>: two anchors to one address are two rows, in the mail's order).
-- name: CreateMailTaskLinks :copyfrom
INSERT INTO mail_task_links (task_id, link_token, url, position, label, label_source, role)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- A send's links as the tracking reports show them: each link's position,
-- its target and label (null once emptied), why they were emptied, where the
-- label came from and the link's role.
-- name: ListTrackingLinks :many
SELECT id, position, url, url_cleared_reason, label, label_source, role
FROM mail_task_links
WHERE task_id = sqlc.arg(task_id)
ORDER BY position;

-- The links a tracked row's mail gets its click addresses for when it goes
-- out: the send's links whose address is still kept, in the mail's order.
-- A row written with its label_source is one anchor of its address (named);
-- a row from before is every anchor of its address.
-- name: ListMailTaskLinkTargets :many
SELECT link_token, url::text AS url, (label_source IS NOT NULL)::boolean AS named
FROM mail_task_links
WHERE task_id = sqlc.arg(task_id)
  AND url IS NOT NULL
ORDER BY position;

-- A tracked row whose mail goes out while SKYNOTIFY_TRACKING is off: it goes
-- out clean and its token is closed, so nothing is recorded for it should the
-- flag be turned on again.
-- name: CloseQueueTrackingFlagOff :execrows
UPDATE mail_queue
SET tracking_disabled_at = NOW(),
    tracking_skip_reason = 'flag_off'
WHERE id = sqlc.arg(id)
  AND tracking_token IS NOT NULL
  AND tracking_disabled_at IS NULL;

-- name: GetMailTaskById :one
SELECT mt.*,
       t.name  AS template_name,
       ml.name AS mail_list_name
FROM mail_tasks mt
         LEFT JOIN templates t ON mt.template_id = t.id
         LEFT JOIN mailing_lists ml ON mt.mail_list_id = ml.id
WHERE mt.id = $1;

-- name: CountMailTasks :one
SELECT count(*)
FROM mail_tasks;

-- A send's recipients, newest first. A list send's rows come from one insert
-- and share a created_at, so the id breaks the tie: pages neither repeat nor
-- skip a recipient. A NULL status lists every recipient. skipped keeps the
-- failed rows that were not sent on purpose, as mail_task_status() reads them
-- (a reserved domain, a suppressed or unsubscribed address, a preference, a
-- cancelled send). not_reached keeps the mail that was tried and did not reach:
-- the other failed rows, and those that came back (undelivered).
-- A NULL search lists every recipient; else those whose
-- address or name contains it, as skynotify_search_fold() compares them.
-- suppressed_but_sent: account mail sent to a suppressed address, flagged.
-- undelivered: a report said the delivery to the row's own address failed (an
-- address that does not exist, a full mailbox, a refusal, a server not
-- reached), or the relay refused the address for good. A delay is not one.
-- undelivered_reason: that report's kind and code (a hard one first, else the
-- last), which handlers.undeliveredReason names; '' without one. failure_class: a
-- failed row's class (its own, or mail_failure_class for a row failed before
-- the column); '' for any other status (served as null, handlers.QueueItem).
-- The conditions are written again in CountMailQueueItemsByTaskId (X-Total-Count)
-- and ListSendRecipientIDsCSV (the CSV file): change them together.
-- name: GetMailQueueItemsByTaskId :many
SELECT id, channel, recipient_full_name, recipient_email, status, error, attempts, next_attempt_at, created_at,
       suppressed_but_sent, last_failure, manual_retries,
       EXISTS (SELECT 1
               FROM mail_bounces b
               WHERE b.queue_id = mail_queue.id
                 AND b.action = 'failed'
                 AND b.recipient_matched)::boolean AS undelivered,
       COALESCE((SELECT concat_ws(' ', b.kind, b.status)
                 FROM mail_bounces b
                 WHERE b.queue_id = mail_queue.id
                   AND b.action = 'failed'
                   AND b.recipient_matched
                 ORDER BY (b.kind = 'hard') DESC, b.received_at DESC, b.id DESC
                 LIMIT 1), '')::text AS undelivered_reason,
       (CASE
            WHEN status = 'failed' THEN COALESCE(failure_class, mail_failure_class(error))
            ELSE '' END)::text AS failure_class
FROM mail_queue
WHERE task_id = $1
  AND (sqlc.narg(status)::mail_queue_status IS NULL OR status = sqlc.narg(status)::mail_queue_status)
  AND (sqlc.arg(skipped)::boolean IS FALSE
       OR (status = 'failed'
           AND (COALESCE(error, '') LIKE 'reserved\_domain:%'
                OR COALESCE(error, '') LIKE 'suppressed:%'
                OR COALESCE(error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled'))))
  AND (sqlc.arg(not_reached)::boolean IS FALSE
       OR (status = 'failed'
           AND NOT (COALESCE(error, '') LIKE 'reserved\_domain:%'
                OR COALESCE(error, '') LIKE 'suppressed:%'
                OR COALESCE(error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled')))
       OR EXISTS (SELECT 1
                  FROM mail_bounces b
                  WHERE b.queue_id = mail_queue.id
                    AND b.action = 'failed'
                    AND b.recipient_matched))
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(recipient_email), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(recipient_full_name), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY created_at DESC, id DESC
LIMIT $2 OFFSET $3;

-- A send's failed recipients by class (docs/delivery-failures.md): a row's
-- failure_class, or for a row failed before the column, the class its error
-- reads as (mail_failure_class). Counts only.
-- name: CountMailTaskFailureClasses :many
SELECT COALESCE(failure_class, mail_failure_class(error))::text AS failure_class,
       count(*)                                                 AS count
FROM mail_queue
WHERE task_id = sqlc.arg(task_id)
  AND status = 'failed'
GROUP BY 1;

-- name: CountMailQueueItemsByTaskId :one
SELECT count(*)
FROM mail_queue
WHERE task_id = $1
  AND (sqlc.narg(status)::mail_queue_status IS NULL OR status = sqlc.narg(status)::mail_queue_status)
  AND (sqlc.arg(skipped)::boolean IS FALSE
       OR (status = 'failed'
           AND (COALESCE(error, '') LIKE 'reserved\_domain:%'
                OR COALESCE(error, '') LIKE 'suppressed:%'
                OR COALESCE(error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled'))))
  AND (sqlc.arg(not_reached)::boolean IS FALSE
       OR (status = 'failed'
           AND NOT (COALESCE(error, '') LIKE 'reserved\_domain:%'
                OR COALESCE(error, '') LIKE 'suppressed:%'
                OR COALESCE(error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled')))
       OR EXISTS (SELECT 1
                  FROM mail_bounces b
                  WHERE b.queue_id = mail_queue.id
                    AND b.action = 'failed'
                    AND b.recipient_matched))
  AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(recipient_email), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(recipient_full_name), skynotify_search_fold(sqlc.narg(search)::text)) > 0);


-- One recipient's mail as it is kept — as sent, or as an older release's
-- content sweep masked it — with how it is shown: whether its content is
-- sensitive (each opening recorded), whether it was masked or emptied.
-- name: GetMailQueueItemContent :one
SELECT q.id,
       q.task_id,
       q.status,
       q.subject,
       q.body,
       q.body_html,
       q.created_at,
       mail_task_content_since(mt.schedule_state, mt.created_at, mt.scheduled_at, mt.fired_at, mt.cancelled_at)::timestamptz AS task_content_since,
       mt.content_cleared_at,
       mt.content_masked_at,
       mt.content_masked_by,
       mt.content_masked_variables,
       mail_task_content_sensitive(mt.id)::boolean AS content_sensitive,
       t.key                                       AS template_key
FROM mail_queue q
         JOIN mail_tasks mt ON mt.id = q.task_id
         LEFT JOIN templates t ON t.id = mt.template_id
WHERE q.task_id = sqlc.arg(task_id)
  AND q.id = sqlc.arg(id);

-- Deletes up to batch_size of the oldest records of who opened a sensitive
-- mail that are older than retention_days (SENT_CONTENT_VIEWS_RETENTION_DAYS).
-- name: DeleteOldSentContentViews :execrows
DELETE
FROM sent_content_views
WHERE id IN (SELECT v.id
             FROM sent_content_views v
             WHERE v.created_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
             ORDER BY v.created_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- Records that someone opened one recipient's mail of a sensitive send:
-- masked_by none as sent, variables or patterns as masked by an older release.
-- name: RecordSentContentView :exec
INSERT INTO sent_content_views (task_id, queue_item_id, actor_sub, actor_name, masked_by, masked_variables)
VALUES (sqlc.arg(task_id), sqlc.arg(queue_item_id), sqlc.narg(actor_sub), sqlc.narg(actor_name),
        sqlc.arg(masked_by), sqlc.arg(masked_variables)::text[]);

-- The openings of a send's sensitive content, newest first: who, which queue
-- row, how it was masked (none: as sent). No recipient
-- (idx_sent_content_views_task).
-- name: ListSentContentViews :many
SELECT id, queue_item_id, actor_sub, actor_name, masked_by, masked_variables, created_at
FROM sent_content_views
WHERE task_id = sqlc.arg(task_id)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountSentContentViews :one
SELECT count(*)
FROM sent_content_views
WHERE task_id = sqlc.arg(task_id);

-- Empties the content of up to batch_size sends none of whose rows is still to
-- go out (pending or processing) once they are older than retention_days,
-- sensitive or not: a sensitive send's content is kept as long as any other's,
-- as sent. A scheduled send counts from when it fired, was given up on or was
-- cancelled (mail_task_content_since), and one still to fire is never emptied:
-- it has no row to say it is going out, and its content is what will go. The
-- one person a scheduled send that never fired was for goes with its content.
-- Their rows' subject and body become '' and
-- body_html NULL, as Account erasure leaves a row; the send's body_variables
-- become {}; content_cleared_at says when. Status, recipient, error and counts
-- stay. SKIP LOCKED lets a second replica's sweep take other sends. Returns
-- the sends emptied.
-- name: ClearDueMailContent :many
WITH due AS (SELECT mt.id
             FROM mail_tasks mt
             WHERE mt.content_cleared_at IS NULL
               -- Five minutes for the rows to be written: an image from before
               -- the send's task and rows were written in one transaction
               -- (#58) writes the task first, and a send emptied before its
               -- rows exist would keep them.
               AND mt.created_at < now() - INTERVAL '5 minutes'
               AND mt.created_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
               AND COALESCE(mt.schedule_state, '') NOT IN ('scheduled', 'firing')
               AND mail_task_content_since(mt.schedule_state, mt.created_at, mt.scheduled_at, mt.fired_at, mt.cancelled_at)
                   < now() - make_interval(days => sqlc.arg(retention_days)::int)
               AND NOT EXISTS (SELECT 1
                               FROM mail_queue q
                               WHERE q.task_id = mt.id
                                 AND q.status IN ('pending', 'processing'))
             ORDER BY mt.created_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE OF mt SKIP LOCKED),
     rows AS (UPDATE mail_queue q
         SET subject              = '',
             body                 = '',
             body_html            = NULL,
             list_unsubscribe_url = NULL
         FROM due
         WHERE q.task_id = due.id
           AND (q.subject <> '' OR q.body <> '' OR q.body_html IS NOT NULL OR q.list_unsubscribe_url IS NOT NULL)
         RETURNING q.task_id)
UPDATE mail_tasks mt
SET body_variables           = '{}',
    content_cleared_at       = now(),
    schedule_recipient_name  = NULL,
    schedule_recipient_email = NULL,
    inbox                    = NULL
FROM due
WHERE mt.id = due.id
RETURNING mt.id, (SELECT count(*) FROM rows WHERE rows.task_id = mt.id) AS rows_cleared;

-- content_sensitive_at_send is whether the send is sensitive as it is
-- queued: 'true' when its template's key is locked sensitive
-- (template_key_content_locked) whatever the template says, else the
-- template's content_sensitive ('unset' for NULL). It never changes after:
-- mail_task_content_sensitive() reads it first (20261020120000).
-- name: InsertMailTask :one
INSERT INTO mail_tasks (sent_by, template_id, mail_list_id, form_source_id, body_variables, content_sensitive_at_send,
                        tracking_requested, purpose, category, transactional_statement, commercial_content_absent,
                        own_event_statement, self_test, test_send, erase_after_send)
SELECT sqlc.arg(sent_by), sqlc.arg(template_id), sqlc.narg(mail_list_id), sqlc.narg(form_source_id), sqlc.arg(body_variables),
       CASE WHEN template_key_content_locked(templates.key) THEN 'true' ELSE COALESCE(templates.content_sensitive::text, 'unset') END,
       sqlc.arg(tracking_requested)::boolean, sqlc.narg(purpose)::text, sqlc.narg(category)::text,
       sqlc.narg(transactional_statement)::boolean, sqlc.narg(commercial_content_absent)::boolean,
       sqlc.narg(own_event_statement)::boolean, sqlc.arg(self_test)::boolean, sqlc.arg(test_send)::boolean,
       sqlc.arg(erase_after_send)::boolean
FROM templates
WHERE templates.id = sqlc.arg(template_id)
  AND archived_at IS NULL
RETURNING mail_tasks.id, sent_by, template_id, mail_list_id, body_variables, created_at;

-- content_sensitive_at_send is whether the send is sensitive as it is
-- queued: 'true' when its template's key is locked sensitive
-- (template_key_content_locked) whatever the template says, else the
-- template's content_sensitive ('unset' for NULL). It never changes after:
-- mail_task_content_sensitive() reads it first (20261020120000).
-- erase_after_send: a service's send that keeps no record of its recipient;
-- its row is erased when its outcome is written (20261031230000).
-- sent_by_service: a service or SkyNotify queued it (mail_task_kind()).
-- name: CreateSingleMailTask :one
WITH active_template AS (
    SELECT templates.id,
           CASE WHEN template_key_content_locked(templates.key) THEN 'true' ELSE COALESCE(templates.content_sensitive::text, 'unset') END AS content_sensitive
    FROM templates
    WHERE templates.id = sqlc.narg(template_id)::uuid
      AND archived_at IS NULL
), inserted_task AS (
    INSERT INTO mail_tasks (sent_by, template_id, body_variables, content_sensitive_at_send, tracking_requested,
                            purpose, category, transactional_statement, commercial_content_absent,
                            erase_after_send, sent_by_service)
        SELECT sqlc.arg(sent_by), id, sqlc.arg(body_variables), content_sensitive, sqlc.arg(tracking_requested)::boolean,
               sqlc.narg(purpose)::text, sqlc.narg(category)::text,
               sqlc.narg(transactional_statement)::boolean, sqlc.narg(commercial_content_absent)::boolean,
               sqlc.arg(erase_after_send)::boolean, sqlc.narg(sent_by_service)::boolean
        FROM active_template
        RETURNING *
)
SELECT it.id               AS task_id,
       it.body_variables,
       t.name              AS template_name,
       t.subject           AS template_subject,
       t.html_content,
       t.plain_text_content,
       sqlc.arg(recipient_full_name)::text AS recipient_full_name,
       sqlc.arg(recipient_email)::text AS recipient_email
FROM inserted_task it
         JOIN templates t ON it.template_id = t.id;

-- Turns a send just opened, in the transaction that opened it, into a
-- scheduled one: it goes out at scheduled_at with the version its template
-- publishes now, whatever is published later. The caller holds the template
-- (ShareLockTemplate), so that version is the one it checked. recipient_* is
-- the one person a single mail goes to, NULL for a list or a group.
-- name: ScheduleMailTask :one
UPDATE mail_tasks mt
SET scheduled_at             = sqlc.arg(at)::timestamptz,
    schedule_state           = 'scheduled',
    schedule_due_at          = sqlc.arg(at)::timestamptz,
    template_version_id      = sqlc.arg(template_version_id)::uuid,
    schedule_recipient_name  = sqlc.narg(recipient_name)::text,
    schedule_recipient_email = sqlc.narg(recipient_email)::text
WHERE mt.id = sqlc.arg(id)
  AND mt.schedule_state IS NULL
RETURNING mt.id, mt.scheduled_at::timestamptz AS scheduled_at;

-- A scheduled send as an edit reads it (PATCH /mail_tasks/{id}/schedule), its
-- row locked: a process taking it to fire skips it meanwhile, and one that took
-- it first makes this wait and then read firing. seconds_left is until its
-- time, by the database's clock.
-- name: LockMailTaskSchedule :one
SELECT mt.id,
       mt.sent_by,
       mt.template_id,
       mt.mail_list_id,
       mt.body_variables,
       mt.tracking_requested,
       mt.purpose,
       mt.category,
       mt.template_version_id,
       mt.schedule_state,
       mt.scheduled_at,
       mt.schedule_recipient_name,
       mt.schedule_recipient_email,
       mt.schedule_revision,
       mt.source_ref,
       mt.source_version,
       mt.source_snapshot,
       mt.channels,
       mt.inbox,
       COALESCE(EXTRACT(EPOCH FROM mt.scheduled_at - statement_timestamp()), 0)::float8 AS seconds_left
FROM mail_tasks mt
WHERE mt.id = sqlc.arg(id)
    FOR UPDATE OF mt;

-- An edit of a scheduled send; the caller holds its row (LockMailTaskSchedule).
-- Each edit is a revision, which a later one may name as what it was made from.
-- name: SetMailTaskSchedule :execrows
UPDATE mail_tasks
SET scheduled_at       = sqlc.arg(at)::timestamptz,
    schedule_due_at    = sqlc.arg(at)::timestamptz,
    body_variables     = sqlc.arg(body_variables),
    tracking_requested = sqlc.arg(tracking_requested)::boolean,
    schedule_revision  = schedule_revision + 1
WHERE id = sqlc.arg(id)
  AND schedule_state = 'scheduled';

-- The record a scheduled News send goes out with, beside SetMailTaskSchedule in
-- its transaction: the version it is refreshed to, and what its inbox items say.
-- name: SetScheduledNewsRecord :exec
UPDATE mail_tasks
SET source_version  = sqlc.arg(source_version)::int,
    source_snapshot = sqlc.arg(source_snapshot)::jsonb,
    inbox           = sqlc.narg(inbox)::jsonb
WHERE id = sqlc.arg(id)
  AND schedule_state = 'scheduled'
  AND source_kind = 'news';

-- The version of its record core approved for the audience of a scheduled News
-- send, in place of the one it was scheduled with, beside SetMailTaskSchedule
-- in its transaction. It is a mail, whatever the send was to be.
-- name: ReplaceScheduledNews :exec
UPDATE mail_tasks
SET source_version  = sqlc.arg(source_version)::int,
    source_snapshot = sqlc.arg(source_snapshot)::jsonb,
    category        = CASE WHEN category IS NULL THEN NULL ELSE sqlc.arg(category)::text END,
    inbox           = sqlc.narg(inbox)::jsonb,
    channels        = CASE WHEN 'email' = ANY (channels) THEN channels ELSE 'email'::text || channels END
WHERE id = sqlc.arg(id)
  AND schedule_state = 'scheduled'
  AND source_kind = 'news';

-- Cancels a send that was scheduled and has not fired: nothing goes out. A
-- cancel of one being fired matches no row.
-- name: CancelMailTaskSchedule :execrows
UPDATE mail_tasks
SET schedule_state  = 'cancelled',
    schedule_due_at = NULL,
    cancelled_at    = now(),
    cancelled_by    = sqlc.arg(cancelled_by)::text
WHERE id = sqlc.arg(id)
  AND schedule_state = 'scheduled'
  AND cancelled_at IS NULL;

-- Takes the scheduled send longest due for this process to fire: scheduled and
-- its time come, or firing with the lease of the process that took it run out
-- (it died, or hangs). SKIP LOCKED lets a second process take another one. The
-- claim is claimed_by and schedule_claimed_at together: whatever fires, retries or
-- gives up on the send later matches both, so a process whose lease ran out
-- writes nothing once another took it, itself included. Every time is the
-- database's, so processes whose clocks differ agree on what is due.
--
-- fire_attempts counts the claim, not the failure: a process that dies while
-- firing is counted too. too_late: so long after its time that no attempt is
-- made any more (no process ran, or each died firing it).
-- name: ClaimDueSchedule :one
WITH due AS (SELECT d.id
             FROM mail_tasks d
             WHERE d.schedule_state IN ('scheduled', 'firing')
               AND d.schedule_due_at <= statement_timestamp()
             ORDER BY d.schedule_due_at
             LIMIT 1 FOR UPDATE SKIP LOCKED)
UPDATE mail_tasks mt
SET schedule_state      = 'firing',
    schedule_claimed_by = sqlc.arg(claimed_by)::text,
    schedule_claimed_at = statement_timestamp(),
    schedule_due_at     = statement_timestamp() + make_interval(secs => sqlc.arg(lease_seconds)::int),
    fire_attempts       = mt.fire_attempts + 1
FROM due
WHERE mt.id = due.id
RETURNING mt.id,
    mt.sent_by,
    mt.sent_by_service,
    mt.template_id,
    mt.mail_list_id,
    mt.tracking_requested,
    mt.purpose,
    mt.category,
    mt.schedule_recipient_name,
    mt.schedule_recipient_email,
    mt.scheduled_at::timestamptz AS scheduled_at,
    mt.fire_attempts,
    mt.channels,
    mt.source_ref,
    mt.source_audience,
    COALESCE(mt.source_snapshot ->> 'kind', '')::text AS source_record_kind,
    mt.schedule_claimed_at::timestamptz AS claimed_at,
    (statement_timestamp() > mt.scheduled_at + make_interval(secs => sqlc.arg(too_late_seconds)::int))::boolean AS too_late;

-- The send this process claimed, its row locked, as it is to go out: the
-- version of its template it was scheduled with. No row once the claim is not
-- this process's any more.
-- name: LockFiringSchedule :one
SELECT mt.id,
       mt.template_id,
       mt.mail_list_id,
       mt.body_variables,
       mt.purpose,
       mt.category,
       mt.schedule_recipient_name,
       mt.schedule_recipient_email,
       v.subject,
       v.html_content,
       v.plain_text_content,
       (t.archived_at IS NOT NULL)::boolean        AS template_archived,
       (mt.content_cleared_at IS NOT NULL)::boolean AS content_cleared,
       mt.channels,
       mt.inbox,
       mt.source_ref
FROM mail_tasks mt
         JOIN templates t ON t.id = mt.template_id
         JOIN template_versions v ON v.id = mt.template_version_id
WHERE mt.id = sqlc.arg(id)
  AND mt.schedule_state = 'firing'
  AND mt.schedule_claimed_by = sqlc.arg(claimed_by)::text
  AND mt.schedule_claimed_at = sqlc.arg(claimed_at)::timestamptz
    FOR UPDATE OF mt;

-- Records that the claimed send fired, in the transaction that wrote its rows,
-- so the two are one: a process that dies before it commits wrote neither. The
-- one person a single mail went to is on its row now, not here.
-- name: SetScheduleFired :execrows
UPDATE mail_tasks
SET schedule_state           = 'fired',
    fired_at                 = now(),
    fire_error               = NULL,
    schedule_due_at          = NULL,
    schedule_claimed_by      = NULL,
    schedule_claimed_at      = NULL,
    schedule_recipient_name  = NULL,
    schedule_recipient_email = NULL,
    tracking_requested       = sqlc.arg(tracking_requested)::boolean
WHERE id = sqlc.arg(id)
  AND schedule_state = 'firing'
  AND schedule_claimed_by = sqlc.arg(claimed_by)::text
  AND schedule_claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- Puts the claimed send back for another attempt delay_seconds from now, or at
-- the end of its time (give_up_seconds after it was to go out) when that is
-- sooner, so the last attempt is made then. No row when its time is up already
-- (GiveUpSchedule), or the claim is not this process's any more.
-- name: RetrySchedule :one
UPDATE mail_tasks
SET schedule_state      = 'scheduled',
    schedule_due_at     = LEAST(statement_timestamp() + make_interval(secs => sqlc.arg(delay_seconds)::int),
                                scheduled_at + make_interval(secs => sqlc.arg(give_up_seconds)::int)),
    fire_error          = sqlc.arg(fire_error)::text,
    schedule_claimed_by = NULL,
    schedule_claimed_at = NULL
WHERE id = sqlc.arg(id)
  AND schedule_state = 'firing'
  AND schedule_claimed_by = sqlc.arg(claimed_by)::text
  AND schedule_claimed_at = sqlc.arg(claimed_at)::timestamptz
  AND statement_timestamp() < scheduled_at + make_interval(secs => sqlc.arg(give_up_seconds)::int)
RETURNING schedule_due_at::timestamptz AS next_attempt_at;

-- Gives the claimed send up: it will not go out, and no row was written.
-- name: GiveUpSchedule :execrows
UPDATE mail_tasks
SET schedule_state      = 'fire_failed',
    schedule_due_at     = NULL,
    fire_error          = sqlc.arg(fire_error)::text,
    schedule_claimed_by = NULL,
    schedule_claimed_at = NULL
WHERE id = sqlc.arg(id)
  AND schedule_state = 'firing'
  AND schedule_claimed_by = sqlc.arg(claimed_by)::text
  AND schedule_claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- Gives back a send this process claimed and stopped firing because it is
-- shutting down: due at once, the attempt not counted, so another process
-- takes it without waiting out the lease.
-- name: ReleaseSchedule :execrows
UPDATE mail_tasks
SET schedule_state      = 'scheduled',
    schedule_due_at     = statement_timestamp(),
    fire_attempts       = fire_attempts - 1,
    schedule_claimed_by = NULL,
    schedule_claimed_at = NULL
WHERE id = sqlc.arg(id)
  AND schedule_state = 'firing'
  AND schedule_claimed_by = sqlc.arg(claimed_by)::text
  AND schedule_claimed_at = sqlc.arg(claimed_at)::timestamptz;

-- name: CountMailQueueByStatus :one
WITH tests AS (SELECT q.status
               FROM mail_tasks mt
                        JOIN mail_queue q ON q.task_id = mt.id
               WHERE mt.test_send)
SELECT ((SELECT count(*) FROM mail_queue WHERE status = 'pending')
    - (SELECT count(*) FROM tests WHERE status = 'pending'))::bigint    AS pending,
       ((SELECT count(*) FROM mail_queue WHERE status = 'processing')
           - (SELECT count(*) FROM tests WHERE status = 'processing'))::bigint AS processing,
       ((SELECT count(*) FROM mail_queue WHERE status = 'sent')
           - (SELECT count(*) FROM tests WHERE status = 'sent'))::bigint       AS sent,
       ((SELECT count(*) FROM mail_queue WHERE status = 'failed')
           - (SELECT count(*) FROM tests WHERE status = 'failed'))::bigint     AS failed;

-- A queue row has no sent time of its own. created_at — when that recipient's
-- mail was queued — stands in for it: the dispatcher is woken on enqueue, so a
-- mail that goes through on its first attempt leaves within seconds, and only a
-- retried one (the ladder tops out under eight minutes) can land later.
-- next_attempt_at is not used: every row older than the retry migration holds
-- that migration's timestamp in it.
-- Days are calendar days in time_zone; the series ends on as_of's day and has
-- one row per day, zero-filled. Each day's mail is split by stream, in this
-- order: duyuru (the send's purpose: a News send too, whose template is a
-- System one), system (a System template's mail), duyuru again for a send
-- without a purpose whose row is in the bulk lane (the rule of before), and
-- islem (any other). kinds keeps the mail of the sends whose mail_task_kind()
-- is one of them (every send's when NULL); the kind is read once per send,
-- not once per recipient.
-- name: GetDailySentCounts :many
WITH today AS (SELECT (sqlc.arg(as_of)::timestamptz AT TIME ZONE sqlc.arg(time_zone)::text)::date AS day),
     days AS (SELECT today.day - back AS day
              FROM today,
                   generate_series(0, sqlc.arg(days)::int - 1) AS back),
     sent_rows AS (SELECT q.created_at,
                     CASE
                         WHEN mt.purpose = 'duyuru' THEN 'duyuru'
                         WHEN COALESCE(t.system, false) THEN 'system'
                         WHEN mt.purpose IS NULL AND q.priority <= 0 THEN 'duyuru'
                         ELSE 'islem'
                         END AS stream
              FROM mail_queue q
                       JOIN mail_tasks mt ON mt.id = q.task_id
                       LEFT JOIN templates t ON t.id = mt.template_id
              WHERE q.status = 'sent'
                AND NOT mt.test_send
                AND q.created_at >= ((SELECT min(day) FROM days)::timestamp AT TIME ZONE sqlc.arg(time_zone)::text)
                AND (sqlc.narg(kinds)::text[] IS NULL
                    OR q.task_id IN (SELECT k.task_id
                                     FROM (SELECT DISTINCT s.task_id
                                           FROM mail_queue s
                                           WHERE s.status = 'sent'
                                             AND s.created_at >= ((SELECT min(day) FROM days)::timestamp AT TIME ZONE sqlc.arg(time_zone)::text)) k
                                     WHERE mail_task_kind(k.task_id) = ANY (sqlc.narg(kinds)::text[]))))
SELECT d.day::date        AS day,
       count(s.created_at) AS sent,
       count(s.created_at) FILTER (WHERE s.stream = 'duyuru') AS duyuru,
       count(s.created_at) FILTER (WHERE s.stream = 'islem')  AS islem,
       count(s.created_at) FILTER (WHERE s.stream = 'system') AS system
FROM days d
         LEFT JOIN sent_rows s
                   ON s.created_at >= (d.day::timestamp AT TIME ZONE sqlc.arg(time_zone)::text)
                       AND s.created_at < ((d.day + 1)::timestamp AT TIME ZONE sqlc.arg(time_zone)::text)
GROUP BY d.day
ORDER BY d.day;

-- A send as every screen shows it — the home screen, the send list and a
-- send's own page: the task, the template it used, who it went to, its status
-- as mail_task_status derives it, and its recipients by status. A NULL task_id
-- lists every send and a NULL filter keeps every send (GET /mail_tasks);
-- status is the one the send is listed under (mail_task_list_status), which
-- keeps a send whose every recipient was skipped apart from the failed ones:
-- search matches the template's name, key or subject, the list's name, the
-- Forms form's title, a News send's audience by its name, an approved send's
-- requester, or, on a send to people (no list, no Forms source, not a News
-- send), a recipient's address or name
-- (a scheduled one's before it fires too), as skynotify_search_fold() compares
-- them; created_from and created_before
-- bound created_at; kinds keeps the sends whose mail_task_kind() (bulk,
-- system, single) is one of them. Newest
-- first, the order idx_mail_tasks_created_at_id keeps: the page is read down
-- the index, filtered on mail_tasks alone (every other table is asked through
-- EXISTS), and cut before anything is counted, so the first page costs as
-- little with 50,000 sends as with 50. ListMailTaskSendsSorted is the other
-- orders, with the same filters and columns. refused is the recipients
-- the relay refused for good while sending (in failed, and in undelivered).
-- first_sent_at and last_sent_at are when the send's first and last mail went
-- out, or when the send was made while none has: whether undelivered and refused are known hangs on it
-- (bounce.Reader.Known, bounce.RefusalsKnown).
-- name: ListMailTaskSends :many
WITH page AS (SELECT mt.id
              FROM mail_tasks mt
              WHERE NOT mt.test_send
                AND (sqlc.narg(task_id)::uuid IS NULL OR mt.id = sqlc.narg(task_id)::uuid)
                AND (sqlc.narg(status)::text IS NULL OR mail_task_list_status(mt.id) = sqlc.narg(status)::text)
                AND (sqlc.narg(search)::text IS NULL
                    OR EXISTS (SELECT 1
                               FROM templates t
                               WHERE t.id = mt.template_id
                                 AND (strpos(skynotify_search_fold(t.name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
                                     OR strpos(skynotify_search_fold(COALESCE(t.key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
                                     OR strpos(skynotify_search_fold(t.subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0))
                    OR EXISTS (SELECT 1
                               FROM mailing_lists ml
                               WHERE ml.id = mt.mail_list_id
                                 AND strpos(skynotify_search_fold(ml.name), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
                    OR EXISTS (SELECT 1
                               FROM mail_form_sources fs
                               WHERE fs.id = mt.form_source_id
                                 AND strpos(skynotify_search_fold(COALESCE(fs.form_title, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
                    OR EXISTS (SELECT 1
                               FROM mail_approval_tasks mat
                                        JOIN mail_approvals a ON a.id = mat.approval_id
                               WHERE mat.task_id = mt.id
                                 AND strpos(skynotify_search_fold(COALESCE(a.submitter_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
                    OR (mt.mail_list_id IS NULL AND mt.form_source_id IS NULL AND mt.source_kind IS NULL
                        AND EXISTS (SELECT 1
                                    FROM mail_queue q
                                    WHERE q.task_id = mt.id
                                      AND (strpos(skynotify_search_fold(q.recipient_email), skynotify_search_fold(sqlc.narg(search)::text)) > 0
                                          OR strpos(skynotify_search_fold(q.recipient_full_name), skynotify_search_fold(sqlc.narg(search)::text)) > 0)))
                    OR strpos(skynotify_search_fold(COALESCE(mt.schedule_recipient_email, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
                    OR strpos(skynotify_search_fold(COALESCE(mt.schedule_recipient_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
                    -- A News send's audience, as newsAudienceName names it; a year is found
                    -- with a hyphen too.
                    OR strpos(translate(skynotify_search_fold(CASE
                           WHEN mt.source_kind IS NULL THEN ''
                           WHEN mt.source_audience ~ '^members(#ek-[0-9]+)?$' THEN 'Kayıtlı herkes'
                           WHEN mt.source_audience LIKE 'year\_members:%'
                               THEN COALESCE(NULLIF(mt.source_counts -> 'year' ->> 'label', '') || ' yılı üyeleri', 'Yılın üyeleri')
                           WHEN mt.source_audience LIKE 'teams:%'
                               THEN replace(regexp_replace(regexp_replace(mt.source_audience, '^teams:|#ek-[0-9]+$', '', 'g'), '[^,]*/', '', 'g'), ',', ', ')
                           ELSE '' END), '–', '-'), translate(skynotify_search_fold(sqlc.narg(search)::text), '–', '-')) > 0)
                AND (sqlc.narg(created_from)::timestamptz IS NULL OR mt.created_at >= sqlc.narg(created_from)::timestamptz)
                AND (sqlc.narg(created_before)::timestamptz IS NULL OR mt.created_at < sqlc.narg(created_before)::timestamptz)
                AND (sqlc.narg(kinds)::text[] IS NULL OR mail_task_kind(mt.id) = ANY (sqlc.narg(kinds)::text[]))
                AND (sqlc.narg(template_id)::uuid IS NULL OR mt.template_id = sqlc.narg(template_id)::uuid)
                AND (sqlc.narg(list_id)::uuid IS NULL OR mt.mail_list_id = sqlc.narg(list_id)::uuid)
                AND (sqlc.narg(sent_by)::text IS NULL OR mt.sent_by = sqlc.narg(sent_by)::text)
                AND (sqlc.narg(source_ref)::text IS NULL OR mt.source_ref = sqlc.narg(source_ref)::text)
              ORDER BY mt.created_at DESC, mt.id DESC
              LIMIT $1 OFFSET $2)
SELECT mt.id,
       mt.sent_by,
       mt.template_id,
       mt.mail_list_id,
       mt.form_source_id, fs.form_id, fs.form_title, fs.prepared_at AS form_prepared_at, fs.recipient_count AS form_recipient_count,
       mt.body_variables,
       mt.created_at,
       t.name                       AS template_name,
       t.key                        AS template_key,
       ml.name                      AS mail_list_name,
       (ml.id IS NOT NULL)::boolean AS internal_mail_list,
       mail_task_status(mt.id)      AS status,
       rc.pending,
       rc.processing,
       rc.sent,
       rc.failed,
       rc.skipped,
       rc.reserved,
       rc.suppressed,
       rc.opted_out,
       rc.unsubscribed,
       rc.inactive,
       rc.ambiguous,
       rc.suppressed_but_sent,
       rc.undelivered,
       rc.refused,
       single.recipient_full_name   AS single_recipient_full_name,
       single.recipient_email       AS single_recipient_email,
       mail_task_bulk(mt.id)::boolean              AS bulk,
       mail_task_content_sensitive(mt.id)::boolean AS content_sensitive,
       mt.content_cleared_at,
       mt.content_masked_at,
       mt.tracking_requested,
       mt.purpose,
       mt.category,
       mt.transactional_statement,
       mt.commercial_content_absent,
       mt.own_event_statement,
       mt.paused_at,
       mt.paused_reason,
       mt.cancelled_at,
       rc.cancelled,
       mail_task_kind(mt.id)        AS kind,
       COALESCE(rc.first_sent_at, mt.created_at)::timestamptz AS first_sent_at,
       mail_task_content_since(mt.schedule_state, mt.created_at, mt.scheduled_at, mt.fired_at, mt.cancelled_at)::timestamptz AS content_since,
       COALESCE(rc.last_sent_at, mt.created_at)::timestamptz  AS last_sent_at,
       mt.scheduled_at,
       mt.schedule_state,
       mt.schedule_due_at,
       mt.fire_attempts,
       mt.fire_error,
       mt.fired_at,
       mt.template_version_id,
       mt.schedule_revision,
       mt.schedule_recipient_name,
       mt.schedule_recipient_email,
       mt.source_ref,
       mt.source_version,
       mt.source_audience,
       mt.source_counts,
       mt.channels,
       mt.inbox,
       mt.inbox_counts,
       mt.erase_after_send,
       -- Ekip postası: an approved Team mail request's send to one of its Teams.
       EXISTS (SELECT 1
               FROM mail_approval_tasks mat
                        JOIN mail_approvals a ON a.id = mat.approval_id
               WHERE mat.task_id = mt.id
                 AND a.team_ids IS NOT NULL)::boolean AS team_mail
FROM page
         JOIN mail_tasks mt ON mt.id = page.id
         LEFT JOIN templates t ON mt.template_id = t.id
         LEFT JOIN mailing_lists ml ON mt.mail_list_id = ml.id
         LEFT JOIN mail_form_sources fs ON fs.id = mt.form_source_id
         CROSS JOIN LATERAL (SELECT count(*) FILTER (WHERE q.status = 'pending')    AS pending,
                                    count(*) FILTER (WHERE q.status = 'processing') AS processing,
                                    count(*) FILTER (WHERE q.status = 'sent')       AS sent,
                                    count(*) FILTER (WHERE q.status = 'failed')     AS failed,
                                    count(*) FILTER (WHERE q.status = 'failed' AND (COALESCE(q.error, '') LIKE 'reserved\_domain:%'
                                        OR COALESCE(q.error, '') LIKE 'suppressed:%'
                                        OR COALESCE(q.error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled'))) AS skipped,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error LIKE 'reserved\_domain:%') AS reserved,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error LIKE 'suppressed:%') AS suppressed,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'preference: opted_out') AS opted_out,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'suppressed: unsubscribed') AS unsubscribed,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'preference: inactive') AS inactive,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'preference: ambiguous') AS ambiguous,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'cancelled') AS cancelled,
                                    count(*) FILTER (WHERE q.suppressed_but_sent) AS suppressed_but_sent,
                                    min(q.sent_at) FILTER (WHERE q.status = 'sent') AS first_sent_at,
                                    max(q.sent_at) FILTER (WHERE q.status = 'sent') AS last_sent_at,
                                    count(*) FILTER (WHERE EXISTS (SELECT 1
                                                                   FROM mail_bounces b
                                                                   WHERE b.queue_id = q.id
                                                                     AND b.action = 'failed'
                                                                     AND b.recipient_matched)) AS undelivered,
                                    count(*) FILTER (WHERE EXISTS (SELECT 1
                                                                   FROM mail_bounces b
                                                                   WHERE b.queue_id = q.id
                                                                     AND b.source = 'smtp')) AS refused
                             FROM mail_queue q
                             WHERE q.task_id = mt.id) rc
         LEFT JOIN mail_queue single
                   ON single.id = (SELECT q.id
                                   FROM mail_queue q
                                   WHERE mt.mail_list_id IS NULL
                                     AND q.task_id = mt.id
                                   ORDER BY q.created_at, q.id
                                   LIMIT 1)
ORDER BY mt.created_at DESC, mt.id DESC;

-- ListMailTaskSends in another order (GET /mail_tasks _sort=open_rate or
-- _order=asc): the same filters and the same columns, ordered as sort and
-- ascending say. sort open_rate orders by the share of tracked recipients
-- who likely opened (GET /mail_tasks/{id}/tracking's
-- unique_likely_human_opens / tracked_recipients, the retained totals once
-- its events are gone), sends with no rate last. Every matching send is
-- read to order them; the default order uses ListMailTaskSends.
-- name: ListMailTaskSendsSorted :many
WITH matching AS (SELECT mt.id,
                         mt.created_at,
                         mt.tracking_requested,
                         mt.tracking_closed_at
                  FROM mail_tasks mt
         LEFT JOIN templates t ON t.id = mt.template_id
         LEFT JOIN mailing_lists ml ON ml.id = mt.mail_list_id
         LEFT JOIN mail_form_sources fs ON fs.id = mt.form_source_id
                  WHERE NOT mt.test_send
                    AND (sqlc.narg(task_id)::uuid IS NULL OR mt.id = sqlc.narg(task_id)::uuid)
                    AND (sqlc.narg(status)::text IS NULL OR mail_task_list_status(mt.id) = sqlc.narg(status)::text)
  AND (sqlc.narg(search)::text IS NULL
       OR strpos(skynotify_search_fold(COALESCE(t.name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(t.key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(t.subject, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(ml.name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(fs.form_title, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR EXISTS (SELECT 1
                  FROM mail_approval_tasks mat
                           JOIN mail_approvals a ON a.id = mat.approval_id
                  WHERE mat.task_id = mt.id
                    AND strpos(skynotify_search_fold(COALESCE(a.submitter_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
       OR (mt.mail_list_id IS NULL AND mt.form_source_id IS NULL AND mt.source_kind IS NULL
           AND EXISTS (SELECT 1
                       FROM mail_queue q
                       WHERE q.task_id = mt.id
                         AND (strpos(skynotify_search_fold(q.recipient_email), skynotify_search_fold(sqlc.narg(search)::text)) > 0
                              OR strpos(skynotify_search_fold(q.recipient_full_name), skynotify_search_fold(sqlc.narg(search)::text)) > 0)))
       OR strpos(skynotify_search_fold(COALESCE(mt.schedule_recipient_email, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(mt.schedule_recipient_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       -- A News send's audience, as newsAudienceName names it; a year is found
       -- with a hyphen too.
       OR strpos(translate(skynotify_search_fold(CASE
              WHEN mt.source_kind IS NULL THEN ''
              WHEN mt.source_audience ~ '^members(#ek-[0-9]+)?$' THEN 'Kayıtlı herkes'
              WHEN mt.source_audience LIKE 'year\_members:%'
                  THEN COALESCE(NULLIF(mt.source_counts -> 'year' ->> 'label', '') || ' yılı üyeleri', 'Yılın üyeleri')
              WHEN mt.source_audience LIKE 'teams:%'
                  THEN replace(regexp_replace(regexp_replace(mt.source_audience, '^teams:|#ek-[0-9]+$', '', 'g'), '[^,]*/', '', 'g'), ',', ', ')
              ELSE '' END), '–', '-'), translate(skynotify_search_fold(sqlc.narg(search)::text), '–', '-')) > 0)
  AND (sqlc.narg(created_from)::timestamptz IS NULL OR mt.created_at >= sqlc.narg(created_from)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR mt.created_at < sqlc.narg(created_before)::timestamptz)
  AND (sqlc.narg(kinds)::text[] IS NULL OR mail_task_kind(mt.id) = ANY (sqlc.narg(kinds)::text[]))
  AND (sqlc.narg(template_id)::uuid IS NULL OR mt.template_id = sqlc.narg(template_id)::uuid)
  AND (sqlc.narg(list_id)::uuid IS NULL OR mt.mail_list_id = sqlc.narg(list_id)::uuid)
  AND (sqlc.narg(sent_by)::text IS NULL OR mt.sent_by = sqlc.narg(sent_by)::text)
  AND (sqlc.narg(source_ref)::text IS NULL OR mt.source_ref = sqlc.narg(source_ref)::text)),
     -- The open rate is read only for sort open_rate, and only for the
     -- matching sends that were tracked (tracking_requested is set on every
     -- tracked send), in one pass each over their rows and their events:
     -- per-send subqueries would cost the planner past jit_above_cost.
     rated_tasks AS (SELECT id
                     FROM matching
                     WHERE sqlc.arg(sort)::text = 'open_rate'
                       AND tracking_requested),
     tracked AS (SELECT q.task_id,
                        count(*) FILTER (WHERE q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL) AS tracked,
                        max(q.sent_at) AS last_sent_at
                 FROM mail_queue q
                 WHERE q.task_id IN (SELECT id FROM rated_tasks)
                 GROUP BY q.task_id),
     opened AS (SELECT e.task_id, count(DISTINCT e.queue_id) AS opened
                FROM mail_tracking_events e
                         JOIN mail_queue q ON q.id = e.queue_id
                WHERE e.task_id IN (SELECT id FROM rated_tasks)
                  AND NOT e.automated_likely
                  AND q.sent_at > now() - interval '90 days'
                GROUP BY e.task_id),
     rated AS (SELECT m.id,
                      m.created_at,
                      CASE
                          WHEN sqlc.arg(sort)::text <> 'open_rate' OR NOT m.tracking_requested THEN NULL
                          -- As GET /mail_tasks/{id}/tracking reads it: the retained
                          -- totals once tracking closed or 90 days after the last mail.
                          WHEN m.tracking_closed_at IS NOT NULL
                              OR COALESCE(tr.last_sent_at, m.created_at) <= now() - interval '90 days'
                              THEN tt.unique_likely_human_opens::float8 / NULLIF(tt.tracked_recipients, 0)
                          ELSE COALESCE(op.opened, 0)::float8 / NULLIF(tr.tracked, 0)
                          END AS open_rate
               FROM matching m
                        LEFT JOIN tracked tr ON tr.task_id = m.id
                        LEFT JOIN opened op ON op.task_id = m.id
                        LEFT JOIN mail_task_tracking_totals tt ON tt.task_id = m.id),
     page AS (SELECT id, created_at, open_rate
              FROM rated
              ORDER BY CASE WHEN sqlc.arg(ascending)::boolean THEN open_rate END ASC NULLS LAST,
                       CASE WHEN NOT sqlc.arg(ascending)::boolean THEN open_rate END DESC NULLS LAST,
                       CASE WHEN sqlc.arg(ascending)::boolean THEN created_at END,
                       CASE WHEN sqlc.arg(ascending)::boolean THEN id END,
                       created_at DESC, id DESC
              LIMIT $1 OFFSET $2)
SELECT mt.id,
       mt.sent_by,
       mt.template_id,
       mt.mail_list_id,
       mt.form_source_id, fs.form_id, fs.form_title, fs.prepared_at AS form_prepared_at, fs.recipient_count AS form_recipient_count,
       mt.body_variables,
       mt.created_at,
       t.name                       AS template_name,
       t.key                        AS template_key,
       ml.name                      AS mail_list_name,
       (ml.id IS NOT NULL)::boolean AS internal_mail_list,
       mail_task_status(mt.id)      AS status,
       rc.pending,
       rc.processing,
       rc.sent,
       rc.failed,
       rc.skipped,
       rc.reserved,
       rc.suppressed,
       rc.opted_out,
       rc.unsubscribed,
       rc.inactive,
       rc.ambiguous,
       rc.suppressed_but_sent,
       rc.undelivered,
       rc.refused,
       single.recipient_full_name   AS single_recipient_full_name,
       single.recipient_email       AS single_recipient_email,
       mail_task_bulk(mt.id)::boolean              AS bulk,
       mail_task_content_sensitive(mt.id)::boolean AS content_sensitive,
       mt.content_cleared_at,
       mt.content_masked_at,
       mt.tracking_requested,
       mt.purpose,
       mt.category,
       mt.transactional_statement,
       mt.commercial_content_absent,
       mt.own_event_statement,
       mt.paused_at,
       mt.paused_reason,
       mt.cancelled_at,
       rc.cancelled,
       mail_task_kind(mt.id)        AS kind,
       COALESCE(rc.first_sent_at, mt.created_at)::timestamptz AS first_sent_at,
       mail_task_content_since(mt.schedule_state, mt.created_at, mt.scheduled_at, mt.fired_at, mt.cancelled_at)::timestamptz AS content_since,
       COALESCE(rc.last_sent_at, mt.created_at)::timestamptz  AS last_sent_at,
       mt.scheduled_at,
       mt.schedule_state,
       mt.schedule_due_at,
       mt.fire_attempts,
       mt.fire_error,
       mt.fired_at,
       mt.template_version_id,
       mt.schedule_revision,
       mt.schedule_recipient_name,
       mt.schedule_recipient_email,
       mt.source_ref,
       mt.source_version,
       mt.source_audience,
       mt.source_counts,
       mt.channels,
       mt.inbox,
       mt.inbox_counts,
       mt.erase_after_send,
       -- Ekip postası: an approved Team mail request's send to one of its Teams.
       EXISTS (SELECT 1
               FROM mail_approval_tasks mat
                        JOIN mail_approvals a ON a.id = mat.approval_id
               WHERE mat.task_id = mt.id
                 AND a.team_ids IS NOT NULL)::boolean AS team_mail
FROM page
         JOIN mail_tasks mt ON mt.id = page.id
         LEFT JOIN templates t ON mt.template_id = t.id
         LEFT JOIN mailing_lists ml ON mt.mail_list_id = ml.id
         LEFT JOIN mail_form_sources fs ON fs.id = mt.form_source_id
         CROSS JOIN LATERAL (SELECT count(*) FILTER (WHERE q.status = 'pending')    AS pending,
                                    count(*) FILTER (WHERE q.status = 'processing') AS processing,
                                    count(*) FILTER (WHERE q.status = 'sent')       AS sent,
                                    count(*) FILTER (WHERE q.status = 'failed')     AS failed,
                                    count(*) FILTER (WHERE q.status = 'failed' AND (COALESCE(q.error, '') LIKE 'reserved\_domain:%'
                                        OR COALESCE(q.error, '') LIKE 'suppressed:%'
                                        OR COALESCE(q.error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled'))) AS skipped,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error LIKE 'reserved\_domain:%') AS reserved,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error LIKE 'suppressed:%') AS suppressed,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'preference: opted_out') AS opted_out,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'suppressed: unsubscribed') AS unsubscribed,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'preference: inactive') AS inactive,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'preference: ambiguous') AS ambiguous,
                                    count(*) FILTER (WHERE q.status = 'failed' AND q.error = 'cancelled') AS cancelled,
                                    count(*) FILTER (WHERE q.suppressed_but_sent) AS suppressed_but_sent,
                                    min(q.sent_at) FILTER (WHERE q.status = 'sent') AS first_sent_at,
                                    max(q.sent_at) FILTER (WHERE q.status = 'sent') AS last_sent_at,
                                    count(*) FILTER (WHERE EXISTS (SELECT 1
                                                                   FROM mail_bounces b
                                                                   WHERE b.queue_id = q.id
                                                                     AND b.action = 'failed'
                                                                     AND b.recipient_matched)) AS undelivered,
                                    count(*) FILTER (WHERE EXISTS (SELECT 1
                                                                   FROM mail_bounces b
                                                                   WHERE b.queue_id = q.id
                                                                     AND b.source = 'smtp')) AS refused
                             FROM mail_queue q
                             WHERE q.task_id = mt.id) rc
         LEFT JOIN mail_queue single
                   ON single.id = (SELECT q.id
                                   FROM mail_queue q
                                   WHERE mt.mail_list_id IS NULL
                                     AND q.task_id = mt.id
                                   ORDER BY q.created_at, q.id
                                   LIMIT 1)
ORDER BY CASE WHEN sqlc.arg(ascending)::boolean THEN page.open_rate END ASC NULLS LAST,
         CASE WHEN NOT sqlc.arg(ascending)::boolean THEN page.open_rate END DESC NULLS LAST,
         CASE WHEN sqlc.arg(ascending)::boolean THEN page.created_at END,
         CASE WHEN sqlc.arg(ascending)::boolean THEN page.id END,
         page.created_at DESC, page.id DESC;

-- What came of each of the sends ids names (GET /mail_tasks/report), in no
-- order; the send list's own query gives the rest of the row. Each record is
-- read in one pass over the sends asked for.
--
-- delivered and undelivered: the recipients whose mail went out and never came
-- back, and those that did (the send list's undelivered).
-- Whether they are known is the caller's to say (bounce.Reader.Known).
--
-- tracked, opened, clicked: as GET /mail_tasks/{id}/tracking reads them, the
-- live events for 90 days after the last mail and the counts without people
-- after (retained). Not known (tracking_known) when the send was not tracked or
-- kept no counts; clicked also not (clicks_known) when none of its links has a
-- role.
--
-- unsubscribed: the recipients whose address left the duyuru stream after
-- this mail and before any later duyuru mail. The unsubscribe link names no
-- send, so it is the last mail the address had before leaving; a reversed
-- unsubscribe no longer counts. Not known (unsubscribes_known) for a send with
-- no mail in the duyuru stream (GetDailySentCounts' rule), and once the send's
-- content is cleared, when its recipients' addresses may go too.
-- name: ListSendReportTotals :many
WITH people AS (SELECT q.id,
                       q.task_id,
                       q.status,
                       q.sent_at,
                       lower(q.recipient_email) AS address,
                       (q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL) AS tracked,
                       (mt.purpose = 'duyuru'
                           OR (mt.purpose IS NULL AND NOT COALESCE(t.system, false) AND q.priority <= 0)) AS duyuru
                FROM mail_queue q
                         JOIN mail_tasks mt ON mt.id = q.task_id
                         LEFT JOIN templates t ON t.id = mt.template_id
                WHERE q.task_id = ANY (sqlc.arg(ids)::uuid[])),
     bounced AS (SELECT DISTINCT b.queue_id
                 FROM mail_bounces b
                 WHERE b.queue_id IN (SELECT id FROM people)
                   AND b.action = 'failed'
                   AND b.recipient_matched),
     counts AS (SELECT p.task_id,
                       count(*) FILTER (WHERE p.status = 'sent' AND b.queue_id IS NULL) AS delivered,
                       count(b.queue_id)                AS undelivered,
                       count(*) FILTER (WHERE p.tracked) AS tracked,
                       bool_or(p.duyuru)                AS duyuru,
                       max(p.sent_at)                   AS last_sent_at
                FROM people p
                         LEFT JOIN bounced b ON b.queue_id = p.id
                GROUP BY p.task_id),
     links AS (SELECT l.task_id, bool_or(l.role IS NOT NULL) AS known
               FROM mail_task_links l
               WHERE l.task_id = ANY (sqlc.arg(ids)::uuid[])
               GROUP BY l.task_id),
     events AS (SELECT e.task_id,
                       count(DISTINCT e.queue_id) FILTER (WHERE NOT e.automated_likely) AS opened,
                       count(DISTINCT e.queue_id) FILTER (WHERE e.kind = 'click' AND l.role = 'content') AS clicked
                FROM mail_tracking_events e
                         JOIN people p ON p.id = e.queue_id
                         LEFT JOIN mail_task_links l ON l.id = e.link_id
                WHERE p.sent_at > now() - interval '90 days'
                GROUP BY e.task_id),
     unsubscribes AS (SELECT p.task_id, count(DISTINCT u.id) AS unsubscribed
                      FROM people p
                               JOIN mail_unsubscribes u ON u.address = btrim(p.address)
                          AND u.stream = 'duyuru'
                          AND u.created_at >= p.sent_at
                      WHERE p.duyuru
                        AND p.status = 'sent'
                        AND NOT EXISTS (SELECT 1
                                        FROM mail_queue n
                                                 JOIN mail_tasks nt ON nt.id = n.task_id
                                                 LEFT JOIN templates t ON t.id = nt.template_id
                                        WHERE lower(n.recipient_email) = p.address
                                          AND n.status = 'sent'
                                          AND NOT nt.test_send
                                          AND n.sent_at > p.sent_at
                                          AND n.sent_at <= u.created_at
                                          AND (nt.purpose = 'duyuru'
                                            OR (nt.purpose IS NULL AND NOT COALESCE(t.system, false) AND n.priority <= 0)))
                      GROUP BY p.task_id),
     sends AS (SELECT mt.id,
                      mt.tracking_requested,
                      (mt.content_cleared_at IS NULL AND COALESCE(c.duyuru, false)) AS unsubscribes_known,
                      mt.tracking_closed_at IS NOT NULL
                          OR COALESCE(c.last_sent_at, mt.created_at) <= now() - interval '90 days' AS retained,
                      COALESCE(l.known, true) AS clicks_known
               FROM mail_tasks mt
                        LEFT JOIN counts c ON c.task_id = mt.id
                        LEFT JOIN links l ON l.task_id = mt.id
               WHERE mt.id = ANY (sqlc.arg(ids)::uuid[]))
SELECT s.id,
       COALESCE(c.delivered, 0)::bigint                AS delivered,
       COALESCE(c.undelivered, 0)::bigint              AS undelivered,
       (s.tracking_requested AND (NOT s.retained OR tt.task_id IS NOT NULL))::boolean AS tracking_known,
       s.retained::boolean                             AS retained,
       (CASE WHEN s.retained THEN COALESCE(tt.tracked_recipients, 0) ELSE COALESCE(c.tracked, 0) END)::bigint AS tracked,
       (CASE WHEN s.retained THEN COALESCE(tt.unique_likely_human_opens, 0) ELSE COALESCE(e.opened, 0) END)::bigint AS opened,
       s.clicks_known::boolean                         AS clicks_known,
       (CASE WHEN s.retained THEN COALESCE(tt.unique_clickers, 0) ELSE COALESCE(e.clicked, 0) END)::bigint AS clicked,
       s.unsubscribes_known::boolean                   AS unsubscribes_known,
       COALESCE(u.unsubscribed, 0)::bigint             AS unsubscribed
FROM sends s
         LEFT JOIN counts c ON c.task_id = s.id
         LEFT JOIN events e ON e.task_id = s.id
         LEFT JOIN unsubscribes u ON u.task_id = s.id
         LEFT JOIN mail_task_tracking_totals tt ON tt.task_id = s.id;

-- The recipients of a send its CSV file holds (GET
-- /mail_tasks/{id}/recipients.csv), by id: status, skipped and not_reached as
-- GetMailQueueItemsByTaskId reads them, filter as ListTrackingRecipients does.
-- Read once for the whole file, so that a page never repeats or skips one
-- while the send goes on.
-- name: ListSendRecipientIDsCSV :many
SELECT m.id
FROM mail_queue m
         LEFT JOIN LATERAL (SELECT bool_or(e.kind = 'open' OR NOT e.automated_likely)  AS opened,
                                   bool_or(e.kind = 'click' AND l.role = 'content')    AS clicked,
                                   bool_and(e.automated_likely)                        AS automated_only
                            FROM mail_tracking_events e
                                     LEFT JOIN mail_task_links l ON l.id = e.link_id
                            WHERE sqlc.arg(filter)::text <> ''
                              AND e.queue_id = m.id
                              AND m.sent_at > now() - interval '90 days') seen ON true
WHERE m.task_id = sqlc.arg(task_id)
  AND (sqlc.narg(status)::mail_queue_status IS NULL OR m.status = sqlc.narg(status)::mail_queue_status)
  AND (sqlc.arg(skipped)::boolean IS FALSE
       OR (m.status = 'failed'
           AND (COALESCE(m.error, '') LIKE 'reserved\_domain:%'
                OR COALESCE(m.error, '') LIKE 'suppressed:%'
                OR COALESCE(m.error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled'))))
  AND (sqlc.arg(not_reached)::boolean IS FALSE
       OR (m.status = 'failed'
           AND NOT (COALESCE(m.error, '') LIKE 'reserved\_domain:%'
                OR COALESCE(m.error, '') LIKE 'suppressed:%'
                OR COALESCE(m.error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled')))
       OR EXISTS (SELECT 1
                  FROM mail_bounces b
                  WHERE b.queue_id = m.id
                    AND b.action = 'failed'
                    AND b.recipient_matched))
  AND (sqlc.arg(filter)::text = ''
       OR (sqlc.arg(filter)::text = 'opened' AND seen.opened)
       OR (sqlc.arg(filter)::text = 'not_opened' AND seen.opened IS NOT TRUE
           AND (m.tracking_token IS NOT NULL OR m.tracking_disabled_at IS NOT NULL))
       OR (sqlc.arg(filter)::text = 'clicked' AND seen.clicked)
       OR (sqlc.arg(filter)::text = 'automated_only' AND seen.automated_only))
ORDER BY m.id;

-- One page of those recipients. undelivered, undelivered_reason and
-- failure_class as GetMailQueueItemsByTaskId reads them; opened and clicked as
-- ListTrackingRecipients does (a likely human opening or click; a click on the
-- mail's own links). opens_known is false for a mail not tracked, not sent or
-- past its 90 days, clicks_known also for a send with links none of which has
-- a role.
-- name: ListSendRecipientsCSV :many
SELECT q.id,
       q.recipient_full_name,
       q.recipient_email,
       COALESCE(q.status, 'pending')::text AS status,
       q.suppressed_but_sent,
       (CASE
            WHEN q.status = 'failed' THEN COALESCE(q.failure_class, mail_failure_class(q.error))
            ELSE '' END)::text AS failure_class,
       -- Why a preference kept the mail back: SkyNotify's own fixed words, never the relay's reply.
       (CASE
            WHEN q.status = 'failed' AND COALESCE(q.failure_class, mail_failure_class(q.error)) = 'preference' THEN COALESCE(q.error, '')
            ELSE '' END)::text AS preference_error,
       EXISTS (SELECT 1
               FROM mail_bounces b
               WHERE b.queue_id = q.id
                 AND b.action = 'failed'
                 AND b.recipient_matched)::boolean AS undelivered,
       COALESCE((SELECT concat_ws(' ', b.kind, b.status)
                 FROM mail_bounces b
                 WHERE b.queue_id = q.id
                   AND b.action = 'failed'
                   AND b.recipient_matched
                 ORDER BY (b.kind = 'hard') DESC, b.received_at DESC, b.id DESC
                 LIMIT 1), '')::text AS undelivered_reason,
       observed.known::boolean AS opens_known,
       (observed.known AND EXISTS (SELECT 1
                                   FROM mail_tracking_events e
                                   WHERE e.queue_id = q.id
                                     AND NOT e.automated_likely))::boolean AS opened,
       (observed.known
           AND (NOT EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = q.task_id)
               OR EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = q.task_id AND l.role IS NOT NULL)))::boolean AS clicks_known,
       (observed.known AND EXISTS (SELECT 1
                                   FROM mail_tracking_events e
                                            JOIN mail_task_links l ON l.id = e.link_id
                                   WHERE e.queue_id = q.id
                                     AND e.kind = 'click'
                                     AND l.role = 'content'))::boolean AS clicked
FROM mail_queue q
         CROSS JOIN LATERAL (SELECT COALESCE((q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL)
                                                 AND q.status = 'sent'
                                                 AND q.sent_at > now() - interval '90 days', false) AS known) observed
WHERE q.id = ANY (sqlc.arg(ids)::uuid[])
ORDER BY q.id;

-- Sends by the status they are listed under (mail_task_list_status), over every send whose
-- mail_task_kind() is one of kinds (every send when kinds is NULL): the same
-- numbers CountMailTaskSends gives for each status filter with those kinds.
-- OFFSET 0 keeps the planner from merging the inner query into the counts,
-- which would call the function once for each of them.
-- name: CountMailTasksByStatus :one
SELECT count(*) FILTER (WHERE s.status = 'failed')      AS failed,
       count(*) FILTER (WHERE s.status = 'sending')     AS sending,
       count(*) FILTER (WHERE s.status = 'sent')        AS sent,
       count(*) FILTER (WHERE s.status = 'scheduled')   AS scheduled,
       count(*) FILTER (WHERE s.status = 'fire_failed') AS fire_failed,
       count(*) FILTER (WHERE s.status = 'cancelled')   AS cancelled,
       count(*) FILTER (WHERE s.status = 'skipped')     AS skipped
FROM (SELECT mail_task_list_status(mt.id) AS status
      FROM mail_tasks mt
      WHERE NOT mt.test_send
        AND (sqlc.narg(kinds)::text[] IS NULL
          OR mail_task_kind(mt.id) = ANY (sqlc.narg(kinds)::text[]))
      OFFSET 0) s;

-- The sends ListMailTaskSends lists under the same filters, every page. It
-- joins the other tables rather than asking them through EXISTS, as the page
-- does: with no LIMIT to stop early, per-send subqueries cost the planner
-- past jit_above_cost, and JIT compiling took longer than the count.
-- name: CountMailTaskSends :one
SELECT count(*)
FROM mail_tasks mt
         LEFT JOIN templates t ON t.id = mt.template_id
         LEFT JOIN mailing_lists ml ON ml.id = mt.mail_list_id
         LEFT JOIN mail_form_sources fs ON fs.id = mt.form_source_id
WHERE NOT mt.test_send
  AND (sqlc.narg(status)::text IS NULL OR mail_task_list_status(mt.id) = sqlc.narg(status)::text)
  AND (sqlc.narg(search)::text IS NULL
       OR strpos(skynotify_search_fold(COALESCE(t.name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(t.key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(t.subject, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(ml.name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(fs.form_title, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR EXISTS (SELECT 1
                  FROM mail_approval_tasks mat
                           JOIN mail_approvals a ON a.id = mat.approval_id
                  WHERE mat.task_id = mt.id
                    AND strpos(skynotify_search_fold(COALESCE(a.submitter_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
       OR (mt.mail_list_id IS NULL AND mt.form_source_id IS NULL AND mt.source_kind IS NULL
           AND EXISTS (SELECT 1
                       FROM mail_queue q
                       WHERE q.task_id = mt.id
                         AND (strpos(skynotify_search_fold(q.recipient_email), skynotify_search_fold(sqlc.narg(search)::text)) > 0
                              OR strpos(skynotify_search_fold(q.recipient_full_name), skynotify_search_fold(sqlc.narg(search)::text)) > 0)))
       OR strpos(skynotify_search_fold(COALESCE(mt.schedule_recipient_email, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(mt.schedule_recipient_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       -- A News send's audience, as newsAudienceName names it; a year is found
       -- with a hyphen too.
       OR strpos(translate(skynotify_search_fold(CASE
              WHEN mt.source_kind IS NULL THEN ''
              WHEN mt.source_audience ~ '^members(#ek-[0-9]+)?$' THEN 'Kayıtlı herkes'
              WHEN mt.source_audience LIKE 'year\_members:%'
                  THEN COALESCE(NULLIF(mt.source_counts -> 'year' ->> 'label', '') || ' yılı üyeleri', 'Yılın üyeleri')
              WHEN mt.source_audience LIKE 'teams:%'
                  THEN replace(regexp_replace(regexp_replace(mt.source_audience, '^teams:|#ek-[0-9]+$', '', 'g'), '[^,]*/', '', 'g'), ',', ', ')
              ELSE '' END), '–', '-'), translate(skynotify_search_fold(sqlc.narg(search)::text), '–', '-')) > 0)
  AND (sqlc.narg(created_from)::timestamptz IS NULL OR mt.created_at >= sqlc.narg(created_from)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR mt.created_at < sqlc.narg(created_before)::timestamptz)
  AND (sqlc.narg(kinds)::text[] IS NULL OR mail_task_kind(mt.id) = ANY (sqlc.narg(kinds)::text[]))
  AND (sqlc.narg(template_id)::uuid IS NULL OR mt.template_id = sqlc.narg(template_id)::uuid)
  AND (sqlc.narg(list_id)::uuid IS NULL OR mt.mail_list_id = sqlc.narg(list_id)::uuid)
  AND (sqlc.narg(sent_by)::text IS NULL OR mt.sent_by = sqlc.narg(sent_by)::text)
  AND (sqlc.narg(source_ref)::text IS NULL OR mt.source_ref = sqlc.narg(source_ref)::text);


-- A new Mail onayı request, pending until its deadline. Every later write of
-- a request runs in a transaction that first takes its row lock
-- (LockMailApproval), so its checks, its state change and its events happen
-- in turn, and an approval queues its send once.
-- A request to people is written with them (AddMailApprovalRecipients) in the
-- same transaction: it goes to a list or to people, which is checked when the
-- transaction commits.
-- name: CreateMailApproval :one
INSERT INTO mail_approvals (submitter_sub, submitter_name, submitter_email, submitter_email_unverified, template_id,
                            template_version_id, mail_list_id, form_source_id, body_variables, created_at, submitted_at, deadline_at,
                            updated_at, tracking_requested, purpose, category, transactional_statement,
                            commercial_content_absent, own_event_statement, team_ids, channels, inbox, scheduled_at, from_form)
VALUES (sqlc.arg(submitter_sub), sqlc.narg(submitter_name), sqlc.narg(submitter_email),
        sqlc.arg(submitter_email_unverified), sqlc.arg(template_id),
        sqlc.arg(template_version_id), sqlc.narg(mail_list_id), sqlc.narg(form_source_id), sqlc.arg(body_variables), sqlc.arg(at), sqlc.arg(at),
        sqlc.arg(deadline_at), sqlc.arg(at), sqlc.arg(tracking_requested)::boolean, sqlc.narg(purpose)::text,
        sqlc.narg(category)::text, sqlc.narg(transactional_statement)::boolean, sqlc.narg(commercial_content_absent)::boolean,
        sqlc.narg(own_event_statement)::boolean, sqlc.narg(team_ids)::uuid[], sqlc.arg(channels)::text[], sqlc.narg(inbox)::jsonb,
        sqlc.narg(scheduled_at)::timestamptz, sqlc.arg(from_form)::boolean)
RETURNING *;

-- The people a request goes to, in the order submitted, replacing whoever it
-- went to before; none for a request to a list. emails and full_names pair up
-- by index.
-- name: ClearMailApprovalRecipients :exec
DELETE
FROM mail_approval_recipients
WHERE approval_id = $1;

-- name: AddMailApprovalRecipients :exec
INSERT INTO mail_approval_recipients (approval_id, position, email, full_name)
SELECT sqlc.arg(approval_id), p.position, p.email, (sqlc.arg(full_names)::text[])[p.position]
FROM unnest(sqlc.arg(emails)::text[]) WITH ORDINALITY AS p(email, position);

-- name: ListMailApprovalRecipients :many
SELECT email, full_name
FROM mail_approval_recipients
WHERE approval_id = $1
ORDER BY position;

-- The sends an approval queued, in order: a list's one send, or one per
-- person, each at that person's position.
-- name: AddMailApprovalTasks :exec
INSERT INTO mail_approval_tasks (approval_id, position, task_id)
SELECT sqlc.arg(approval_id), t.position, t.task_id
FROM unnest(sqlc.arg(task_ids)::uuid[]) WITH ORDINALITY AS t(task_id, position);

-- How an approved request's sends went, in totals only (GET
-- /mail_approvals/{id} result): one row per recipient. A skipped row is
-- mail_task_status()'s (never sent, by rule: reserved_domain:, suppressed:,
-- preference: opted_out, inactive or ambiguous, cancelled); failed is every
-- other failed row; pending counts processing too. undelivered: a
-- report said the delivery failed, whatever the row says; returned is those among them whose mail had
-- gone out, so in sent; first_sent_at and last_sent_at are for
-- bounce.Reader.Known, now while none went out.
-- name: CountMailTasksOutcomes :one
WITH outcomes AS (SELECT q.status,
                     q.sent_at,
                     EXISTS (SELECT 1
                             FROM mail_bounces b
                             WHERE b.queue_id = q.id
                               AND b.action = 'failed'
                               AND b.recipient_matched) AS undelivered,
                     q.status = 'failed'
                         AND (COALESCE(q.error, '') LIKE 'reserved\_domain:%'
                         OR COALESCE(q.error, '') LIKE 'suppressed:%'
                         OR COALESCE(q.error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous', 'cancelled')) AS skipped
              FROM mail_queue q
              WHERE q.task_id = ANY (sqlc.arg(task_ids)::uuid[]))
SELECT count(*) FILTER (WHERE status = 'sent')                     AS sent,
       count(*) FILTER (WHERE skipped)                             AS skipped,
       count(*) FILTER (WHERE status = 'failed' AND NOT skipped)   AS failed,
       count(*) FILTER (WHERE status IN ('pending', 'processing')) AS pending,
       count(*) FILTER (WHERE undelivered)                         AS undelivered,
       count(*) FILTER (WHERE undelivered AND status = 'sent')     AS returned,
       COALESCE(min(sent_at), now())::timestamptz                  AS first_sent_at,
       COALESCE(max(sent_at), now())::timestamptz                  AS last_sent_at
FROM outcomes;

-- Takes a request's row lock without waiting for it: a request someone else is
-- deciding right now is refused (55P03) rather than queued behind them — the
-- lock is held while the send is queued, and a wait would hold a connection
-- that send needs.
-- name: LockMailApproval :one
SELECT *
FROM mail_approvals
WHERE id = $1
    FOR UPDATE NOWAIT;

-- The next undecided request past its deadline that no one is deciding right
-- now, locked for the expiry sweep.
-- name: LockDueMailApproval :one
SELECT *
FROM mail_approvals
WHERE state IN ('pending', 'returned')
  AND deadline_at <= sqlc.arg(as_of)
ORDER BY deadline_at, id
LIMIT 1 FOR UPDATE SKIP LOCKED;

-- A NULL deadline leaves the request's deadline as it is.
-- name: SetMailApprovalState :one
UPDATE mail_approvals
SET state       = sqlc.arg(state),
    deadline_at = COALESCE(sqlc.narg(deadline_at), deadline_at),
    updated_at  = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetMailApprovalVariables :one
UPDATE mail_approvals
SET body_variables = sqlc.arg(body_variables),
    updated_at     = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- An approver's edit of where a request goes and what its inbox items say.
-- name: SetMailApprovalChannels :one
UPDATE mail_approvals
SET channels   = sqlc.arg(channels)::text[],
    inbox      = sqlc.narg(inbox)::jsonb,
    updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- When a request goes out, before its approval says so: NULL for at the
-- approval. Its caller holds the row lock, as every query's below.
-- name: SetMailApprovalTime :one
UPDATE mail_approvals
SET scheduled_at    = sqlc.narg(scheduled_at)::timestamptz,
    schedule_state  = NULL,
    schedule_due_at = NULL,
    fire_attempts   = 0,
    fire_error      = NULL,
    updated_at      = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- An approved request waits for its time; approved_hash is what was approved.
-- name: ScheduleMailApproval :one
UPDATE mail_approvals
SET state           = 'approved',
    scheduled_at    = sqlc.arg(scheduled_at)::timestamptz,
    schedule_state  = 'scheduled',
    schedule_due_at = sqlc.arg(scheduled_at)::timestamptz,
    fire_attempts   = 0,
    fire_error      = NULL,
    approved_hash   = sqlc.arg(approved_hash)::bytea,
    updated_at      = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- The approved requests whose time has come, longest due first. Nothing is
-- taken: whoever locks one and finds it still waiting sends it.
-- name: ListDueMailApprovals :many
SELECT id
FROM mail_approvals
WHERE schedule_state = 'scheduled'
  AND schedule_due_at <= sqlc.arg(as_of)::timestamptz
ORDER BY schedule_due_at, id
LIMIT sqlc.arg(batch_size)::int;

-- name: SetMailApprovalFired :exec
UPDATE mail_approvals
SET schedule_state  = 'fired',
    schedule_due_at = NULL,
    fire_error      = NULL,
    fired_at        = sqlc.arg(at),
    updated_at      = sqlc.arg(at)
WHERE id = sqlc.arg(id);

-- An attempt that failed and is made again at next_at; attempts is how many
-- there were before it, so that one attempt is counted once.
-- name: RetryMailApprovalSchedule :execrows
UPDATE mail_approvals
SET schedule_due_at = sqlc.arg(next_at)::timestamptz,
    fire_attempts   = fire_attempts + 1,
    fire_error      = sqlc.arg(fire_error)::text
WHERE id = sqlc.arg(id)
  AND schedule_state = 'scheduled'
  AND scheduled_at = sqlc.arg(scheduled_at)::timestamptz
  AND fire_attempts = sqlc.arg(attempts)::int;

-- Ends a request's schedule without a send: fire_failed, with why, or cancelled.
-- name: EndMailApprovalSchedule :one
UPDATE mail_approvals
SET schedule_state  = sqlc.arg(schedule_state)::text,
    schedule_due_at = NULL,
    fire_error      = sqlc.narg(fire_error)::text,
    updated_at      = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- An approval that no longer holds: the request waits for one again, as
-- submitted now, still for the time it had.
-- name: DropMailApproval :one
UPDATE mail_approvals
SET state           = 'pending',
    schedule_state  = NULL,
    schedule_due_at = NULL,
    fire_attempts   = 0,
    fire_error      = NULL,
    approved_hash   = NULL,
    submitted_at    = sqlc.arg(at),
    deadline_at     = sqlc.arg(deadline_at),
    updated_at      = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- The next undecided request whose time came before an approval, not told so
-- yet, that no one is deciding right now.
-- name: LockMissedMailApproval :one
SELECT *
FROM mail_approvals
WHERE state IN ('pending', 'returned')
  AND schedule_state IS NULL
  AND scheduled_at <= sqlc.arg(as_of)::timestamptz
ORDER BY scheduled_at, id
LIMIT 1 FOR UPDATE SKIP LOCKED;

-- What an approved request's sends wrote to inboxes, one row a send that goes
-- there (mail_tasks.inbox_counts).
-- name: ListMailTasksInboxCounts :many
SELECT inbox_counts
FROM mail_tasks
WHERE id = ANY (sqlc.arg(task_ids)::uuid[])
  AND inbox_counts IS NOT NULL;

-- A resubmission: what would be sent, as the submitter now fills it in,
-- pinned to the version published now, pending again with a new deadline. Its
-- people are written beside it (ClearMailApprovalRecipients, then
-- AddMailApprovalRecipients).
-- name: ResubmitMailApproval :one
UPDATE mail_approvals
SET state               = 'pending',
    template_id         = sqlc.arg(template_id),
    template_version_id = sqlc.arg(template_version_id),
    mail_list_id        = sqlc.narg(mail_list_id),
    form_source_id      = sqlc.narg(form_source_id),
    body_variables      = sqlc.arg(body_variables),
    tracking_requested  = sqlc.arg(tracking_requested)::boolean,
    purpose                   = sqlc.narg(purpose)::text,
    category                  = sqlc.narg(category)::text,
    transactional_statement   = sqlc.narg(transactional_statement)::boolean,
    commercial_content_absent = sqlc.narg(commercial_content_absent)::boolean,
    own_event_statement       = sqlc.narg(own_event_statement)::boolean,
    team_ids                  = sqlc.narg(team_ids)::uuid[],
    channels            = sqlc.arg(channels)::text[],
    inbox               = sqlc.narg(inbox)::jsonb,
    scheduled_at        = sqlc.narg(scheduled_at)::timestamptz,
    from_form           = sqlc.arg(from_form)::boolean,
    schedule_state      = NULL,
    schedule_due_at     = NULL,
    fire_attempts       = 0,
    fire_error          = NULL,
    approved_hash       = NULL,
    submitted_at        = sqlc.arg(at),
    deadline_at         = sqlc.arg(deadline_at),
    updated_at          = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- Team mail at its approval: the Teams whose leadership the submitter still
-- holds, in path order, the first being the request's group too. The caller
-- holds its row lock.
-- name: SetMailApprovalTeams :one
UPDATE mail_approvals
SET team_ids     = sqlc.arg(team_ids)::uuid[],
    mail_list_id = (sqlc.arg(team_ids)::uuid[])[1],
    category     = CASE WHEN category IS NULL THEN NULL
                        ELSE 'team:' || ((sqlc.arg(team_ids)::uuid[])[1])::text || ':duyuru' END,
    updated_at   = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- Numbered after the request's last event; the caller holds its row lock.
-- name: RecordMailApprovalEvent :one
INSERT INTO mail_approval_events (approval_id, seq, kind, actor_sub, actor_name, note, changes, task_id, seen_revision, created_at)
SELECT sqlc.arg(approval_id),
       COALESCE(max(e.seq), 0) + 1,
       sqlc.arg(kind),
       sqlc.narg(actor_sub),
       sqlc.narg(actor_name),
       sqlc.narg(note),
       sqlc.narg(changes),
       sqlc.narg(task_id),
       sqlc.narg(seen_revision),
       sqlc.arg(at)
FROM mail_approval_events e
WHERE e.approval_id = sqlc.arg(approval_id)
RETURNING *;

-- What a request is at now, and what its last submission made it. The caller
-- holds its row lock.
-- name: GetMailApprovalRevision :one
SELECT COALESCE(max(e.seq), 0)::int                                                       AS revision,
       COALESCE(max(e.seq) FILTER (WHERE e.kind IN ('submitted', 'resubmitted')), 0)::int AS submitted_revision
FROM mail_approval_events e
WHERE e.approval_id = sqlc.arg(approval_id);

-- A request as every screen shows it: with its template's name and key, the
-- version the template publishes now, its list's name when the list is an
-- internal one (a Keycloak group's is Keycloak's to give), the people it goes
-- to and the sends it queued, each in order.
-- name: GetMailApproval :one
SELECT sqlc.embed(a),
       t.name                             AS template_name,
       t.key                              AS template_key,
       t.published_version_id             AS template_published_version_id,
       (t.archived_at IS NOT NULL)::boolean AS template_archived,
       ml.name                            AS mail_list_name,
       (ml.id IS NOT NULL)::boolean       AS internal_mail_list,
       fs.form_id, fs.form_title, fs.prepared_at AS form_prepared_at,
       fs.recipient_count AS form_recipient_count, fs.snapshot_hash AS form_snapshot_hash,
       people.emails                      AS recipient_emails,
       people.full_names                  AS recipient_full_names,
       sends.task_ids                     AS task_ids
FROM mail_approvals a
         JOIN templates t ON t.id = a.template_id
         LEFT JOIN mailing_lists ml ON ml.id = a.mail_list_id
         LEFT JOIN mail_form_sources fs ON fs.id = a.form_source_id
         CROSS JOIN LATERAL (SELECT COALESCE(array_agg(r.email ORDER BY r.position), '{}')::text[]     AS emails,
                                    COALESCE(array_agg(r.full_name ORDER BY r.position), '{}')::text[] AS full_names
                             FROM (SELECT r.email, r.full_name, r.position FROM mail_approval_recipients r WHERE r.approval_id = a.id
                                   UNION ALL
                                   SELECT r.email, r.full_name, r.position FROM mail_form_source_recipients r WHERE r.source_id = a.form_source_id) r) people
         CROSS JOIN LATERAL (SELECT COALESCE(array_agg(mat.task_id ORDER BY mat.position), '{}')::uuid[] AS task_ids
                             FROM mail_approval_tasks mat
                             WHERE mat.approval_id = a.id) sends
WHERE a.id = $1;

-- Requests newest submission first, the id breaking ties. A NULL submitter
-- lists everyone's and a NULL state every state. A request is filtered by the
-- state it is in as of as_of: one undecided past its deadline is expired,
-- whether or not the sweep has written it yet. A NULL search keeps every
-- request; else those whose template's name, key or subject, list's name,
-- Forms form's title or requester's name contains it, as skynotify_search_fold() compares them.
-- name: ListMailApprovals :many
SELECT sqlc.embed(a),
       t.name                             AS template_name,
       t.key                              AS template_key,
       t.published_version_id             AS template_published_version_id,
       (t.archived_at IS NOT NULL)::boolean AS template_archived,
       ml.name                            AS mail_list_name,
       (ml.id IS NOT NULL)::boolean       AS internal_mail_list,
       fs.form_id, fs.form_title, fs.prepared_at AS form_prepared_at,
       fs.recipient_count AS form_recipient_count, fs.snapshot_hash AS form_snapshot_hash,
       people.emails                      AS recipient_emails,
       people.full_names                  AS recipient_full_names,
       sends.task_ids                     AS task_ids
FROM mail_approvals a
         JOIN templates t ON t.id = a.template_id
         LEFT JOIN mailing_lists ml ON ml.id = a.mail_list_id
         LEFT JOIN mail_form_sources fs ON fs.id = a.form_source_id
         CROSS JOIN LATERAL (SELECT COALESCE(array_agg(r.email ORDER BY r.position), '{}')::text[]     AS emails,
                                    COALESCE(array_agg(r.full_name ORDER BY r.position), '{}')::text[] AS full_names
                             FROM (SELECT r.email, r.full_name, r.position FROM mail_approval_recipients r WHERE r.approval_id = a.id
                                   UNION ALL
                                   SELECT r.email, r.full_name, r.position FROM mail_form_source_recipients r WHERE r.source_id = a.form_source_id) r) people
         CROSS JOIN LATERAL (SELECT COALESCE(array_agg(mat.task_id ORDER BY mat.position), '{}')::uuid[] AS task_ids
                             FROM mail_approval_tasks mat
                             WHERE mat.approval_id = a.id) sends
WHERE (sqlc.narg(submitter_sub)::text IS NULL OR a.submitter_sub = sqlc.narg(submitter_sub)::text)
  AND (sqlc.narg(state)::mail_approval_state IS NULL OR sqlc.narg(state)::mail_approval_state = (CASE
        WHEN a.state IN ('pending', 'returned') AND a.deadline_at <= sqlc.arg(as_of) THEN 'expired'
        ELSE a.state END))
  AND (sqlc.narg(search)::text IS NULL
       OR strpos(skynotify_search_fold(t.name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(t.key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(t.subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(ml.name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(fs.form_title, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(a.submitter_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
ORDER BY a.submitted_at DESC, a.id DESC
LIMIT $1 OFFSET $2;

-- name: CountMailApprovals :one
SELECT count(*)
FROM mail_approvals a
         JOIN templates t ON t.id = a.template_id
         LEFT JOIN mailing_lists ml ON ml.id = a.mail_list_id
         LEFT JOIN mail_form_sources fs ON fs.id = a.form_source_id
WHERE (sqlc.narg(submitter_sub)::text IS NULL OR a.submitter_sub = sqlc.narg(submitter_sub)::text)
  AND (sqlc.narg(state)::mail_approval_state IS NULL OR sqlc.narg(state)::mail_approval_state = (CASE
        WHEN a.state IN ('pending', 'returned') AND a.deadline_at <= sqlc.arg(as_of) THEN 'expired'
        ELSE a.state END))
  AND (sqlc.narg(search)::text IS NULL
       OR strpos(skynotify_search_fold(t.name), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(t.key, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(t.subject), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(ml.name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(fs.form_title, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0
       OR strpos(skynotify_search_fold(COALESCE(a.submitter_name, '')), skynotify_search_fold(sqlc.narg(search)::text)) > 0);

-- name: ListMailApprovalEvents :many
SELECT *
FROM mail_approval_events
WHERE approval_id = $1
ORDER BY seq;

-- The last event of each of the requests, for the list.
-- name: ListLastMailApprovalEvents :many
SELECT DISTINCT ON (approval_id) *
FROM mail_approval_events
WHERE approval_id = ANY (sqlc.arg(approval_ids)::uuid[])
ORDER BY approval_id, seq DESC;

-- Keeps a template from being published over, archived or changed while a
-- send of it is checked and queued; other sends of it share the lock.
-- name: ShareLockTemplate :one
SELECT *
FROM templates
WHERE id = $1
    FOR SHARE;

-- Keeps an internal list from being archived while a send to it is checked
-- and queued. No row: the id is not an internal list's.
-- name: ShareLockMailingList :one
SELECT *
FROM mailing_lists
WHERE id = $1
    FOR SHARE;

-- Public click resolution is independent of the recipient and the flag: old
-- mail keeps working after withdrawal. No request data becomes a target.
-- name: ResolveTrackingLink :one
SELECT id, task_id, url, url_cleared_reason, created_at
FROM mail_task_links WHERE link_token = $1;

-- All writers lock the recipient before observing its event counts. Separate
-- statements after the lock take a fresh READ COMMITTED snapshot, so two
-- replicas cannot both pass the per-recipient caps on a stale snapshot.
-- name: LockTrackingRecipient :one
SELECT q.id, q.task_id, q.sent_at, now()::timestamptz AS at
FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id
WHERE q.tracking_token = $1 AND q.tracking_disabled_at IS NULL
  AND q.recipient_sub IS NOT NULL AND q.status = 'sent'
  AND q.sent_at IS NOT NULL AND q.sent_at > now() - interval '90 days'
  AND q.sent_at <= now() AND t.tracking_closed_at IS NULL
FOR UPDATE OF q;

-- name: TrackingHasOpen :one
SELECT EXISTS(SELECT 1 FROM mail_tracking_events WHERE queue_id = $1 AND kind = 'open')::boolean;

-- Limits live in SQL as well as the process-wide recording budget. There
-- are at most 20 opens and 50 clicks per recipient across every replica.
-- name: InsertTrackingEvent :execrows
INSERT INTO mail_tracking_events (queue_id, task_id, kind, link_id, occurred_at, source_class, automated_likely, classifier_version)
SELECT q.id, q.task_id, sqlc.arg(kind)::text, sqlc.narg(link_id)::bigint, sqlc.arg(at),
       sqlc.arg(source_class), sqlc.arg(automated_likely), sqlc.arg(classifier_version)
FROM mail_queue q
WHERE q.id = sqlc.arg(queue_id) AND q.tracking_disabled_at IS NULL
  AND q.recipient_sub IS NOT NULL AND q.status = 'sent'
  AND q.sent_at > sqlc.arg(at)::timestamptz - interval '90 days'
  AND q.sent_at <= sqlc.arg(at)
  AND NOT EXISTS (SELECT 1 FROM mail_tasks t WHERE t.id = q.task_id AND t.tracking_closed_at IS NOT NULL)
  AND ((sqlc.arg(kind)::text = 'open' AND sqlc.narg(link_id)::bigint IS NULL
        AND (SELECT count(*) FROM mail_tracking_events e WHERE e.queue_id = q.id AND e.kind = 'open') < 20
        AND NOT EXISTS (SELECT 1 FROM mail_tracking_events e WHERE e.queue_id = q.id AND e.kind = 'open'
                        AND e.occurred_at > sqlc.arg(at)::timestamptz - interval '5 minutes'))
    OR (sqlc.arg(kind)::text = 'click'
        AND EXISTS (SELECT 1 FROM mail_task_links l WHERE l.id = sqlc.narg(link_id)::bigint AND l.task_id = q.task_id
                    AND l.url IS NOT NULL AND l.created_at > sqlc.arg(at)::timestamptz - interval '1 year')
        AND (SELECT count(*) FROM mail_tracking_events e WHERE e.queue_id = q.id AND e.kind = 'click') < 50
        AND NOT EXISTS (SELECT 1 FROM mail_tracking_events e WHERE e.queue_id = q.id AND e.kind = 'click'
                        AND e.link_id = sqlc.narg(link_id)::bigint
                        AND e.occurred_at > sqlc.arg(at)::timestamptz - interval '1 minute')));

-- The third distinct link in five seconds identifies the whole burst, not
-- just its last click. Only this classifier version's contemporaneous events
-- change; newer rules never reinterpret historical events.
-- name: MarkTrackingScannerBurst :exec
UPDATE mail_tracking_events e SET source_class = 'scanner_likely', automated_likely = true
WHERE e.queue_id = sqlc.arg(queue_id) AND e.kind = 'click'
  AND e.classifier_version = sqlc.arg(classifier_version)
  AND e.occurred_at BETWEEN sqlc.arg(at)::timestamptz - interval '5 seconds' AND sqlc.arg(at)
  AND (SELECT count(DISTINCT b.link_id) FROM mail_tracking_events b
       WHERE b.queue_id = e.queue_id AND b.kind = 'click'
         AND b.classifier_version = sqlc.arg(classifier_version)
         AND b.occurred_at BETWEEN sqlc.arg(at)::timestamptz - interval '5 seconds' AND sqlc.arg(at)) >= 3;

-- system_mail: a mail the system sends (a service's single mail, SkyNotify's
-- own approval notice, core's notification): a row of the send is in the
-- system lane (priority > 0, as ProcessSystemQueueItems reads it) and no person
-- queued it (sent_by_service false). Its people are read with the role only.
-- erase_after_send: the send keeps no record of its recipient, so it is never
-- tracked.
-- name: TrackingTaskAccess :one
SELECT t.id, t.sent_by, t.tracking_requested, t.tracking_closed_at,
       COALESCE((SELECT max(q.sent_at) FROM mail_queue q WHERE q.task_id = t.id), t.created_at)::timestamptz AS sent_at,
       COALESCE((SELECT min(q.sent_at) FROM mail_queue q WHERE q.task_id = t.id), t.created_at)::timestamptz AS started_at,
       (t.sent_by_service IS NOT FALSE
           AND EXISTS (SELECT 1 FROM mail_queue q WHERE q.task_id = t.id AND q.priority > 0))::boolean AS system_mail,
       t.erase_after_send
FROM mail_tasks t WHERE t.id = $1;

-- TrackingTaskAccess for several sends at once (an approved Mail onayı
-- request's, GET /mail_approvals/{id} result), in no order.
-- name: TrackingTasksAccess :many
SELECT t.id, t.sent_by, t.tracking_requested, t.tracking_closed_at,
       COALESCE((SELECT max(q.sent_at) FROM mail_queue q WHERE q.task_id = t.id), t.created_at)::timestamptz AS sent_at,
       COALESCE((SELECT min(q.sent_at) FROM mail_queue q WHERE q.task_id = t.id), t.created_at)::timestamptz AS started_at,
       (t.sent_by_service IS NOT FALSE
           AND EXISTS (SELECT 1 FROM mail_queue q WHERE q.task_id = t.id AND q.priority > 0))::boolean AS system_mail,
       t.erase_after_send
FROM mail_tasks t WHERE t.id = ANY (sqlc.arg(ids)::uuid[]);

-- The recipients of sends whose mail went out and who are still tracked, as a
-- News record's results and the retained totals count them. The live report's
-- tracked_recipients has everyone a token was made for: mail that never went
-- out and people whose tracking was closed since (an erasure, a withdrawal)
-- too. Zero once a send's tokens are gone (tracking_closed_at): its retained
-- totals have the number.
-- name: CountStillTrackedRecipients :one
SELECT count(*)
FROM mail_queue
WHERE task_id = ANY (sqlc.arg(task_ids)::uuid[])
  AND status = 'sent'
  AND tracking_token IS NOT NULL
  AND tracking_disabled_at IS NULL;

-- Aggregates remain inside PostgreSQL: a report never loads raw events or
-- people into the HTTP process. Link URLs are omitted: one-recipient sends
-- can have personal URLs and the summary only requires mails:read.
-- A click is counted (unique_clickers, the series' clicks) only on a link of
-- the mail's own (role content):
-- a link the theme adds is no button. A send with links none of which has a
-- role (one from before links were named, or whose theme's links could not
-- be told apart) has those counts null. clicks_by_link lists every link,
-- with its role.
-- name: GetTrackingReport :one
WITH roles AS (
 SELECT (NOT EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = sqlc.arg(task_id))
         OR EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = sqlc.arg(task_id) AND l.role IS NOT NULL)) AS known
), content AS (
 SELECT l.id FROM mail_task_links l WHERE l.task_id = sqlc.arg(task_id) AND l.role = 'content'
), people AS (
 SELECT q.id, (q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL) AS tracked, COALESCE(q.tracking_skip_reason,'not_requested') AS reason
 FROM mail_queue q WHERE q.task_id = sqlc.arg(task_id)
), events AS (
 SELECT e.* FROM mail_tracking_events e JOIN mail_queue q ON q.id = e.queue_id
 WHERE e.task_id = sqlc.arg(task_id) AND q.sent_at > now() - interval '90 days'
), reasons AS (
 SELECT reason, count(*) AS n FROM people WHERE NOT tracked GROUP BY reason
), links AS (
 SELECT l.id, l.position, count(e.id)::int AS clicks, count(DISTINCT e.queue_id)::int AS unique_clickers
 FROM mail_task_links l LEFT JOIN events e ON e.link_id = l.id
 WHERE l.task_id = sqlc.arg(task_id) GROUP BY l.id ORDER BY l.position
), buckets AS (
 SELECT CASE WHEN occurred_at < sqlc.arg(sent_at)::timestamptz + interval '72 hours'
             THEN date_trunc('hour',occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
             ELSE date_trunc('day',occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' END AS at,
        CASE WHEN occurred_at < sqlc.arg(sent_at)::timestamptz + interval '72 hours' THEN 'hour' ELSE 'day' END AS interval,
        count(*) FILTER (WHERE kind='open' AND NOT automated_likely)::int AS likely_human_opens,
        count(*) FILTER (WHERE kind='open' AND automated_likely)::int AS automated_opens,
        CASE WHEN (SELECT known FROM roles) THEN count(*) FILTER (WHERE kind='click' AND NOT automated_likely AND link_id IN (SELECT id FROM content))::int END AS likely_human_clicks,
        CASE WHEN (SELECT known FROM roles) THEN count(*) FILTER (WHERE kind='click' AND automated_likely AND link_id IN (SELECT id FROM content))::int END AS automated_clicks
 FROM events GROUP BY 1,2 ORDER BY 1,2
)
SELECT jsonb_build_object(
 'tracked_recipients',(SELECT count(*) FROM people WHERE tracked),
 'untracked_by_reason',COALESCE((SELECT jsonb_object_agg(reason,n) FROM reasons),'{}'::jsonb),
 'unique_opens',(SELECT count(DISTINCT queue_id) FROM events WHERE kind='open'),
 'unique_likely_human_opens',(SELECT count(DISTINCT queue_id) FROM events WHERE NOT automated_likely),
 'automated_only_recipients',(SELECT count(*) FROM (SELECT queue_id FROM events GROUP BY queue_id HAVING bool_and(automated_likely)) a),
 'unique_clickers',CASE WHEN (SELECT known FROM roles)
                    THEN (SELECT count(DISTINCT queue_id) FROM events WHERE kind='click' AND link_id IN (SELECT id FROM content)) END,
 'clicks_by_link',COALESCE((SELECT jsonb_agg(to_jsonb(links)) FROM links),'[]'::jsonb),
 'series',COALESCE((SELECT jsonb_agg(to_jsonb(buckets)) FROM buckets),'[]'::jsonb)
)::jsonb AS report;

-- unique_clickers is null, as GetTrackingReport has it, for a send with
-- links none of which has a role: its totals were counted on every link.
-- name: GetRetainedTrackingReport :one
SELECT jsonb_build_object('tracked_recipients',tt.tracked_recipients,'untracked_by_reason',tt.untracked_by_reason,
 'unique_opens',tt.unique_opens,'unique_likely_human_opens',tt.unique_likely_human_opens,
 'unique_clickers',CASE WHEN NOT EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = tt.task_id)
                          OR EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = tt.task_id AND l.role IS NOT NULL)
                        THEN tt.unique_clickers END,
 'clicks_by_link',tt.clicks_by_link,'rolled_up_at',tt.rolled_up_at)::jsonb AS report
FROM mail_task_tracking_totals tt WHERE tt.task_id = $1;

-- One aggregate per recipient, then filtering and pagination. Events older
-- than their recipient's 90-day window (tracking.EventRetentionDays) never
-- reappear while retention is disabled or catching up. No tracking token or link target is selected.
-- last_clicked_at and the clicked filter count clicks on the mail's own links
-- only (role content); clicked_links lists every link clicked, the screen
-- reads its role. A click on any link still says the mail was opened; of a
-- mail not tracked nobody knows, so not_opened leaves it out. The filters are
-- written again in ListSendRecipientIDsCSV (the CSV file): change them together.
-- name: ListTrackingRecipients :one
WITH clicked AS (
 SELECT e.queue_id,e.link_id,count(*)::int AS clicks,max(e.occurred_at) AS last_clicked_at
 FROM mail_tracking_events e JOIN mail_queue q ON q.id=e.queue_id
 WHERE e.task_id=sqlc.arg(task_id) AND e.kind='click' AND q.sent_at > now() - interval '90 days'
 GROUP BY e.queue_id,e.link_id
), people AS (
 SELECT q.id,q.recipient_sub,q.recipient_email,q.recipient_full_name,
        (q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL) AS tracked,q.tracking_skip_reason,
        min(e.occurred_at) FILTER (WHERE e.kind='open') AS first_open_at,
        min(e.occurred_at) FILTER (WHERE NOT e.automated_likely AND e.kind='open') AS human_open_at,
        min(e.occurred_at) FILTER (WHERE NOT e.automated_likely AND e.kind='click') AS human_click_at,
        count(e.id) FILTER (WHERE e.kind='open')::int AS open_count,
        max(e.occurred_at) FILTER (WHERE e.kind='click'
                                   AND e.link_id IN (SELECT l.id FROM mail_task_links l WHERE l.task_id=sqlc.arg(task_id) AND l.role='content')) AS last_clicked_at,
        count(e.id)::int AS event_count,
        COALESCE(bool_and(e.automated_likely),false)::boolean AS automated_only,
        COALESCE(jsonb_agg(DISTINCT e.source_class) FILTER (WHERE e.id IS NOT NULL),'[]'::jsonb) AS source_classes,
        COALESCE((SELECT jsonb_agg(jsonb_build_object('link_id',c.link_id,'clicks',c.clicks,'last_clicked_at',c.last_clicked_at) ORDER BY c.link_id)
                  FROM clicked c WHERE c.queue_id=q.id),'[]'::jsonb) AS clicked_links
 FROM mail_queue q LEFT JOIN mail_tracking_events e ON e.queue_id=q.id AND q.sent_at > now() - interval '90 days'
 WHERE q.task_id=sqlc.arg(task_id)
 GROUP BY q.id
), filtered AS (
 SELECT * FROM people WHERE sqlc.arg(filter)::text='' OR
  (sqlc.arg(filter)::text='opened' AND (first_open_at IS NOT NULL OR human_click_at IS NOT NULL)) OR
  (sqlc.arg(filter)::text='not_opened' AND tracked AND first_open_at IS NULL AND human_click_at IS NULL) OR
  (sqlc.arg(filter)::text='clicked' AND last_clicked_at IS NOT NULL) OR
  (sqlc.arg(filter)::text='automated_only' AND automated_only AND event_count>0)
), page AS (
 SELECT id,recipient_sub,recipient_email,recipient_full_name,tracked,tracking_skip_reason,
 first_open_at,COALESCE(human_open_at,human_click_at) AS first_likely_human_open_at,
 CASE WHEN human_open_at IS NULL AND human_click_at IS NOT NULL THEN 'click_inferred'
      WHEN human_open_at IS NOT NULL THEN 'open' ELSE NULL END AS likely_human_open_source,
 open_count,last_clicked_at,automated_only,source_classes,clicked_links
 FROM filtered ORDER BY recipient_full_name,id LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset)
)
SELECT jsonb_build_object('total',(SELECT count(*) FROM filtered),'items',COALESCE((SELECT jsonb_agg(to_jsonb(page)) FROM page),'[]'::jsonb))::jsonb AS recipients;


-- Forms snapshots are prepared by the trusted service, owned by a person,
-- and bound exactly once inside that person's approval or send transaction.
-- name: CreateMailFormSource :one
INSERT INTO mail_form_sources(id, owner_sub, form_id, form_title, prepared_at, expires_at,
 response_count, recipient_count, skipped_count, duplicate_count, snapshot_hash)
VALUES(sqlc.arg(id),sqlc.arg(owner_sub),sqlc.arg(form_id),sqlc.arg(form_title),sqlc.arg(prepared_at),sqlc.arg(expires_at),
 sqlc.arg(response_count),sqlc.arg(recipient_count),sqlc.arg(skipped_count),sqlc.arg(duplicate_count),sqlc.arg(snapshot_hash))
RETURNING *;

-- name: AddMailFormSourceRecipients :exec
INSERT INTO mail_form_source_recipients(source_id,position,email,full_name)
SELECT sqlc.arg(source_id),p.position,p.email,(sqlc.arg(full_names)::text[])[p.position]
FROM unnest(sqlc.arg(emails)::text[]) WITH ORDINALITY AS p(email,position);

-- name: GetOwnedMailFormSource :one
SELECT * FROM mail_form_sources WHERE id=$1 AND owner_sub=$2;

-- name: LockOwnedMailFormSource :one
SELECT * FROM mail_form_sources WHERE id=$1 AND owner_sub=$2 FOR UPDATE NOWAIT;

-- name: LockMailFormSource :one
SELECT * FROM mail_form_sources WHERE id=$1 FOR UPDATE NOWAIT;

-- name: ListMailFormSourceRecipientNames :many
-- The respondents' names, to count those a send greets without one (a
-- recipient name tag prints its fallback, or nothing, for them) by the
-- mailer's own rule (mailer.HasRecipientName), not SQL's idea of white space.
SELECT full_name FROM mail_form_source_recipients WHERE source_id=$1;

-- name: ListMailFormSourceRecipients :many
SELECT * FROM mail_form_source_recipients WHERE source_id=$1 ORDER BY position;

-- name: ConsumeMailFormSource :one
UPDATE mail_form_sources
SET consumed_at=sqlc.arg(at), consumed_approval_id=sqlc.narg(approval_id), consumed_task_id=sqlc.narg(task_id), consume_request_hash=sqlc.arg(request_hash)
WHERE id=sqlc.arg(id) AND consumed_at IS NULL AND invalidated_at IS NULL
RETURNING *;

-- name: DeleteExpiredMailFormSources :execrows
DELETE FROM mail_form_sources WHERE id IN (
 SELECT fs.id FROM mail_form_sources fs WHERE fs.consumed_at IS NULL AND fs.expires_at <= sqlc.arg(at)
 ORDER BY fs.expires_at,fs.id LIMIT sqlc.arg(batch_size) FOR UPDATE SKIP LOCKED
);

-- A notification type the Template seed states for the first time; no row when
-- the key already has one (a concurrent seed of it waits here for the first).
-- name: InsertNotificationType :execrows
INSERT INTO notification_types (key, category, required, default_channels, lane, sample_variables, seeded_revision)
VALUES (sqlc.arg(key)::text, sqlc.narg(category)::text, sqlc.arg(required)::boolean,
        sqlc.arg(default_channels)::text[], sqlc.arg(lane)::text, sqlc.narg(sample_variables)::jsonb, 1)
ON CONFLICT (key) DO NOTHING;

-- name: LockNotificationType :one
SELECT *
FROM notification_types
WHERE key = $1
FOR UPDATE;

-- A type's next revision, the Template seed's or an operator's; its archive is
-- left as it is. The type is locked (LockNotificationType).
-- name: UpdateNotificationType :one
UPDATE notification_types
SET category            = sqlc.narg(category)::text,
    required            = sqlc.arg(required)::boolean,
    default_channels    = sqlc.arg(default_channels)::text[],
    lane                = sqlc.arg(lane)::text,
    sample_variables    = sqlc.narg(sample_variables)::jsonb,
    revision            = revision + 1,
    seeded_revision     = CASE WHEN sqlc.arg(by_operator)::boolean THEN seeded_revision ELSE revision + 1 END,
    operator_changed_at = CASE WHEN sqlc.arg(by_operator)::boolean THEN now() END,
    operator_changed_by = CASE WHEN sqlc.arg(by_operator)::boolean THEN sqlc.narg(author_sub)::text END,
    updated_at          = now()
WHERE key = sqlc.arg(key)::text
RETURNING *;

-- The Template seed asks for what an operator already made of the type: from
-- here on it is the seed's again, with no new revision.
-- name: MarkNotificationTypeSeeded :one
UPDATE notification_types
SET seeded_revision     = revision,
    operator_changed_at = NULL,
    operator_changed_by = NULL
WHERE key = $1
RETURNING *;

-- The Template seed's sample variables, while the rest of the type stays as an
-- operator left it: no revision of theirs.
-- name: SetNotificationTypeSample :exec
UPDATE notification_types
SET sample_variables = sqlc.narg(sample_variables)::jsonb,
    updated_at       = now()
WHERE key = sqlc.arg(key)::text
  AND sample_variables IS DISTINCT FROM sqlc.narg(sample_variables)::jsonb;

-- A revision already recorded stays as it is.
-- name: InsertNotificationTypeRevision :exec
INSERT INTO notification_type_revisions (type, revision, author_kind, author_sub, author_name, snapshot)
VALUES (sqlc.arg(type)::text, sqlc.arg(revision)::int, sqlc.arg(author_kind)::text, sqlc.narg(author_sub)::text,
        sqlc.narg(author_name)::text, sqlc.arg(snapshot)::jsonb)
ON CONFLICT (type, revision) DO NOTHING;

-- name: GetNotificationTypeRevision :one
SELECT *
FROM notification_type_revisions
WHERE type = sqlc.arg(type)::text
  AND revision = sqlc.arg(revision)::int;

-- name: ListNotificationTypeRevisions :many
SELECT *
FROM notification_type_revisions
WHERE type = sqlc.arg(type)::text
ORDER BY revision DESC
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: CountNotificationTypeRevisions :one
SELECT count(*)
FROM notification_type_revisions
WHERE type = $1;

-- Who changed the types that are as an operator left them, of one type or,
-- without a key, of all.
-- name: ListNotificationTypeOperators :many
SELECT r.type, r.author_name
FROM notification_types t
         JOIN notification_type_revisions r ON r.type = t.key AND r.revision = t.revision
WHERE t.operator_changed_at IS NOT NULL
  AND (sqlc.narg(key)::text IS NULL OR t.key = sqlc.narg(key)::text);

-- name: GetNotificationType :one
SELECT *
FROM notification_types
WHERE key = $1;

-- name: ListNotificationTypes :many
SELECT *
FROM notification_types
ORDER BY key;

-- A notification accepted under its caller's Idempotency-Key; nothing when
-- the caller already used the key (a concurrent request with it waits here
-- for the first to commit or roll back).
-- name: InsertNotification :one
INSERT INTO notifications (type, sent_by, idempotency_key, request_sha256, source_kind, source_ref)
VALUES (sqlc.arg(type)::text, sqlc.arg(sent_by)::text, sqlc.arg(idempotency_key)::text,
        sqlc.arg(request_sha256)::text, sqlc.narg(source_kind)::text, sqlc.narg(source_ref)::text)
ON CONFLICT (sent_by, idempotency_key) DO NOTHING
RETURNING id;

-- name: GetNotificationByIdempotencyKey :one
SELECT id, type, request_sha256, result
FROM notifications
WHERE sent_by = sqlc.arg(sent_by)::text
  AND idempotency_key = sqlc.arg(idempotency_key)::text;

-- A single mail accepted under a service's Idempotency-Key, written in the
-- transaction that queues it; nothing when
-- the key is taken: the caller answers the earlier request's answer.
-- name: InsertMailTaskIdempotencyKey :one
INSERT INTO mail_task_idempotency_keys (sent_by, idempotency_key, request_sha256, task_id, result)
VALUES (sqlc.arg(sent_by)::text, sqlc.arg(idempotency_key)::text, sqlc.arg(request_sha256)::text,
        sqlc.arg(task_id)::uuid, sqlc.arg(result)::jsonb)
ON CONFLICT (sent_by, idempotency_key) DO NOTHING
RETURNING task_id;

-- name: GetMailTaskIdempotencyKey :one
SELECT request_sha256, result
FROM mail_task_idempotency_keys
WHERE sent_by = sqlc.arg(sent_by)::text
  AND idempotency_key = sqlc.arg(idempotency_key)::text;

-- Deletes up to batch_size of the keys older than retention_hours: the
-- content sweep's step.
-- name: DeleteOldMailTaskIdempotencyKeys :execrows
DELETE
FROM mail_task_idempotency_keys
WHERE (sent_by, idempotency_key) IN (SELECT k.sent_by, k.idempotency_key
                                     FROM mail_task_idempotency_keys k
                                     WHERE k.created_at < now() - make_interval(hours => sqlc.arg(retention_hours)::int)
                                     ORDER BY k.created_at
                                     LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- name: SetNotificationResult :exec
UPDATE notifications
SET result = sqlc.arg(result)::jsonb
WHERE id = sqlc.arg(id);

-- name: SetMailTaskNotification :exec
UPDATE mail_tasks
SET notification_id = sqlc.arg(notification_id)::uuid
WHERE id = sqlc.arg(id);

-- A send's queue rows as POST /v1/notifications answers them: queued (any row
-- not failed) and failed (a recipient whose mail did not render).
-- name: CountMailTaskRows :one
SELECT count(*) FILTER (WHERE status <> 'failed') AS queued,
       count(*) FILTER (WHERE status = 'failed')  AS failed
FROM mail_queue
WHERE task_id = sqlc.arg(task_id);

-- A notification type's text on a channel other than e-mail (the inbox), as the Template seed states it with the type.
-- name: UpsertNotificationVariant :one
INSERT INTO notification_variants (type, channel, title, summary, link)
VALUES (sqlc.arg(type)::text, sqlc.arg(channel)::text, sqlc.arg(title)::text,
        sqlc.arg(summary)::text, sqlc.arg(link)::text)
ON CONFLICT (type, channel) DO UPDATE
    SET title      = EXCLUDED.title,
        summary    = EXCLUDED.summary,
        link       = EXCLUDED.link,
        updated_at = now()
RETURNING *;

-- name: DeleteNotificationVariant :exec
DELETE FROM notification_variants
WHERE type = sqlc.arg(type)::text
  AND channel = sqlc.arg(channel)::text;

-- name: GetNotificationVariant :one
SELECT *
FROM notification_variants
WHERE type = sqlc.arg(type)::text
  AND channel = sqlc.arg(channel)::text;

-- name: ListNotificationVariants :many
SELECT *
FROM notification_variants
ORDER BY type, channel;

-- One notification's inbox item for each person, its text rendered once:
-- gone in 90 days, or at expires_at when that is sooner. A person already
-- holding the notification's item is left as they are. A person whose account
-- is being erased gets none (GetErasedPeople).
-- name: InsertInboxItems :execrows
INSERT INTO inbox_items (user_id, notification_id, notification_type, title, summary, link, expires_at)
SELECT person, sqlc.arg(notification_id)::uuid, sqlc.arg(notification_type)::text, sqlc.arg(title)::text,
       sqlc.arg(summary)::text, sqlc.narg(link)::text,
       LEAST(now() + interval '90 days', COALESCE(sqlc.narg(expires_at)::timestamptz, 'infinity'::timestamptz))
FROM unnest(sqlc.arg(user_ids)::uuid[]) AS person
WHERE NOT EXISTS (SELECT 1
                  FROM account_blocks b
                  WHERE b.reason = 'erasure'
                    AND b.sub_digest = sha256(convert_to(person::text, 'UTF8')))
ON CONFLICT (notification_id, user_id) DO NOTHING;

-- The items of a send made by hand, one a person, under the send's own type
-- key; a person whose account is being erased gets none.
-- name: InsertSendInboxItems :execrows
INSERT INTO inbox_items (user_id, task_id, notification_type, title, summary, link, expires_at)
SELECT person, sqlc.arg(task_id)::uuid, sqlc.arg(notification_type)::text, sqlc.arg(title)::text,
       sqlc.arg(summary)::text, sqlc.narg(link)::text, now() + interval '90 days'
FROM unnest(sqlc.arg(user_ids)::uuid[]) AS person
WHERE NOT EXISTS (SELECT 1
                  FROM account_blocks b
                  WHERE b.reason = 'erasure'
                    AND b.sub_digest = sha256(convert_to(person::text, 'UTF8')))
ON CONFLICT (task_id, user_id) WHERE task_id IS NOT NULL DO NOTHING;

-- name: SetMailTaskInbox :exec
UPDATE mail_tasks
SET channels = sqlc.arg(channels)::text[],
    inbox    = sqlc.arg(inbox)::jsonb
WHERE id = sqlc.arg(id);

-- name: SetMailTaskInboxCounts :exec
UPDATE mail_tasks
SET inbox_counts = sqlc.arg(inbox_counts)::jsonb
WHERE id = sqlc.arg(id);

-- name: GetMailTaskInboxCounts :one
SELECT inbox_counts
FROM mail_tasks
WHERE id = sqlc.arg(id);

-- The people an item of any send of a News record is in the inbox of: another
-- send of the record writes them none. Read under LockNewsSource.
-- name: ListNewsInboxPeople :many
SELECT DISTINCT i.user_id
FROM mail_tasks mt
         JOIN inbox_items i ON i.task_id = mt.id
WHERE mt.source_ref = sqlc.arg(source_ref)::text;

-- Lets one writer of a Mail onayı request's inbox items on at a time until the
-- transaction ends: the one that tells the approvers and the one that takes
-- their items back once the request is decided. The request's own row lock is
-- not used: someone deciding it would be refused as busy (LockMailApproval).
-- name: LockMailApprovalInbox :exec
SELECT pg_advisory_xact_lock(hashtextextended('skynotify mail approval inbox ' || sqlc.arg(approval_id)::uuid::text, 0));

-- Whether a request still waits for an approver as it was submitted at
-- submitted_at: not decided, expired or resubmitted since.
-- name: MailApprovalWaits :one
SELECT EXISTS (SELECT 1
               FROM mail_approvals
               WHERE id = sqlc.arg(id)::uuid
                 AND state = 'pending'
                 AND submitted_at = sqlc.arg(submitted_at)::timestamptz) AS waits;

-- Ends a notification's inbox items now: what they were about is over. The
-- inbox shows none of them any more, and its sweep deletes them.
-- name: EndInboxItems :execrows
UPDATE inbox_items i
SET expires_at = now()
FROM notifications n
WHERE n.sent_by = sqlc.arg(sent_by)::text
  AND n.idempotency_key = sqlc.arg(idempotency_key)::text
  AND i.notification_id = n.id
  AND i.expires_at > now();

-- A page of one person's inbox, newest first: the items after the cursor
-- (created_at, id), archived ones as archived says (exclude, include, only),
-- none past its expiry.
-- name: ListInboxItems :many
SELECT *
FROM inbox_items
WHERE user_id = sqlc.arg(user_id)::uuid
  AND expires_at > now()
  AND CASE sqlc.arg(archived)::text
          WHEN 'include' THEN true
          WHEN 'only' THEN archived_at IS NOT NULL
          ELSE archived_at IS NULL END
  AND (sqlc.narg(before_created_at)::timestamptz IS NULL
      OR (created_at, id) < (sqlc.narg(before_created_at)::timestamptz, sqlc.narg(before_id)::uuid))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_size)::int;

-- A person's unseen and unread items, archived and expired ones left out.
-- name: CountInboxItems :one
SELECT count(*) FILTER (WHERE seen_at IS NULL) AS unseen,
       count(*) FILTER (WHERE read_at IS NULL) AS unread
FROM inbox_items
WHERE user_id = sqlc.arg(user_id)::uuid
  AND archived_at IS NULL
  AND expires_at > now();

-- One of the person's own items, marked: seen; read (seen too); unread;
-- archived. A mark already there keeps its time. Nothing when the item is not
-- theirs, does not exist or has expired.
-- name: MarkInboxItem :one
UPDATE inbox_items
SET seen_at     = CASE WHEN sqlc.arg(mark)::text IN ('seen', 'read') THEN COALESCE(seen_at, now()) ELSE seen_at END,
    read_at     = CASE sqlc.arg(mark)::text
                      WHEN 'read' THEN COALESCE(read_at, now())
                      WHEN 'unread' THEN NULL
                      ELSE read_at END,
    archived_at = CASE WHEN sqlc.arg(mark)::text = 'archived' THEN COALESCE(archived_at, now()) ELSE archived_at END
WHERE id = sqlc.arg(id)::uuid
  AND user_id = sqlc.arg(user_id)::uuid
  AND expires_at > now()
RETURNING *;

-- Every item of the person's inbox (archived ones left out) not yet seen, or
-- with read not yet read, marked so.
-- name: MarkAllInboxItems :execrows
UPDATE inbox_items
SET seen_at = COALESCE(seen_at, now()),
    read_at = CASE WHEN sqlc.arg(read)::boolean THEN COALESCE(read_at, now()) ELSE read_at END
WHERE user_id = sqlc.arg(user_id)::uuid
  AND archived_at IS NULL
  AND expires_at > now()
  AND (seen_at IS NULL OR (sqlc.arg(read)::boolean AND read_at IS NULL));

-- The inbox sweep: at most batch_size items past their expiry.
-- name: DeleteExpiredInboxItems :execrows
DELETE FROM inbox_items
WHERE id IN (SELECT i.id
             FROM inbox_items i
             WHERE i.expires_at <= sqlc.arg(at)::timestamptz
             ORDER BY i.expires_at, i.id
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);
-- A person's phones (docs/devices.md).

-- Holds the registrations of one device, one person and one token to one
-- writer at a time until the transaction ends, the keys in one order.
-- name: LockDeviceRegistration :exec
SELECT pg_advisory_xact_lock(keys.key)
FROM (SELECT DISTINCT hashtextextended(part, 0) AS key
      FROM unnest(ARRAY ['skynotify:device:' || sqlc.arg(id)::uuid::text,
                         'skynotify:device-user:' || sqlc.arg(user_id)::uuid::text,
                         'skynotify:device-token:' || sqlc.arg(app)::text || ':' || md5(sqlc.arg(token)::text)]) AS part
      ORDER BY 1) AS keys;

-- What a registration takes the place of: the row another id holds with the
-- token, whoever it was, and the id's own row when it was another person's.
-- The push deliveries still waiting for that person go with it.
-- name: DeleteReplacedDevices :exec
DELETE FROM device_registrations
WHERE (app = sqlc.arg(app)::text AND md5(token) = md5(sqlc.arg(token)::text) AND id <> sqlc.arg(id)::uuid)
   OR (id = sqlc.arg(id)::uuid AND user_id <> sqlc.arg(user_id)::uuid);

-- Writes or refreshes the person's device.
-- name: UpsertDeviceRegistration :one
INSERT INTO device_registrations (id, user_id, app, platform, token_kind, token, os_permission, app_version, locale)
VALUES (sqlc.arg(id), sqlc.arg(user_id), sqlc.arg(app), sqlc.arg(platform), sqlc.arg(token_kind), sqlc.arg(token),
        sqlc.arg(os_permission), sqlc.arg(app_version), sqlc.arg(locale))
ON CONFLICT (id) DO UPDATE
    SET app           = EXCLUDED.app,
        platform      = EXCLUDED.platform,
        token_kind    = EXCLUDED.token_kind,
        token         = EXCLUDED.token,
        os_permission = EXCLUDED.os_permission,
        app_version   = EXCLUDED.app_version,
        locale        = EXCLUDED.locale,
        last_seen_at  = EXCLUDED.last_seen_at
RETURNING *;

-- The person's devices past the limit, the longest unseen first; never the
-- one just written.
-- name: DeleteDevicesOverLimit :exec
DELETE FROM device_registrations
WHERE user_id = sqlc.arg(user_id)::uuid
  AND id IN (SELECT d.id
             FROM device_registrations d
             WHERE d.user_id = sqlc.arg(user_id)::uuid
               AND d.id <> sqlc.arg(written)::uuid
             ORDER BY d.last_seen_at DESC, d.id
             OFFSET sqlc.arg(other_devices)::int);

-- A person whose account is blocked has no devices: takes back a row written
-- while the block was being recorded (an erasure that has already passed over
-- the table would leave it).
-- name: DeleteDevicesOfBlockedPerson :execrows
DELETE FROM device_registrations
WHERE user_id = sqlc.arg(user_id)::uuid
  AND EXISTS (SELECT 1
              FROM account_blocks b
              WHERE b.sub_digest = sha256(convert_to(sqlc.arg(user_id)::uuid::text, 'UTF8')));

-- name: ListDevices :many
SELECT *
FROM device_registrations
WHERE user_id = sqlc.arg(user_id)::uuid
ORDER BY last_seen_at DESC, id;

-- name: DeleteDevice :exec
DELETE FROM device_registrations
WHERE id = sqlc.arg(id)::uuid
  AND user_id = sqlc.arg(user_id)::uuid;

-- The sweep: the devices not seen for 270 days.
-- name: DeleteUnseenDevices :execrows
DELETE FROM device_registrations
WHERE last_seen_at < sqlc.arg(at)::timestamptz - interval '270 days';

-- The push channel (docs/push.md).

-- Which of the people have a phone, and whether any of it may show a
-- notification.
-- name: ListPushPeople :many
SELECT user_id, bool_or(os_permission <> 'denied')::boolean AS permitted
FROM device_registrations
WHERE user_id = ANY (sqlc.arg(user_ids)::uuid[])
GROUP BY user_id;

-- One delivery for each phone of the people that may show it, with the title
-- of the person's inbox item and the start of its summary, both without the
-- white space (Go's unicode.IsSpace) around them; an event.message one
-- carries no link. Answers how many people got at least one. A phone
-- being deleted right now is left out: its registration is not waited for.
-- name: InsertPushDeliveries :one
WITH phones AS (SELECT d.id, d.user_id
                FROM device_registrations d
                WHERE d.user_id = ANY (sqlc.arg(user_ids)::uuid[])
                  AND d.os_permission <> 'denied'
                    FOR KEY SHARE SKIP LOCKED),
     ws AS (SELECT E' \t\n\x0B\f\r\u0085\u00A0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u2028\u2029\u202F\u205F\u3000'::text AS chars),
     written AS (
         INSERT INTO push_deliveries (notification_id, device_id, user_id, delivery_mode, title, body, data, expires_at)
             SELECT i.notification_id,
                    p.id,
                    p.user_id,
                    sqlc.arg(delivery_mode)::text,
                    t.title,
                    CASE WHEN char_length(t.summary) > 240 THEN rtrim(left(t.summary, 239), ws.chars) || '…'
                         ELSE t.summary END,
                    CASE WHEN i.notification_type = 'event.message'
                             THEN jsonb_build_object('type', i.notification_type, 'inbox_id', i.id)
                         ELSE jsonb_strip_nulls(jsonb_build_object('type', i.notification_type, 'inbox_id', i.id, 'link', i.link)) END,
                    LEAST(now() + interval '3 days', i.expires_at)
             FROM phones p
                      JOIN inbox_items i ON i.notification_id = sqlc.arg(notification_id)::uuid AND i.user_id = p.user_id
                      CROSS JOIN ws
                      CROSS JOIN LATERAL (SELECT btrim(i.title, ws.chars) AS title, btrim(i.summary, ws.chars) AS summary) t
             RETURNING user_id)
SELECT count(DISTINCT user_id)::int AS people
FROM written;

-- The sender's queue: what waits in one mode, and since when.
-- name: ReadPushQueueMetrics :one
SELECT count(*)::bigint AS pending,
       GREATEST(0, floor(EXTRACT(EPOCH FROM (now() - min(created_at)))))::bigint AS oldest_seconds
FROM push_deliveries
WHERE status = 'pending'
  AND delivery_mode = sqlc.arg(delivery_mode)::text
  AND expires_at > now();

-- One due phone per claim. Unknown modes, including the old NULL rows, are
-- never claimed. The attempt number fences even a re-claim by the same worker.
-- name: ClaimPushDelivery :one
WITH due AS (SELECT p.id
             FROM push_deliveries p
             WHERE p.status = 'pending'
               AND p.delivery_mode IN ('on', 'validate')
               AND p.delivery_mode = sqlc.arg(delivery_mode)::text
               AND p.next_attempt_at <= now()
               AND p.expires_at > now()
               AND (p.lease_until IS NULL OR p.lease_until <= now())
             ORDER BY p.next_attempt_at, p.id
             LIMIT 1 FOR UPDATE SKIP LOCKED)
UPDATE push_deliveries p
SET attempts = p.attempts + 1, lease_until = clock_timestamp() + interval '1 minute'
FROM due
WHERE p.id = due.id AND p.expires_at > clock_timestamp()
RETURNING p.id, p.attempts, p.lease_until::timestamptz AS lease_until, p.delivery_mode::text AS delivery_mode;

-- Read the current address and its registration time together, immediately
-- before sending. The caller closes a refused delivery in the same short
-- transaction. Skip a busy registration rather than race a change of owner.
-- name: PreparePushDelivery :one
SELECT p.notification_id, p.device_id, p.user_id, p.title, p.body,
       d.platform, d.token_kind, d.token, d.last_seen_at,
       COALESCE(n.source_kind, '')::text AS source_kind,
       COALESCE(n.source_ref, '')::text AS source_ref,
       COALESCE(i.id::text, '')::text AS inbox_id,
       COALESCE(i.notification_type, '')::text AS notification_type,
       CASE WHEN i.notification_type = 'event.message' THEN ''
            ELSE COALESCE(p.data ->> 'link', '') END::text AS link,
       LEAST(p.expires_at, i.expires_at)::timestamptz AS expires_at,
       CASE WHEN d.platform = 'ios' THEN
           (SELECT count(*) FROM inbox_items u
            WHERE u.user_id = p.user_id AND u.seen_at IS NULL
              AND u.archived_at IS NULL AND u.expires_at > now())
            ELSE 0 END::int AS unseen,
       (p.created_at > clock_timestamp() - interval '1 minute')::boolean AS fresh,
       CASE WHEN LEAST(p.expires_at, i.expires_at) <= clock_timestamp() THEN 'expired'
            WHEN d.user_id <> p.user_id THEN 'owner_changed'
            WHEN b.sub_digest IS NOT NULL THEN 'disabled'
            WHEN d.os_permission = 'denied' THEN 'permission_denied'
            WHEN i.id IS NULL THEN 'inbox_missing'
            ELSE '' END::text AS refusal
FROM device_registrations d
         JOIN push_deliveries p ON p.device_id = d.id
         JOIN notifications n ON n.id = p.notification_id
         LEFT JOIN inbox_items i ON i.notification_id = p.notification_id AND i.user_id = p.user_id
                            AND i.id::text = p.data ->> 'inbox_id' AND i.notification_type = p.data ->> 'type'
                            AND i.notification_type = n.type
         LEFT JOIN account_blocks b ON b.sub_digest = sha256(convert_to(p.user_id::text, 'UTF8'))
WHERE p.id = sqlc.arg(id)::uuid AND p.status = 'pending'
  AND p.delivery_mode = sqlc.arg(delivery_mode)::text
  AND p.attempts = sqlc.arg(attempts)::int
  AND p.lease_until = sqlc.arg(lease_until)::timestamptz
  AND p.lease_until > clock_timestamp()
    FOR SHARE OF d SKIP LOCKED FOR UPDATE OF p SKIP LOCKED;

-- Accept only this still-live lease. A retry that cannot fit within the
-- original deadline becomes terminal without another claim.
-- An expired row keeps why it last waited, for whoever is asked about it.
-- name: FinishPushDelivery :one
WITH owned AS (SELECT p.id, p.lease_until,
                      CASE WHEN sqlc.arg(status)::text = 'pending'
                                AND GREATEST(sqlc.arg(next_attempt_at)::timestamptz, clock_timestamp()) >= p.expires_at
                           THEN 'expired' ELSE sqlc.arg(status)::text END AS outcome
               FROM push_deliveries p
               WHERE p.id = sqlc.arg(id)::uuid AND p.status = 'pending'
                 AND p.delivery_mode = sqlc.arg(delivery_mode)::text
                 AND p.attempts = sqlc.arg(attempts)::int
                 AND p.lease_until = sqlc.arg(lease_until)::timestamptz
               FOR UPDATE SKIP LOCKED)
UPDATE push_deliveries p
SET status          = o.outcome,
    lease_until     = NULL,
    done_at         = CASE WHEN o.outcome <> 'pending' THEN clock_timestamp() END,
    error_code      = COALESCE(NULLIF(sqlc.arg(error_code)::text, ''), CASE WHEN o.outcome = 'expired' THEN p.error_code END),
    next_attempt_at = CASE WHEN o.outcome = 'pending' THEN sqlc.arg(next_attempt_at)::timestamptz ELSE p.next_attempt_at END
FROM owned o
WHERE p.id = o.id AND o.lease_until > clock_timestamp()
RETURNING p.status;

-- A typed FCM UNREGISTERED reply in live mode can remove only the exact
-- registration that was sent to. Renewing even the same token protects it.
-- Cascading deletes remove the deliveries, including this one.
-- name: DeleteUnregisteredPushDevice :execrows
WITH target AS (SELECT d.id, p.lease_until
                FROM device_registrations d
                         JOIN push_deliveries p ON p.device_id = d.id AND p.user_id = d.user_id
                WHERE p.id = sqlc.arg(id)::uuid AND p.status = 'pending'
                  AND p.delivery_mode = 'on'
                  AND p.attempts = sqlc.arg(attempts)::int
                  AND p.lease_until = sqlc.arg(lease_until)::timestamptz
                  AND d.id = sqlc.arg(device_id)::uuid AND d.user_id = sqlc.arg(user_id)::uuid
                  AND d.platform = sqlc.arg(platform) AND d.token_kind = sqlc.arg(token_kind)
                  AND d.token = sqlc.arg(token) AND d.last_seen_at = sqlc.arg(last_seen_at)
                FOR UPDATE OF d, p SKIP LOCKED)
DELETE FROM device_registrations d
USING target t
WHERE d.id = t.id AND t.lease_until > clock_timestamp();

-- Whom else core is asked about in the same call (docs/push.md): the people
-- whose due deliveries of the type wait too, the longest waiting first.
-- name: ListWaitingPushPeople :many
SELECT p.user_id
FROM push_deliveries p
         JOIN notifications n ON n.id = p.notification_id
WHERE p.status = 'pending'
  AND p.delivery_mode = sqlc.arg(delivery_mode)::text
  AND p.next_attempt_at <= now()
  AND p.expires_at > now()
  AND n.type = sqlc.arg(notification_type)::text
GROUP BY p.user_id
ORDER BY min(p.next_attempt_at), p.user_id
LIMIT sqlc.arg(max_people)::int;

-- The sweep: what nobody sent in time is over.
-- name: ExpirePushDeliveries :execrows
UPDATE push_deliveries
SET status      = 'expired',
    done_at     = sqlc.arg(at)::timestamptz,
    lease_until = NULL
WHERE status = 'pending'
  AND expires_at <= sqlc.arg(at)::timestamptz
  AND (lease_until IS NULL OR lease_until <= sqlc.arg(at)::timestamptz);

-- The sweep: a finished delivery is kept 7 days.
-- name: DeleteDonePushDeliveries :execrows
DELETE FROM push_deliveries
WHERE done_at < sqlc.arg(at)::timestamptz - interval '7 days';

-- Bounces and the suppression list (README,
-- "Geri dönen posta ve bastırma listesi").

-- The queue row a delivery status notification names, locked FOR SHARE until
-- the report is recorded: Account erasure locks the person's rows FOR UPDATE
-- first, so a report either waits for it and finds the row cleared, or holds
-- it off until the suppression it writes is there for erasure to delete.
-- name: LockBounceQueueRow :one
SELECT id, channel, status, recipient_email, sent_at
FROM mail_queue
WHERE id = sqlc.arg(id)
    FOR SHARE;

-- Records what a report or a relay's refusal said about a queue row. A report
-- already recorded (its id's hash) records nothing: 0 rows.
-- name: InsertMailBounce :execrows
INSERT INTO mail_bounces (queue_id, source, kind, action, status, smtp_code, exo_as_code, recipient_matched,
                          ndr_id_sha256, received_at)
VALUES (sqlc.arg(queue_id), sqlc.arg(source)::text, sqlc.arg(kind)::text, sqlc.arg(action)::text,
        sqlc.narg(status)::text, sqlc.narg(smtp_code)::int, sqlc.narg(exo_as_code)::text,
        sqlc.arg(recipient_matched)::boolean, sqlc.narg(ndr_id_sha256)::text, sqlc.arg(received_at)::timestamptz)
ON CONFLICT ON CONSTRAINT mail_bounces_ndr_once DO NOTHING;

-- Suppresses the address of a queue row after a permanent failure: the
-- row's own address, read under a lock (FOR SHARE: a row Account erasure is
-- clearing is waited for and then found empty, and nothing is written). A
-- suppressed address is counted again and keeps its first_seen.
-- name: SuppressQueueRowAddress :execrows
INSERT INTO mail_suppressions (address, recipient_sub, source, reason_code, last_queue_id)
SELECT lower(btrim(q.recipient_email)), q.recipient_sub, sqlc.arg(source)::text, sqlc.arg(reason_code)::text, q.id
FROM mail_queue q
WHERE q.id = sqlc.arg(queue_id)
  AND q.channel = 'email'
  AND btrim(q.recipient_email) LIKE '_%@_%'
    FOR SHARE OF q
ON CONFLICT (address) DO UPDATE
    SET last_seen     = now(),
        count         = mail_suppressions.count + 1,
        source        = EXCLUDED.source,
        reason_code   = EXCLUDED.reason_code,
        last_queue_id = EXCLUDED.last_queue_id,
        recipient_sub = COALESCE(EXCLUDED.recipient_sub, mail_suppressions.recipient_sub);

-- Deletes up to batch_size of the oldest bounces older than retention_days
-- (a year): the content sweep's step.
-- name: DeleteOldMailBounces :execrows
DELETE
FROM mail_bounces
WHERE id IN (SELECT b.id
             FROM mail_bounces b
             WHERE b.received_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
             ORDER BY b.received_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- Deletes up to batch_size of the oldest records of a reversed unsubscribe
-- three years after they were written: the content sweep's step.
-- name: DeleteOldUnsubscribeReactivations :execrows
DELETE
FROM mail_unsubscribe_reactivations
WHERE id IN (SELECT r.id
             FROM mail_unsubscribe_reactivations r
             WHERE r.reactivated_at < now() - interval '3 years'
             ORDER BY r.reactivated_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- Deletes up to batch_size of the oldest records of a removed suppression
-- three years after they were written, as the records of a reversed
-- unsubscribe are: the content sweep's step.
-- name: DeleteOldSuppressionRemovals :execrows
DELETE
FROM mail_suppression_removals
WHERE id IN (SELECT r.id
             FROM mail_suppression_removals r
             WHERE r.removed_at < now() - interval '3 years'
             ORDER BY r.removed_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- The suppressed among a send's recipients (lower-cased addresses): what
-- queueing writes failed, or sends flagged when the send is account mail.
-- name: GetSuppressedAddresses :many
SELECT address, source, reason_code
FROM mail_suppressions
WHERE address = ANY (sqlc.arg(addresses)::text[]);

-- A person's own suppressions (GET /v1/me/email-delivery): the rows suppressed with their sub, and the rows of
-- the addresses their token says are theirs (lower-cased). Each address once
-- (it is the key), oldest first.
-- name: ListPersonSuppressions :many
SELECT address, first_seen
FROM mail_suppressions
WHERE recipient_sub = sqlc.arg(recipient_sub)::uuid
   OR address = ANY (sqlc.arg(addresses)::text[])
ORDER BY first_seen, address;

-- The key of a send's template and whether it is a system template, which
-- together say whether it is account mail (mailer.AccountMail), and the
-- send's purpose, which says its stream (mailer.LaneOf).
-- name: GetMailTaskTemplateKey :one
SELECT t.key, coalesce(t.system, false)::boolean AS system, mt.purpose
FROM mail_tasks mt
         LEFT JOIN templates t ON t.id = mt.template_id
WHERE mt.id = sqlc.arg(task_id);

-- Account mail went to these suppressed addresses anyway.
-- name: FlagSuppressionsExempt :exec
UPDATE mail_suppressions
SET exempt_flagged_at = now()
WHERE address = ANY (sqlc.arg(addresses)::text[]);

-- Records a relay's permanent refusal of a queue row's address.
-- name: InsertSMTPRefusalBounce :exec
INSERT INTO mail_bounces (queue_id, source, kind, action, status, smtp_code)
VALUES (sqlc.arg(queue_id), 'smtp', 'hard', 'failed', sqlc.narg(status)::text, sqlc.arg(smtp_code)::int);

-- The Graph delta link the NDR reader's next poll of mailbox starts from in
-- mode; no row (or a NULL link) reads the inbox from the start.
-- name: GetBounceReaderDeltaLink :one
SELECT delta_link
FROM mail_bounce_reader_state
WHERE mailbox = sqlc.arg(mailbox)::text
  AND mode = sqlc.arg(mode)::text;

-- Records one poll of a mailbox: its delta link when the poll reached the
-- end (NULL keeps the one before, so a poll that failed half way starts
-- again from there), when, its error (NULL: none) and what the reports it
-- read came to, added to the counts. Only a poll that reached the end is a
-- read (last_read_at); the first one, and one 30 days or more after the last,
-- records what came in the 30 days before it (records_since).
-- name: RecordBounceReaderPoll :exec
INSERT INTO mail_bounce_reader_state (mailbox, mode, delta_link, last_polled_at, last_error, reports, not_dsn,
                                      unmatched, hard, soft, delay, other_recipient, duplicate, no_failure,
                                      unreadable, last_read_at, records_since)
VALUES (sqlc.arg(mailbox)::text, sqlc.arg(mode)::text, sqlc.narg(delta_link)::text, sqlc.arg(polled_at)::timestamptz,
        sqlc.narg(last_error)::text, sqlc.arg(reports)::bigint, sqlc.arg(not_dsn)::bigint,
        sqlc.arg(unmatched)::bigint, sqlc.arg(hard)::bigint, sqlc.arg(soft)::bigint, sqlc.arg(delay)::bigint,
        sqlc.arg(other_recipient)::bigint, sqlc.arg(duplicate)::bigint, sqlc.arg(no_failure)::bigint,
        sqlc.arg(unreadable)::bigint,
        CASE WHEN sqlc.narg(delta_link)::text IS NOT NULL THEN sqlc.arg(polled_at)::timestamptz END,
        CASE WHEN sqlc.narg(delta_link)::text IS NOT NULL THEN sqlc.arg(polled_at)::timestamptz - interval '30 days' END)
ON CONFLICT (mailbox, mode) DO UPDATE SET delta_link      = COALESCE(EXCLUDED.delta_link,
                                                                     mail_bounce_reader_state.delta_link),
                                          last_polled_at  = EXCLUDED.last_polled_at,
                                          last_read_at    = COALESCE(EXCLUDED.last_read_at,
                                                                     mail_bounce_reader_state.last_read_at),
                                          records_since   = CASE
                                                                WHEN EXCLUDED.last_read_at IS NULL
                                                                    OR EXCLUDED.last_read_at - interval '30 days' <
                                                                       mail_bounce_reader_state.last_read_at
                                                                    THEN mail_bounce_reader_state.records_since
                                                                ELSE EXCLUDED.records_since END,
                                          last_error      = EXCLUDED.last_error,
                                          reports         = mail_bounce_reader_state.reports + EXCLUDED.reports,
                                          not_dsn         = mail_bounce_reader_state.not_dsn + EXCLUDED.not_dsn,
                                          unmatched       = mail_bounce_reader_state.unmatched + EXCLUDED.unmatched,
                                          hard            = mail_bounce_reader_state.hard + EXCLUDED.hard,
                                          soft            = mail_bounce_reader_state.soft + EXCLUDED.soft,
                                          delay           = mail_bounce_reader_state.delay + EXCLUDED.delay,
                                          other_recipient = mail_bounce_reader_state.other_recipient +
                                                            EXCLUDED.other_recipient,
                                          duplicate       = mail_bounce_reader_state.duplicate + EXCLUDED.duplicate,
                                          no_failure      = mail_bounce_reader_state.no_failure + EXCLUDED.no_failure,
                                          unreadable      = mail_bounce_reader_state.unreadable + EXCLUDED.unreadable;

-- Every mailbox and mode the NDR reader has polled, without the delta link.
-- name: ListBounceReaderStates :many
SELECT mailbox,
       mode,
       last_polled_at,
       last_read_at,
       last_error,
       reports,
       not_dsn,
       unmatched,
       hard,
       soft,
       delay,
       other_recipient,
       duplicate,
       no_failure,
       unreadable
FROM mail_bounce_reader_state
ORDER BY mailbox, mode;

-- Since when the NDR reader has recorded every report (mode on) and until
-- when, over mailboxes, the ones it is set to read; an empty array (the reader
-- is off) takes every mailbox it recorded. A send does not say which mailbox
-- its reports come back to, so the mailbox that began last and the one read
-- longest ago decide. No row while any of them was never read to the end.
-- name: GetBounceReaderRecord :one
SELECT max(records_since)::timestamptz AS records_since,
       min(last_read_at)::timestamptz  AS last_read_at
FROM mail_bounce_reader_state
WHERE mode = 'on'
  AND (cardinality(sqlc.arg(mailboxes)::text[]) = 0 OR mailbox = ANY (sqlc.arg(mailboxes)::text[]))
HAVING count(*) > 0
   AND count(last_read_at) = CASE
                                 WHEN cardinality(sqlc.arg(mailboxes)::text[]) = 0 THEN count(*)
                                 ELSE cardinality(sqlc.arg(mailboxes)::text[]) END;

-- Of the e-mails sent in the last days days (still sent: a relay's refusal is
-- failed), how many a report later said did not reach their address (hard),
-- failed otherwise (soft) or were delayed. A row counts once in each.
-- name: BounceRate :one
SELECT count(*)                                                     AS sent,
       count(*) FILTER (WHERE EXISTS (SELECT 1
                                      FROM mail_bounces b
                                      WHERE b.queue_id = q.id
                                        AND b.kind = 'hard'
                                        AND b.recipient_matched)) AS hard,
       count(*) FILTER (WHERE EXISTS (SELECT 1
                                      FROM mail_bounces b
                                      WHERE b.queue_id = q.id
                                        AND b.kind = 'soft'
                                        AND b.recipient_matched)) AS soft,
       count(*) FILTER (WHERE EXISTS (SELECT 1
                                      FROM mail_bounces b
                                      WHERE b.queue_id = q.id
                                        AND b.kind = 'delay'
                                        AND b.recipient_matched)) AS delay
FROM mail_queue q
WHERE q.channel = 'email'
  AND q.status = 'sent'
  AND q.sent_at >= now() - make_interval(days => sqlc.arg(days)::int)
  AND NOT EXISTS (SELECT 1 FROM mail_tasks mt WHERE mt.id = q.task_id AND mt.test_send);

-- Removes a suppression: the address is mailed again. What it said is
-- returned for the removal's record, never the address.
-- name: DeleteSuppression :one
DELETE
FROM mail_suppressions
WHERE id = sqlc.arg(id)
RETURNING source, reason_code, count, first_seen;

-- name: InsertSuppressionRemoval :exec
INSERT INTO mail_suppression_removals (actor_sub, source, reason_code, count, first_seen)
VALUES (sqlc.arg(actor_sub)::text, sqlc.arg(source)::text, sqlc.arg(reason_code)::text, sqlc.arg(count)::int,
        sqlc.arg(first_seen)::timestamptz);

-- The unsubscribe record of the duyuru stream (ADR 0072; README, "Tek tık çıkış ucu").

-- The unsubscribed among a send's recipients (lower-cased addresses) in a
-- stream, and when they last left it: what queueing writes failed when the
-- send is in that stream.
-- name: GetUnsubscribedAddresses :many
SELECT address, created_at
FROM mail_unsubscribes
WHERE stream = sqlc.arg(stream)::text
  AND address = ANY (sqlc.arg(addresses)::text[]);

-- The e-mail rows among ids, claimed by claimed_by, whose address left the
-- duyuru stream, with their send's template's key and whether it is a system
-- template (mailer.LaneOf: account mail is never in the duyuru stream). A
-- record older than the row of an account that was asked about (a News send's, a
-- notification's, or one with preference_checked_at) is no reason: it was read as the row was
-- queued, and the row went past it because the person turned the category on
-- themselves since (commonMailRow.unsubscribed); any other was written failed
-- then. The preference check decides it again (preferenceCache.closed). One
-- written within a minute of that still counts: the queueing may have missed it.
-- name: GetUnsubscribedClaimedRows :many
SELECT q.id, t.key, coalesce(t.system, false)::boolean AS system, mt.purpose, coalesce(mt.test_send, false)::boolean AS test_send
FROM mail_queue q
         JOIN mail_unsubscribes u ON u.address = lower(btrim(q.recipient_email)) AND u.stream = 'duyuru'
         LEFT JOIN mail_tasks mt ON mt.id = q.task_id
         LEFT JOIN templates t ON t.id = mt.template_id
WHERE q.id = ANY (sqlc.arg(ids)::uuid[])
  AND q.channel = 'email'
  AND q.status = 'processing'
  AND q.claimed_by = sqlc.arg(claimed_by)::text
  AND (((q.source_ref IS NOT NULL OR mt.notification_id IS NOT NULL) AND q.recipient_sub IS NOT NULL OR q.preference_checked_at IS NOT NULL)
    AND u.created_at < q.created_at - interval '1 minute') IS NOT TRUE;

-- Writes failed the claimed rows whose address left the stream after they
-- were queued: skipped, never sent, nothing tried (attempts stays). Also the
-- rows a contact consent or a preference holds back, with their own reason
-- and class (failureClassOf).
-- name: SkipUnsubscribedClaimedRows :execrows
UPDATE mail_queue
SET status        = 'failed',
    error         = sqlc.arg(error)::text,
    failure_class = sqlc.arg(failure_class)::text
WHERE id = ANY (sqlc.arg(ids)::uuid[])
  AND status = 'processing'
  AND claimed_by = sqlc.arg(claimed_by)::text;

-- The claimed e-mail rows among ids whose send a contact consent may hold
-- back (internal/mailer/consent_gate.go): a duyuru send (a promotional one,
-- commercial_content_absent false, one to a Forms source's respondents, and
-- any other to an address without an account), or a send to an internal list
-- (one queued before purposes too). With the send's template (account mail is
-- held only when promotional or a Forms source's), purpose, category,
-- whether it is a test mail to its own sender, the own event statement (only
-- a list's or a Keycloak group's send, mail_list_id, may make it), whether it
-- is a News record's, and the recipient's account, when the row knows it. A
-- send without a purpose that goes to no list (queued before purposes) is not
-- read.
-- name: GetConsentGateClaimedRows :many
SELECT q.id,
       q.recipient_email,
       q.recipient_sub,
       q.priority,
       q.created_at,
       t.key,
       coalesce(t.system, false)::boolean AS system,
       mt.purpose,
       mt.category,
       (mt.purpose IS NOT DISTINCT FROM 'duyuru' AND mt.commercial_content_absent IS FALSE)::boolean AS promotional,
       (ml.id IS NOT NULL)::boolean AS to_list,
       (mt.form_source_id IS NOT NULL)::boolean AS to_form,
       (mt.own_event_statement IS TRUE AND mt.mail_list_id IS NOT NULL)::boolean AS own_event,
       (q.source_ref IS NOT NULL)::boolean AS news,
       mt.self_test,
       mt.test_send
FROM mail_queue q
         JOIN mail_tasks mt ON mt.id = q.task_id
         LEFT JOIN templates t ON t.id = mt.template_id
         LEFT JOIN mailing_lists ml ON ml.id = mt.mail_list_id
WHERE q.id = ANY (sqlc.arg(ids)::uuid[])
  AND q.channel = 'email'
  AND q.status = 'processing'
  AND q.claimed_by = sqlc.arg(claimed_by)::text
  AND (mt.purpose IS NOT DISTINCT FROM 'duyuru' OR ml.id IS NOT NULL);

-- The rows the bulk lane takes next, as GetConsentGateClaimedRows reads them:
-- core is asked about them together with the rows that wait for its answer
-- (internal/mailer/consent_gate.go). Those due within the minute an answer
-- lasts, in the order ProcessBulkQueueItems takes them; it takes none. A row due
-- only within that minute has its place here too, which a take before its time
-- does not give it: all that does is ask core about a row it need not yet.
-- name: GetConsentGateNextRows :many
SELECT q.id,
       q.recipient_email,
       q.recipient_sub,
       q.priority,
       q.created_at,
       t.key,
       coalesce(t.system, false)::boolean AS system,
       mt.purpose,
       mt.category,
       (mt.purpose IS NOT DISTINCT FROM 'duyuru' AND mt.commercial_content_absent IS FALSE)::boolean AS promotional,
       (ml.id IS NOT NULL)::boolean AS to_list,
       (mt.form_source_id IS NOT NULL)::boolean AS to_form,
       (mt.own_event_statement IS TRUE AND mt.mail_list_id IS NOT NULL)::boolean AS own_event,
       (q.source_ref IS NOT NULL)::boolean AS news,
       mt.self_test,
       mt.test_send
FROM (SELECT due.id,
             due.send_created_at,
             row_number() OVER (ORDER BY due.turn, due.send_created_at >= sqlc.arg(after)::timestamptz,
                 due.send_created_at DESC) AS place
      FROM (SELECT d.id,
                   mt.created_at AS send_created_at,
                   row_number() OVER (PARTITION BY mt.created_at
                       ORDER BY d.next_attempt_at, d.created_at, d.id) AS turn
            FROM mail_queue d
                     JOIN mail_tasks mt ON mt.id = d.task_id
            WHERE d.status = 'pending'
              AND d.priority <= 0
              AND d.next_attempt_at <= NOW() + INTERVAL '1 minute') due) next
         JOIN mail_queue q ON q.id = next.id
         JOIN mail_tasks mt ON mt.id = q.task_id
         LEFT JOIN templates t ON t.id = mt.template_id
         LEFT JOIN mailing_lists ml ON ml.id = mt.mail_list_id
WHERE next.place <= sqlc.arg(max_rows)::int
  AND q.channel = 'email'
  AND (mt.purpose IS NOT DISTINCT FROM 'duyuru' OR ml.id IS NOT NULL)
ORDER BY next.place;

-- Which of addresses the sends' mail goes, went or may have gone to, and whether
-- (mailed) it is the one that went or was let go: a mail that goes by an
-- account's announcement consent alone waits for the row of the address the
-- consent mails (internal/mailer/one_mail_a_person.go, consentedRows).
-- name: GetSendAddresses :many
SELECT DISTINCT task_id, recipient_email, (status = 'sent' OR person_sub IS NOT NULL)::boolean AS mailed
FROM mail_queue
WHERE task_id = ANY (sqlc.arg(task_ids)::uuid[])
  AND channel = 'email'
  AND lower(btrim(recipient_email)) = ANY (sqlc.arg(addresses)::text[])
  AND (status <> 'failed' OR person_sub IS NOT NULL);

-- The people the sends let a mail go to already, whatever became of it, and by
-- which row (internal/mailer/one_mail_a_person.go).
-- name: GetSendPeople :many
SELECT id, task_id, person_sub::uuid AS person_sub
FROM mail_queue
WHERE task_id = ANY (sqlc.arg(task_ids)::uuid[])
  AND person_sub = ANY (sqlc.arg(people)::uuid[]);

-- Writes on the claimed rows whose mail goes now who the person is: people[i]
-- is ids[i]'s.
-- name: SetClaimedRowsPerson :execrows
UPDATE mail_queue q
SET person_sub = p.person_sub
FROM (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(people)::uuid[]) AS person_sub) p
WHERE q.id = p.id
  AND q.status = 'processing'
  AND q.claimed_by = sqlc.arg(claimed_by)::text;

-- Puts claimed rows back to pending, nothing tried and nothing counted,
-- to be taken again delay_ms from now: their contact consent is not known
-- yet (internal/mailer/consent_gate.go).
-- name: DeferClaimedRows :execrows
UPDATE mail_queue
SET status          = 'pending',
    claimed_at      = NULL,
    claimed_by      = NULL,
    next_attempt_at = NOW() + (sqlc.arg(delay_ms)::int * INTERVAL '1 millisecond')
WHERE id = ANY (sqlc.arg(ids)::uuid[])
  AND status = 'processing'
  AND claimed_by = sqlc.arg(claimed_by)::text;

-- The bulk rows this process just took, as the bulk preference check reads
-- them (mailer, preference_gate.go): whether core gave a verdict about the
-- row when it was queued, whom to ask about again, the send's category, and
-- what picks the row's lane. A required notification type never carries a
-- link (POST /v1/notifications refuses one), so the safety net leaves it be.
-- name: GetPreferenceGateClaimedRows :many
SELECT q.id,
       q.recipient_email,
       q.recipient_sub,
       q.priority,
       q.created_at,
       q.preference_checked_at,
       (q.list_unsubscribe_url IS NOT NULL)::boolean AS has_link,
       (mt.notification_id IS NOT NULL)::boolean AS notification,
       nt.category AS notification_category,
       t.key,
       coalesce(t.system, false)::boolean AS system,
       mt.purpose,
       mt.category,
       mt.self_test,
       mt.test_send,
       (nt.required IS TRUE)::boolean AS required_notification
FROM mail_queue q
         JOIN mail_tasks mt ON mt.id = q.task_id
         LEFT JOIN templates t ON t.id = mt.template_id
         LEFT JOIN notifications n ON n.id = mt.notification_id
         LEFT JOIN notification_types nt ON nt.key = n.type
WHERE q.id = ANY (sqlc.arg(ids)::uuid[])
  AND q.channel = 'email'
  AND q.status = 'processing'
  AND q.claimed_by = sqlc.arg(claimed_by)::text;

-- The rows the bulk lane takes next, as GetPreferenceGateClaimedRows reads
-- them (GetConsentGateNextRows).
-- name: GetPreferenceGateNextRows :many
SELECT q.id,
       q.recipient_email,
       q.recipient_sub,
       q.priority,
       q.created_at,
       q.preference_checked_at,
       (q.list_unsubscribe_url IS NOT NULL)::boolean AS has_link,
       (mt.notification_id IS NOT NULL)::boolean AS notification,
       nt.category AS notification_category,
       t.key,
       coalesce(t.system, false)::boolean AS system,
       mt.purpose,
       mt.category,
       mt.self_test,
       mt.test_send,
       (nt.required IS TRUE)::boolean AS required_notification
FROM (SELECT due.id,
             due.send_created_at,
             row_number() OVER (ORDER BY due.turn, due.send_created_at >= sqlc.arg(after)::timestamptz,
                 due.send_created_at DESC) AS place
      FROM (SELECT d.id,
                   mt.created_at AS send_created_at,
                   row_number() OVER (PARTITION BY mt.created_at
                       ORDER BY d.next_attempt_at, d.created_at, d.id) AS turn
            FROM mail_queue d
                     JOIN mail_tasks mt ON mt.id = d.task_id
            WHERE d.status = 'pending'
              AND d.priority <= 0
              AND d.next_attempt_at <= NOW() + INTERVAL '1 minute') due) next
         JOIN mail_queue q ON q.id = next.id
         JOIN mail_tasks mt ON mt.id = q.task_id
         LEFT JOIN templates t ON t.id = mt.template_id
         LEFT JOIN notifications n ON n.id = mt.notification_id
         LEFT JOIN notification_types nt ON nt.key = n.type
WHERE next.place <= sqlc.arg(max_rows)::int
  AND q.channel = 'email'
ORDER BY next.place;

-- name: SetClaimedRowsPreferenceCheckedAt :execrows
UPDATE mail_queue
SET preference_checked_at = sqlc.arg(at)::timestamptz
WHERE id = ANY (sqlc.arg(ids)::uuid[])
  AND status = 'processing'
  AND claimed_by = sqlc.arg(claimed_by)::text;

-- Gives claimed rows the link their mail is sent with: a promotional mail's
-- is the grant's withdraw link, which ends the promotional consent.
-- name: SetClaimedRowsUnsubscribeURL :execrows
-- links[i] is ids[i]'s.
UPDATE mail_queue q
SET list_unsubscribe_url = (sqlc.arg(links)::text[])[array_position(sqlc.arg(ids)::uuid[], q.id)]
WHERE q.id = ANY (sqlc.arg(ids)::uuid[])
  AND q.status = 'processing'
  AND q.claimed_by = sqlc.arg(claimed_by)::text;

-- The address's unsubscribe from a stream, if it has one.
-- name: GetUnsubscribe :one
SELECT id, address, stream, source, created_at
FROM mail_unsubscribes
WHERE address = sqlc.arg(address)::text
  AND stream = sqlc.arg(stream)::text;

-- Records an unsubscribe; an address already out of the stream keeps its
-- record, with the time of this one: the person's last word is compared with it
-- (GetUnsubscribedAddresses).
-- name: InsertUnsubscribe :exec
INSERT INTO mail_unsubscribes (address, stream, source)
VALUES (sqlc.arg(address)::text, sqlc.arg(stream)::text, sqlc.arg(source)::text)
ON CONFLICT (address, stream) DO UPDATE SET created_at = now(), source = EXCLUDED.source;

-- Removes the address's unsubscribe from a stream: the person resubscribed.
-- What it said is returned for the reactivation's record, never the address.
-- name: DeleteUnsubscribeOf :one
DELETE
FROM mail_unsubscribes
WHERE address = sqlc.arg(address)::text
  AND stream = sqlc.arg(stream)::text
RETURNING stream, source, created_at;

-- The unsubscribe the operator API names by id, locked until it is removed.
-- name: LockUnsubscribe :one
SELECT id, address, stream, source, created_at
FROM mail_unsubscribes
WHERE id = sqlc.arg(id)
    FOR UPDATE;

-- name: DeleteUnsubscribe :execrows
DELETE
FROM mail_unsubscribes
WHERE id = sqlc.arg(id);

-- name: UnsubscribeExists :one
SELECT EXISTS (SELECT 1 FROM mail_unsubscribes WHERE id = sqlc.arg(id))::boolean AS found;

-- name: InsertUnsubscribeReactivation :exec
INSERT INTO mail_unsubscribe_reactivations (actor, actor_sub, reason, stream, source, unsubscribed_at)
VALUES (sqlc.arg(actor)::text, sqlc.narg(actor_sub)::text, sqlc.narg(reason)::text, sqlc.arg(stream)::text,
        sqlc.arg(source)::text, sqlc.arg(unsubscribed_at)::timestamptz);

-- The reactivations, newest first.
-- name: ListUnsubscribeReactivations :many
SELECT id, reactivated_at, actor, actor_sub, reason, stream, source, unsubscribed_at
FROM mail_unsubscribe_reactivations
ORDER BY reactivated_at DESC, id DESC
LIMIT sqlc.arg(row_limit)::int OFFSET sqlc.arg(row_offset)::int;

-- name: CountUnsubscribeReactivations :one
SELECT count(*)
FROM mail_unsubscribe_reactivations;

-- The suppression list and the unsubscribe record as one list, most recent
-- first: reason bounce (mail_suppressions, every stream) or unsubscribed
-- (mail_unsubscribes, its stream). reason, when given, keeps one of them;
-- search keeps the addresses that contain it, case-insensitively.
-- name: ListSuppressionEntries :many
SELECT e.id, e.address, e.reason, e.stream, e.recipient_sub, e.source, e.reason_code, e.first_seen, e.last_seen,
       e.count, e.last_queue_id, e.exempt_flagged_at
FROM (SELECT s.id, s.address, 'bounce'::text AS reason, 'all'::text AS stream, s.recipient_sub, s.source,
             s.reason_code, s.first_seen, s.last_seen, s.count, s.last_queue_id, s.exempt_flagged_at
      FROM mail_suppressions s
      WHERE sqlc.narg(reason)::text IS NULL OR sqlc.narg(reason)::text = 'bounce'
      UNION ALL
      SELECT u.id, u.address, 'unsubscribed'::text, u.stream, NULL::uuid, u.source, ''::text, u.created_at,
             u.created_at, 1, NULL::uuid, NULL::timestamptz
      FROM mail_unsubscribes u
      WHERE sqlc.narg(reason)::text IS NULL OR sqlc.narg(reason)::text = 'unsubscribed') e
WHERE sqlc.narg(search)::text IS NULL
   OR strpos(e.address, lower(sqlc.narg(search)::text)) > 0
ORDER BY e.last_seen DESC, e.address, e.reason
LIMIT sqlc.arg(row_limit)::int OFFSET sqlc.arg(row_offset)::int;

-- One page of the suppression list for its CSV file (GET /suppressions.csv):
-- ListSuppressionEntries' rows and filters, after the id after, by id (the two
-- records' ids never collide), so a page never repeats or skips one while the
-- list changes.
-- name: ListSuppressionEntriesCSV :many
SELECT e.id, e.address, e.reason, e.source, e.reason_code, e.first_seen, e.last_seen, e.count
FROM (SELECT s.id, s.address, 'bounce'::text AS reason, s.source, s.reason_code, s.first_seen, s.last_seen, s.count
      FROM mail_suppressions s
      WHERE sqlc.narg(reason)::text IS NULL OR sqlc.narg(reason)::text = 'bounce'
      UNION ALL
      SELECT u.id, u.address, 'unsubscribed'::text, u.source, ''::text, u.created_at, u.created_at, 1
      FROM mail_unsubscribes u
      WHERE sqlc.narg(reason)::text IS NULL OR sqlc.narg(reason)::text = 'unsubscribed') e
WHERE e.id > sqlc.arg(after)::uuid
  AND (sqlc.narg(search)::text IS NULL OR strpos(e.address, lower(sqlc.narg(search)::text)) > 0)
ORDER BY e.id
LIMIT sqlc.arg(row_limit)::int;

-- name: CountSuppressionEntries :one
SELECT ((SELECT count(*)
        FROM mail_suppressions s
        WHERE (sqlc.narg(reason)::text IS NULL OR sqlc.narg(reason)::text = 'bounce')
          AND (sqlc.narg(search)::text IS NULL OR strpos(s.address, lower(sqlc.narg(search)::text)) > 0))
           + (SELECT count(*)
              FROM mail_unsubscribes u
              WHERE (sqlc.narg(reason)::text IS NULL OR sqlc.narg(reason)::text = 'unsubscribed')
                AND (sqlc.narg(search)::text IS NULL OR strpos(u.address, lower(sqlc.narg(search)::text)) > 0)))::bigint
           AS total;

-- The addresses that had threshold or more soft bounces in the last days
-- (ADR 0073): a soft bounce
-- never suppresses, so these are not on the list; the panel marks them. A
-- mail counts once however many reports it had; only reports that named the
-- row's own address count, of rows that still hold one (Account erasure
-- clears it). An address already suppressed is left out: it is on the
-- suppression list already, where account mail, still sent to it, is flagged
-- (ADR 0073).
-- Of the last bounce its codes only, never text.
-- name: ListSoftBounceAddresses :many
WITH soft AS (SELECT lower(btrim(q.recipient_email)) AS address, b.id, b.queue_id, b.received_at,
                     b.status, b.smtp_code, b.exo_as_code
              FROM mail_bounces b
                       JOIN mail_queue q ON q.id = b.queue_id
              WHERE b.kind = 'soft'
                AND b.recipient_matched
                AND q.channel = 'email'
                AND btrim(q.recipient_email) <> ''
                AND b.received_at >= now() - make_interval(days => sqlc.arg(days)::int)),
     addresses AS (SELECT s.address, count(DISTINCT s.queue_id)::int AS mails, max(s.received_at)::timestamptz AS last_bounced_at
                   FROM soft s
                   WHERE NOT EXISTS (SELECT 1 FROM mail_suppressions m WHERE m.address = s.address)
                     AND (sqlc.narg(search)::text IS NULL OR strpos(s.address, lower(sqlc.narg(search)::text)) > 0)
                   GROUP BY s.address
                   HAVING count(DISTINCT s.queue_id) >= sqlc.arg(threshold)::int)
SELECT a.address, a.mails, a.last_bounced_at, l.status AS last_status, l.smtp_code AS last_smtp_code,
       l.exo_as_code AS last_exo_as_code
FROM addresses a
         CROSS JOIN LATERAL (SELECT s.status, s.smtp_code, s.exo_as_code
                             FROM soft s
                             WHERE s.address = a.address
                             ORDER BY s.received_at DESC, s.id DESC
                             LIMIT 1) l
ORDER BY a.last_bounced_at DESC, a.address
LIMIT sqlc.arg(row_limit)::int OFFSET sqlc.arg(row_offset)::int;

-- name: CountSoftBounceAddresses :one
SELECT count(*)::bigint AS total
FROM (SELECT lower(btrim(q.recipient_email)) AS address
      FROM mail_bounces b
               JOIN mail_queue q ON q.id = b.queue_id
      WHERE b.kind = 'soft'
        AND b.recipient_matched
        AND q.channel = 'email'
        AND btrim(q.recipient_email) <> ''
        AND b.received_at >= now() - make_interval(days => sqlc.arg(days)::int)
        AND NOT EXISTS (SELECT 1 FROM mail_suppressions m WHERE m.address = lower(btrim(q.recipient_email)))
        AND (sqlc.narg(search)::text IS NULL OR strpos(skynotify_search_fold(btrim(q.recipient_email)), skynotify_search_fold(sqlc.narg(search)::text)) > 0)
      GROUP BY 1
      HAVING count(DISTINCT b.queue_id) >= sqlc.arg(threshold)::int) a;

-- name: GetSuppressionID :one
SELECT id
FROM mail_suppressions
WHERE id = sqlc.arg(id);

-- A News send's source (POST /v1/news_sends):
-- written in the transaction that queues the send, after its rows; a scheduled
-- one's when it is scheduled, without its numbers.
-- name: SetMailTaskNewsSource :exec
UPDATE mail_tasks
SET source_kind     = 'news',
    source_ref      = sqlc.arg(source_ref)::text,
    source_version  = sqlc.arg(source_version)::int,
    source_snapshot = sqlc.arg(source_snapshot)::jsonb,
    source_audience = sqlc.arg(source_audience)::text,
    source_counts   = sqlc.narg(source_counts)::jsonb
WHERE id = sqlc.arg(id);

-- A scheduled News send's numbers, when it fires.
-- name: SetMailTaskNewsCounts :exec
UPDATE mail_tasks
SET source_counts = sqlc.arg(source_counts)::jsonb
WHERE id = sqlc.arg(id);

-- Holds a News record's sends back from each other until the transaction
-- ends: the send that checks who already got the record's mail and queues
-- the rest is the only one doing so (idx_mail_queue_news_once is the net).
-- name: LockNewsSource :exec
SELECT pg_advisory_xact_lock(hashtextextended('skynotify news ' || sqlc.arg(source_ref)::text, 0));

-- The send of a News record to an audience that holds a new one back, if
-- there is one: a send not cancelled (scheduled, open or done; one that could
-- not go out holds nothing back), else a cancelled one
-- whose rows are still queued or being sent (a cancel leaves the rows being
-- sent to finish; a retry or an expired lease puts one back for the reaper
-- to cancel). A cancelled send whose rows are all done holds nothing back:
-- its cancelled rows carry no source_ref, so the record goes again to who
-- never got it, and only to them.
-- name: GetNewsSendByAudience :one
SELECT mt.id,
       (mt.cancelled_at IS NOT NULL)::boolean AS cancelled,
       (COALESCE(mt.schedule_state, '') IN ('scheduled', 'firing'))::boolean AS waiting
FROM mail_tasks mt
WHERE mt.source_ref = sqlc.arg(source_ref)::text
  AND mt.source_audience = sqlc.arg(source_audience)::text
  AND mt.schedule_state IS DISTINCT FROM 'fire_failed'
  AND (mt.cancelled_at IS NULL
    OR EXISTS (SELECT 1
               FROM mail_queue q
               WHERE q.task_id = mt.id
                 AND q.status IN ('pending', 'processing')))
ORDER BY (mt.cancelled_at IS NULL) DESC, mt.created_at DESC
LIMIT 1;

-- The mailboxes a row of a News record was queued to go to, lower-cased:
-- every send of the record leaves them out ("zaten aldı"). A row written
-- failed at queueing, or cancelled, has no source_ref: not among them; nor are
-- the rows ReleaseNewsFailedRows takes it from.
-- name: ListNewsSourceAddresses :many
SELECT DISTINCT lower(q.recipient_email)::text AS address
FROM mail_queue q
         JOIN mail_tasks mt ON mt.id = q.task_id
WHERE q.source_ref = sqlc.arg(source_ref)::text
  AND NOT (q.status = 'failed'
    AND COALESCE(q.failure_class, mail_failure_class(q.error)) = 'transient'
    AND NOT starts_with(COALESCE(q.error, ''), sqlc.arg(maybe_sent_prefix)::text)
    AND (q.manual_retries = 0 OR (q.manual_retries = 1
        AND COALESCE(q.last_failure, 'uncertain:') NOT LIKE 'uncertain:%'
        AND NOT starts_with(COALESCE(q.last_failure, ''), sqlc.arg(maybe_sent_prefix)::text)))
    AND (mt.cancelled_at IS NOT NULL
        OR COALESCE(mt.fired_at, mt.created_at) < now() - make_interval(days => sqlc.arg(retry_window_days)::int)));

-- Takes its source_ref from every row of a News record that failed for a
-- while (transient) and that no retry can put back any more: its send was
-- cancelled, or queued more than retry_window_days ago. The relay, Graph or
-- core said no for now, or was not reached, so its recipient is missing the
-- record as a cancelled row's is (CancelPendingRows). A row whose failure may
-- hide a mail that went out keeps it: maybe_sent_prefix
-- (mailer.SendFailedPrefix), an answer that never came; and so does a row put
-- back by hand whose earlier failure is one of those, uncertain or not known.
-- Run under LockNewsSource before the record is queued again;
-- RequeueFailedRows leaves a row it was taken from, so a retry that read the
-- window just before it closed mails nobody twice.
-- name: ReleaseNewsFailedRows :execrows
UPDATE mail_queue q
SET source_ref = NULL
FROM mail_tasks mt
WHERE mt.id = q.task_id
  AND q.source_ref = sqlc.arg(source_ref)::text
  AND q.status = 'failed'
  AND COALESCE(q.failure_class, mail_failure_class(q.error)) = 'transient'
  AND NOT starts_with(COALESCE(q.error, ''), sqlc.arg(maybe_sent_prefix)::text)
  AND (q.manual_retries = 0 OR (q.manual_retries = 1
      AND COALESCE(q.last_failure, 'uncertain:') NOT LIKE 'uncertain:%'
      AND NOT starts_with(COALESCE(q.last_failure, ''), sqlc.arg(maybe_sent_prefix)::text)))
  AND (mt.cancelled_at IS NOT NULL
    OR COALESCE(mt.fired_at, mt.created_at) < now() - make_interval(days => sqlc.arg(retry_window_days)::int));

-- The accounts a row of a News record went, may have gone or is still to go
-- to: who changed their address since gets the record no second time. An
-- account whose only row never went and never will (refused for good, its
-- address suppressed, a preference), or went and came back for good (a hard
-- bounce matched to it), is not among them: the mail never reached the old
-- address, and the new one has had none. owners[i] is the account addresses[i]
-- has become since a row without an account went there
-- (ListNewsAddressesWithoutAccount): that row is the account's.
-- name: ListNewsSourcePeople :many
SELECT DISTINCT p.recipient_sub
FROM (SELECT COALESCE(q.recipient_sub,
                      (sqlc.arg(owners)::uuid[])[array_position(sqlc.arg(addresses)::text[], lower(btrim(q.recipient_email)))])::uuid AS recipient_sub
      FROM mail_queue q
      WHERE q.source_ref = sqlc.arg(source_ref)::text
        AND NOT (q.status = 'failed' AND q.manual_retries = 0
          AND COALESCE(q.failure_class, mail_failure_class(q.error)) IN ('permanent', 'suppressed', 'preference'))
        AND NOT (q.status IN ('sent', 'failed')
          AND EXISTS (SELECT 1 FROM mail_bounces b WHERE b.queue_id = q.id AND b.kind = 'hard' AND b.recipient_matched))) p
WHERE p.recipient_sub IS NOT NULL;

-- The mailboxes the News record of source_ref has a row to as those of members
-- who had no account (their rows name none), for core to say whose they are now.
-- Whether the record counts as received there is ListNewsSourcePeople's to say,
-- once ReleaseNewsFailedRows ran.
-- name: ListNewsAddressesWithoutAccount :many
SELECT DISTINCT lower(btrim(q.recipient_email))::text AS address
FROM mail_queue q
WHERE q.source_ref = sqlc.arg(source_ref)::text
  AND q.recipient_sub IS NULL
ORDER BY 1;

-- When the announcements were last closed to an account: the latest record of
-- any of its verified addresses, whatever mail it was closed from. No row: they
-- are open.
-- name: GetNewsAddressClosure :one
SELECT u.created_at
FROM mail_unsubscribes u
WHERE u.stream = 'duyuru'
  AND u.address = ANY (sqlc.arg(addresses)::text[])
ORDER BY u.created_at DESC
LIMIT 1;

-- The addresses closed to the duyuru stream, and when: each closes it to
-- whoever's it is now (unsubscribe.PeopleWhoClosed).
-- name: ListClosedAddresses :many
SELECT u.address, u.created_at
FROM mail_unsubscribes u
WHERE u.stream = 'duyuru'
ORDER BY u.address;

-- The News send whose missing recipients are asked for (POST
-- /v1/news_sends/{id}/resend-missing): what it was made of, whether its
-- content is still kept, and whether it, or any of its rows, is still to go out.
-- name: GetNewsResendSource :one
SELECT mt.id,
       mt.body_variables,
       mt.source_ref,
       mt.source_version,
       mt.source_snapshot,
       mt.source_audience,
       mt.source_counts,
       mt.tracking_requested,
       mt.category,
       mt.channels,
       mt.inbox,
       (mt.content_cleared_at IS NOT NULL OR mt.content_masked_at IS NOT NULL)::boolean AS content_gone,
       (COALESCE(mt.schedule_state, '') IN ('scheduled', 'firing')
           OR EXISTS (SELECT 1
                      FROM mail_queue q
                      WHERE q.task_id = mt.id
                        AND q.status IN ('pending', 'processing')))::boolean             AS open
FROM mail_tasks mt
WHERE mt.id = sqlc.arg(id);

-- The extra send of a News record to an audience (source_audience
-- <audience>#ek-<n>) with rows still to go out, if there is one: a second
-- extra waits for it.
-- name: GetOpenNewsResend :one
SELECT mt.id
FROM mail_tasks mt
WHERE mt.source_ref = sqlc.arg(source_ref)::text
  AND starts_with(mt.source_audience, sqlc.arg(source_audience)::text || '#ek-')
  AND EXISTS (SELECT 1
              FROM mail_queue q
              WHERE q.task_id = mt.id
                AND q.status IN ('pending', 'processing'))
ORDER BY mt.created_at DESC
LIMIT 1;

-- The number of the last extra send of a News record to an audience,
-- cancelled ones included; 0 when there is none. Read under LockNewsSource.
-- name: LastNewsResendNumber :one
SELECT COALESCE(max(substring(mt.source_audience, '#ek-([0-9]+)$')::int), 0)::int AS last
FROM mail_tasks mt
WHERE mt.source_ref = sqlc.arg(source_ref)::text
  AND starts_with(mt.source_audience, sqlc.arg(source_audience)::text || '#ek-');

-- A person's test mails of a template in the last minute: a News send's
-- test (POST /v1/news_sends/test) is a send of club.news to its sender
-- without a source, at most 3 a minute.
-- name: CountRecentNewsTests :one
SELECT count(*)::int FROM mail_tasks
WHERE sent_by = sqlc.arg(sent_by)::text AND template_id = sqlc.arg(template_id)::uuid AND source_ref IS NULL
  AND created_at > now() - interval '1 minute';

-- A service's Mail attachment (ADR 0082; migration 20261122150000) on each
-- queue row of the send still to go out by e-mail: a single mail has one, a
-- notification to one person one at most. A row already failed at queueing
-- (a reserved or suppressed address, preference) gets none. Returns how many
-- rows got it, in the transaction that queued the send.
-- name: InsertMailAttachment :execrows
INSERT INTO mail_attachments (queue_id, position, filename, content_type, size_bytes, content)
SELECT q.id,
       sqlc.arg(position)::smallint,
       sqlc.arg(filename)::text,
       sqlc.arg(content_type)::text,
       octet_length(sqlc.arg(content)::bytea),
       sqlc.arg(content)::bytea
FROM mail_queue q
WHERE q.task_id = sqlc.arg(task_id)::uuid
  AND q.channel = 'email'
  AND COALESCE(q.status, 'pending') = 'pending';

-- A queue row's attachments as its mail carries them, in order; content is
-- null when it was emptied (a row sent again after its outcome).
-- name: ListMailAttachmentsToSend :many
SELECT position, filename, content_type, size_bytes, content
FROM mail_attachments
WHERE queue_id = sqlc.arg(queue_id)::uuid
ORDER BY position;

-- The attachments of the given queue rows as a send's report shows them:
-- name, type and size, never the file.
-- name: ListMailAttachmentInfo :many
SELECT queue_id, position, filename, content_type, size_bytes
FROM mail_attachments
WHERE queue_id = ANY (sqlc.arg(queue_ids)::uuid[])
ORDER BY queue_id, position;

-- Deletes up to batch_size attachment records of sends whose content the
-- sweep has emptied: their name, type and size go with the rest of the mail
-- (the files went when each row was sent).
-- name: DeleteClearedMailAttachments :execrows
DELETE
FROM mail_attachments
WHERE (queue_id, position) IN (SELECT a.queue_id, a.position
                               FROM mail_attachments a
                                        JOIN mail_queue q ON q.id = a.queue_id
                                        JOIN mail_tasks mt ON mt.id = q.task_id
                               WHERE mt.content_cleared_at IS NOT NULL
                               LIMIT sqlc.arg(batch_size)::int FOR UPDATE OF a SKIP LOCKED);

-- A person's mail history (GET /recipients/history): every queue row to the
-- address, compared whole and case-insensitively, newest first with the row
-- id breaking ties, down idx_mail_queue_recipient_address. Each row with its
-- send, its delivery (skipped: not sent on purpose, as mail_task_status()
-- reads it; undelivered as GetMailQueueItemsByTaskId does) and its openings and clicks within the recipient's 90-day window
-- (tracking.EventRetentionDays), as ListTrackingRecipients counts them:
-- clicks only on the mail's own links (role content); clicks_known is false
-- for a send with links none of which has a role. content_gone: the send's content was emptied (retention, a sensitive send
-- not kept) or the row's own body was (account erasure of what named
-- someone). No tracking token, unsubscribe link or body is selected.
-- name: ListRecipientHistory :many
SELECT q.id,
       q.task_id,
       q.recipient_email,
       q.recipient_full_name,
       q.recipient_sub,
       q.status,
       q.error,
       q.attempts,
       q.created_at,
       q.sent_at,
       q.subject,
       q.suppressed_but_sent,
       (q.status = 'failed'
           AND (COALESCE(q.error, '') LIKE 'reserved\_domain:%'
               OR COALESCE(q.error, '') LIKE 'suppressed:%'
               OR COALESCE(q.error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous',
                                            'cancelled')))::boolean AS skipped,
       EXISTS (SELECT 1
               FROM mail_bounces b
               WHERE b.queue_id = q.id
                 AND b.action = 'failed'
                 AND b.recipient_matched)::boolean               AS undelivered,
       (q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL)::boolean AS tracked,
       q.tracking_skip_reason,
       ev.first_open_at,
       ev.first_likely_human_open_at,
       ev.open_count,
       ev.click_count,
       (NOT EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = q.task_id)
           OR EXISTS (SELECT 1 FROM mail_task_links l WHERE l.task_id = q.task_id AND l.role IS NOT NULL))::boolean AS clicks_known,
       ev.last_clicked_at,
       (mt.content_cleared_at IS NOT NULL OR (q.body = '' AND q.body_html IS NULL))::boolean AS content_gone,
       mt.created_at                                             AS send_created_at,
       mt.sent_by,
       mail_task_kind(mt.id)                                     AS kind,
       mt.purpose,
       mt.category,
       mt.template_id,
       t.name                                                    AS template_name,
       t.key                                                     AS template_key,
       mt.mail_list_id,
       ml.name                                                   AS mail_list_name
FROM mail_queue q
         JOIN mail_tasks mt ON mt.id = q.task_id
         LEFT JOIN templates t ON t.id = mt.template_id
         LEFT JOIN mailing_lists ml ON ml.id = mt.mail_list_id
         CROSS JOIN LATERAL (SELECT min(e.occurred_at) FILTER (WHERE e.kind = 'open') AS first_open_at,
                                    min(e.occurred_at) FILTER (WHERE NOT e.automated_likely) AS first_likely_human_open_at,
                                    count(e.id) FILTER (WHERE e.kind = 'open')::int AS open_count,
                                    count(e.id) FILTER (WHERE e.kind = 'click' AND l.role = 'content')::int AS click_count,
                                    max(e.occurred_at) FILTER (WHERE e.kind = 'click' AND l.role = 'content') AS last_clicked_at
                             FROM mail_tracking_events e
                                      LEFT JOIN mail_task_links l ON l.id = e.link_id
                             WHERE e.queue_id = q.id
                               AND q.sent_at > now() - interval '90 days') ev
WHERE lower(q.recipient_email) = lower(sqlc.arg(email)::text)
  AND NOT mt.test_send
ORDER BY q.created_at DESC, q.id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- How many queue rows went to the address (X-Total-Count).
-- name: CountRecipientHistory :one
SELECT count(*)
FROM mail_queue q
         JOIN mail_tasks mt ON mt.id = q.task_id
WHERE lower(q.recipient_email) = lower(sqlc.arg(email)::text)
  AND NOT mt.test_send;

-- Records that someone read an address's mail history, before it is answered:
-- the address as the SHA-256 of it trimmed and lower-cased, as account
-- erasure hashes the person's addresses to find these records.
-- name: RecordRecipientHistoryView :exec
INSERT INTO recipient_history_views (address_sha256, actor_sub, actor_name, results)
VALUES (encode(sha256(convert_to(lower(btrim(sqlc.arg(email)::text)), 'UTF8')), 'hex'), sqlc.narg(actor_sub)::text,
        sqlc.narg(actor_name)::text, sqlc.arg(results)::int);

-- Deletes up to batch_size records of who read a history, older than
-- retention_days (SENT_CONTENT_VIEWS_RETENTION_DAYS).
-- name: DeleteOldRecipientHistoryViews :execrows
DELETE
FROM recipient_history_views
WHERE id IN (SELECT v.id
             FROM recipient_history_views v
             WHERE v.created_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
             ORDER BY v.created_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- One recipient's mail as its page shows it (Posta takibi; GET
-- /mail_tasks/{id}/queue/{itemId}): the queue row with its delivery, as
-- GetMailQueueItemsByTaskId and ListRecipientHistory read it (failure_class,
-- skipped, undelivered, undelivered_reason), whether it was tracked, and what decides how its
-- content is shown, as GetMailQueueItemContent reads it. body_gone: the row's
-- own mail holds nothing (Account erasure emptied it, or it never rendered).
-- No tracking token, unsubscribe link or body is selected.
-- name: GetMailQueueItemDetail :one
SELECT q.id,
       q.task_id,
       q.recipient_full_name,
       q.recipient_email,
       q.recipient_sub,
       q.status,
       q.error,
       q.last_failure,
       q.attempts,
       q.next_attempt_at,
       q.manual_retries,
       q.created_at,
       q.claimed_at,
       q.sent_at,
       q.suppressed_but_sent,
       (CASE
            WHEN q.status = 'failed' THEN COALESCE(q.failure_class, mail_failure_class(q.error))
            ELSE '' END)::text                                  AS failure_class,
       (q.status = 'failed'
           AND (COALESCE(q.error, '') LIKE 'reserved\_domain:%'
               OR COALESCE(q.error, '') LIKE 'suppressed:%'
               OR COALESCE(q.error, '') IN ('preference: opted_out', 'preference: inactive', 'preference: ambiguous',
                                            'cancelled')))::boolean AS skipped,
       EXISTS (SELECT 1
               FROM mail_bounces b
               WHERE b.queue_id = q.id
                 AND b.action = 'failed'
                 AND b.recipient_matched)::boolean               AS undelivered,
       COALESCE((SELECT concat_ws(' ', b.kind, b.status)
                 FROM mail_bounces b
                 WHERE b.queue_id = q.id
                   AND b.action = 'failed'
                   AND b.recipient_matched
                 ORDER BY (b.kind = 'hard') DESC, b.received_at DESC, b.id DESC
                 LIMIT 1), '')::text AS undelivered_reason,
       (q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL)::boolean AS tracked,
       q.tracking_skip_reason,
       (q.subject = '' AND q.body = '' AND COALESCE(q.body_html, '') = '')::boolean AS body_gone,
       mail_task_content_since(mt.schedule_state, mt.created_at, mt.scheduled_at, mt.fired_at, mt.cancelled_at)::timestamptz AS task_content_since,
       mt.content_cleared_at,
       mt.content_masked_at,
       mail_task_content_sensitive(mt.id)::boolean               AS content_sensitive,
       mt.cancelled_at
FROM mail_queue q
         JOIN mail_tasks mt ON mt.id = q.task_id
WHERE q.task_id = sqlc.arg(task_id)
  AND q.id = sqlc.arg(id);

-- What delivery reports and the relay's refusals said about one queue row,
-- oldest first: kind, codes and whether the report named the row's own
-- address. Kept a year (DeleteOldMailBounces).
-- name: ListMailQueueItemBounces :many
SELECT id, source, kind, action, status, smtp_code, recipient_matched, received_at
FROM mail_bounces
WHERE queue_id = sqlc.arg(queue_id)
ORDER BY received_at, id;

-- The suppression one queue row's failure last recorded: the address's
-- suppression whose last report was this row's (last_queue_id). A suppression
-- a later mail's failure recorded again names that mail instead; one an
-- operator or Account erasure removed is gone.
-- name: ListMailQueueItemSuppressions :many
SELECT source, reason_code, first_seen, last_seen
FROM mail_suppressions
WHERE last_queue_id = sqlc.arg(queue_id);

-- One queue row's openings and clicks, oldest first, down
-- idx_mail_tracking_events_queue. The link a click was on is read with
-- ListTrackingLinks.
-- name: ListMailQueueItemTrackingEvents :many
SELECT id, kind, link_id, occurred_at, source_class, automated_likely
FROM mail_tracking_events
WHERE queue_id = sqlc.arg(queue_id)
ORDER BY occurred_at, id;

-- Who opened one recipient's mail of a sensitive send, oldest first, down
-- idx_sent_content_views_task.
-- name: ListQueueItemContentViews :many
SELECT id, actor_sub, actor_name, masked_by, created_at
FROM sent_content_views
WHERE task_id = sqlc.arg(task_id)
  AND queue_item_id = sqlc.arg(queue_item_id)
ORDER BY created_at, id;

-- The send a queue row belongs to (GET /mail_queue/{itemId}): what a
-- Message-ID <row id@SMTP_FQDN> is looked up by.
-- name: FindMailQueueItem :one
SELECT q.id, q.task_id
FROM mail_queue q
WHERE q.id = sqlc.arg(id)
  AND NOT EXISTS (SELECT 1 FROM mail_tasks mt WHERE mt.id = q.task_id AND mt.test_send);

-- Who downloads a CSV file, written before its first byte is sent
-- (csv_downloads). row_count is how many rows it has to hold.
-- name: RecordCSVDownload :exec
INSERT INTO csv_downloads (kind, task_id, filters, row_count, actor_sub, actor_name)
VALUES (sqlc.arg(kind), sqlc.narg(task_id), sqlc.arg(filters), sqlc.arg(row_count), sqlc.narg(actor_sub), sqlc.narg(actor_name));

-- Who downloaded a CSV file, newest first (idx_csv_downloads_created).
-- name: ListCSVDownloads :many
SELECT id, kind, task_id, filters, row_count, actor_sub, actor_name, created_at
FROM csv_downloads
WHERE (sqlc.narg(kind)::text IS NULL OR kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(task_id)::uuid IS NULL OR task_id = sqlc.narg(task_id)::uuid)
  AND (sqlc.narg(created_from)::timestamptz IS NULL OR created_at >= sqlc.narg(created_from)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR created_at < sqlc.narg(created_before)::timestamptz)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountCSVDownloads :one
SELECT count(*)
FROM csv_downloads
WHERE (sqlc.narg(kind)::text IS NULL OR kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(task_id)::uuid IS NULL OR task_id = sqlc.narg(task_id)::uuid)
  AND (sqlc.narg(created_from)::timestamptz IS NULL OR created_at >= sqlc.narg(created_from)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR created_at < sqlc.narg(created_before)::timestamptz);

-- Deletes up to batch_size of the oldest records of CSV downloads that are
-- older than retention_days (SENT_CONTENT_VIEWS_RETENTION_DAYS).
-- name: DeleteOldCSVDownloads :execrows
DELETE
FROM csv_downloads
WHERE id IN (SELECT d.id
             FROM csv_downloads d
             WHERE d.created_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
             ORDER BY d.created_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- One person's test mails one at a time: the lock lasts as long as the
-- transaction, so the hourly count below holds in every process.
-- name: LockTestMails :exec
SELECT pg_advisory_xact_lock(hashtextextended('skynotify test mail ' || sqlc.arg(actor_sub)::text, 0));

-- How many test mails (mail_test_sends, a News record's too) the person sent
-- in the last hour, and in how many seconds the oldest of them is an hour old.
-- name: CountRecentTestMails :one
SELECT count(*)::int                                                                              AS used,
       COALESCE(GREATEST(ceil(EXTRACT(EPOCH FROM min(created_at) + interval '1 hour' - now())), 1), 1)::int AS retry_after
FROM mail_test_sends
WHERE actor_sub = sqlc.arg(actor_sub)::text
  AND created_at > now() - interval '1 hour';

-- Who sent a test mail, in the transaction that queued it: no address.
-- name: RecordTestMail :exec
INSERT INTO mail_test_sends (kind, task_id, template_id, template_version_id, recipients, queued, actor_sub, actor_name)
VALUES (sqlc.arg(kind), sqlc.narg(task_id), sqlc.arg(template_id), sqlc.narg(template_version_id), sqlc.arg(recipients),
        sqlc.arg(queued), sqlc.arg(actor_sub), sqlc.narg(actor_name));

-- Who sent a test mail, newest first (idx_mail_test_sends_created).
-- name: ListTestMails :many
SELECT s.id, s.kind, s.template_id, t.key AS template_key, t.name AS template_name, s.template_version_id,
       v.seq AS template_version_seq, s.recipients, s.queued, s.actor_sub, s.actor_name, s.created_at
FROM mail_test_sends s
         LEFT JOIN templates t ON t.id = s.template_id
         LEFT JOIN template_versions v ON v.id = s.template_version_id
WHERE (sqlc.narg(kind)::text IS NULL OR s.kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(created_from)::timestamptz IS NULL OR s.created_at >= sqlc.narg(created_from)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR s.created_at < sqlc.narg(created_before)::timestamptz)
ORDER BY s.created_at DESC, s.id DESC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountTestMails :one
SELECT count(*)
FROM mail_test_sends
WHERE (sqlc.narg(kind)::text IS NULL OR kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(created_from)::timestamptz IS NULL OR created_at >= sqlc.narg(created_from)::timestamptz)
  AND (sqlc.narg(created_before)::timestamptz IS NULL OR created_at < sqlc.narg(created_before)::timestamptz);

-- Deletes up to batch_size of the oldest records of test mails that are older
-- than retention_days (SENT_CONTENT_VIEWS_RETENTION_DAYS).
-- name: DeleteOldTestMails :execrows
DELETE
FROM mail_test_sends
WHERE id IN (SELECT t.id
             FROM mail_test_sends t
             WHERE t.created_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
             ORDER BY t.created_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- The drafts of a send (docs/gonderim-taslagi.md). Every query names the owner:
-- another's draft is one that is not there.

-- One writer of a person's new drafts at a time, so the limit holds in every
-- process.
-- name: LockMailTaskDrafts :exec
SELECT pg_advisory_xact_lock(hashtextextended('skynotify send draft ' || sqlc.arg(owner_sub)::text, 0));

-- name: CountMailTaskDrafts :one
SELECT count(*)::int
FROM mail_task_drafts
WHERE owner_sub = sqlc.arg(owner_sub);

-- No row when the id is taken, by whomever.
-- name: CreateMailTaskDraft :execrows
INSERT INTO mail_task_drafts (id, owner_sub, template_id, mail_list_id, recipients, body_variables, tracking, purpose, category,
                              transactional_statement, commercial_content_absent, own_event_statement, scheduled_at, channels, inbox)
VALUES (sqlc.arg(id), sqlc.arg(owner_sub), sqlc.narg(template_id), sqlc.narg(mail_list_id), sqlc.arg(recipients), sqlc.arg(body_variables),
        sqlc.arg(tracking), sqlc.narg(purpose), sqlc.narg(category), sqlc.narg(transactional_statement), sqlc.narg(commercial_content_absent),
        sqlc.narg(own_event_statement), sqlc.narg(scheduled_at), sqlc.narg(channels)::text[], sqlc.narg(inbox)::jsonb)
ON CONFLICT (id) DO NOTHING;

-- Replaces a draft as it was at revision; no row when it has moved on.
-- name: ReplaceMailTaskDraft :execrows
UPDATE mail_task_drafts
SET template_id               = sqlc.narg(template_id),
    mail_list_id              = sqlc.narg(mail_list_id),
    recipients                = sqlc.arg(recipients),
    body_variables            = sqlc.arg(body_variables),
    tracking                  = sqlc.arg(tracking),
    purpose                   = sqlc.narg(purpose),
    category                  = sqlc.narg(category),
    transactional_statement   = sqlc.narg(transactional_statement),
    commercial_content_absent = sqlc.narg(commercial_content_absent),
    own_event_statement       = sqlc.narg(own_event_statement),
    scheduled_at              = sqlc.narg(scheduled_at),
    channels                  = sqlc.narg(channels)::text[],
    inbox                     = sqlc.narg(inbox)::jsonb,
    revision                  = revision + 1,
    updated_at                = now()
WHERE id = sqlc.arg(id)
  AND owner_sub = sqlc.arg(owner_sub)
  AND revision = sqlc.arg(revision);

-- A draft's revision, and whether it already says this: the write was made and
-- its answer lost. Locked, so that what the caller reads next is this one.
-- name: CompareMailTaskDraft :one
SELECT revision,
       (template_id IS NOT DISTINCT FROM sqlc.narg(template_id)
           AND mail_list_id IS NOT DISTINCT FROM sqlc.narg(mail_list_id)
           AND recipients = sqlc.arg(recipients)
           AND body_variables = sqlc.arg(body_variables)
           AND tracking = sqlc.arg(tracking)
           AND purpose IS NOT DISTINCT FROM sqlc.narg(purpose)
           AND category IS NOT DISTINCT FROM sqlc.narg(category)
           AND transactional_statement IS NOT DISTINCT FROM sqlc.narg(transactional_statement)
           AND commercial_content_absent IS NOT DISTINCT FROM sqlc.narg(commercial_content_absent)
           AND own_event_statement IS NOT DISTINCT FROM sqlc.narg(own_event_statement)
           AND scheduled_at IS NOT DISTINCT FROM sqlc.narg(scheduled_at)
           AND channels IS NOT DISTINCT FROM sqlc.narg(channels)::text[]
           AND inbox IS NOT DISTINCT FROM sqlc.narg(inbox)::jsonb)::boolean AS same
FROM mail_task_drafts
WHERE id = sqlc.arg(id)
  AND owner_sub = sqlc.arg(owner_sub)
FOR UPDATE;

-- subject is the text its author wrote in the Subject variable, cut at 200
-- characters: empty when there is none.
-- name: GetMailTaskDraft :one
SELECT sqlc.embed(d), t.name AS template_name, l.name AS mail_list_name,
       coalesce(CASE WHEN jsonb_typeof(d.body_variables -> 'Subject') = 'string'
                         THEN left(btrim(d.body_variables ->> 'Subject', E' \t\r\n'), 200) END, '')::text AS subject
FROM mail_task_drafts d
         LEFT JOIN templates t ON t.id = d.template_id
         LEFT JOIN mailing_lists l ON l.id = d.mail_list_id
WHERE d.id = sqlc.arg(id)
  AND d.owner_sub = sqlc.arg(owner_sub);

-- A person's drafts, last written first, without their people and, but for the
-- subject (GetMailTaskDraft's), their variables.
-- name: ListMailTaskDrafts :many
SELECT d.id, d.template_id, t.name AS template_name, d.mail_list_id, l.name AS mail_list_name,
       jsonb_array_length(d.recipients)::int AS recipient_count, d.tracking, d.purpose, d.category, d.transactional_statement,
       d.commercial_content_absent, d.own_event_statement, d.scheduled_at, d.channels, d.revision, d.created_at, d.updated_at,
       coalesce(CASE WHEN jsonb_typeof(d.body_variables -> 'Subject') = 'string'
                         THEN left(btrim(d.body_variables ->> 'Subject', E' \t\r\n'), 200) END, '')::text AS subject
FROM mail_task_drafts d
         LEFT JOIN templates t ON t.id = d.template_id
         LEFT JOIN mailing_lists l ON l.id = d.mail_list_id
WHERE d.owner_sub = sqlc.arg(owner_sub)
ORDER BY d.updated_at DESC, d.id DESC;

-- name: DeleteMailTaskDraft :execrows
DELETE
FROM mail_task_drafts
WHERE id = sqlc.arg(id)
  AND owner_sub = sqlc.arg(owner_sub);

-- Takes a draft out as it was at revision, in the transaction that queues its
-- send: no row when another request sent, changed or deleted it first.
-- name: TakeMailTaskDraft :execrows
DELETE
FROM mail_task_drafts
WHERE id = sqlc.arg(id)
  AND owner_sub = sqlc.arg(owner_sub)
  AND revision = sqlc.arg(revision);

-- name: RecordMailTaskDraftSend :exec
INSERT INTO mail_task_draft_sends (draft_id, owner_sub, idempotency_key, result)
VALUES (sqlc.arg(draft_id), sqlc.arg(owner_sub), sqlc.arg(idempotency_key), sqlc.arg(result));

-- The send of the draft, or else the one the key was used for.
-- name: FindMailTaskDraftSend :one
SELECT draft_id, idempotency_key, result
FROM mail_task_draft_sends
WHERE owner_sub = sqlc.arg(owner_sub)
  AND (draft_id = sqlc.arg(draft_id) OR idempotency_key = sqlc.arg(idempotency_key)::text)
ORDER BY (draft_id = sqlc.arg(draft_id)) DESC
LIMIT 1;

-- Deletes up to batch_size of the drafts nobody has written for
-- retention_days, the oldest first.
-- name: DeleteOldMailTaskDrafts :execrows
DELETE
FROM mail_task_drafts
WHERE id IN (SELECT d.id
             FROM mail_task_drafts d
             WHERE d.updated_at < now() - make_interval(days => sqlc.arg(retention_days)::int)
             ORDER BY d.updated_at
             LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- name: DeleteOldMailTaskDraftSends :execrows
DELETE
FROM mail_task_draft_sends
WHERE draft_id IN (SELECT s.draft_id
                   FROM mail_task_draft_sends s
                   WHERE s.created_at < now() - make_interval(hours => sqlc.arg(retention_hours)::int)
                   ORDER BY s.created_at
                   LIMIT sqlc.arg(batch_size)::int FOR UPDATE SKIP LOCKED);

-- A News send approved in core (POST /v1/news_sends/approved; migration
-- 20261223190000): the answer its caller's Idempotency-Key was given, and the
-- request it was used with.
-- name: GetNewsSendApprovalByKey :one
SELECT request_sha256, result
FROM news_send_approvals
WHERE sent_by = sqlc.arg(sent_by)::text
  AND idempotency_key = sqlc.arg(idempotency_key)::text;

-- Written in the transaction that queues the send; no row when another
-- request took the key first.
-- name: InsertNewsSendApproval :execrows
INSERT INTO news_send_approvals (task_id, sent_by, idempotency_key, request_sha256, approved_in, approved_by,
                                 requested_by, self_approved, expected_version, result)
VALUES (sqlc.arg(task_id), sqlc.arg(sent_by), sqlc.arg(idempotency_key), sqlc.arg(request_sha256),
        sqlc.arg(approved_in), sqlc.arg(approved_by), sqlc.narg(requested_by), sqlc.arg(self_approved),
        sqlc.arg(expected_version), sqlc.arg(result))
ON CONFLICT (sent_by, idempotency_key) DO NOTHING;

-- The approval a scheduled News send already goes out by, when core approved a
-- version for its audience before.
-- name: GetNewsSendApprovalByTask :one
SELECT expected_version, request_sha256
FROM news_send_approvals
WHERE task_id = sqlc.arg(task_id);

-- The approval of the version a scheduled News send goes out with now, in place
-- of the one of the version before. The caller holds the send's row and has
-- found the key unused, under LockNewsSource.
-- name: ReplaceNewsSendApproval :exec
INSERT INTO news_send_approvals (task_id, sent_by, idempotency_key, request_sha256, approved_in, approved_by,
                                 requested_by, self_approved, expected_version, result)
VALUES (sqlc.arg(task_id), sqlc.arg(sent_by), sqlc.arg(idempotency_key), sqlc.arg(request_sha256),
        sqlc.arg(approved_in), sqlc.arg(approved_by), sqlc.narg(requested_by), sqlc.arg(self_approved),
        sqlc.arg(expected_version), sqlc.arg(result))
ON CONFLICT (task_id) DO UPDATE
    SET sent_by          = EXCLUDED.sent_by,
        idempotency_key  = EXCLUDED.idempotency_key,
        request_sha256   = EXCLUDED.request_sha256,
        approved_in      = EXCLUDED.approved_in,
        approved_by      = EXCLUDED.approved_by,
        requested_by     = EXCLUDED.requested_by,
        self_approved    = EXCLUDED.self_approved,
        expected_version = EXCLUDED.expected_version,
        result           = EXCLUDED.result,
        created_at       = now();

-- A News send's record, its numbers at queueing and, when it was approved in
-- core, by whom (GET /v1/news_sends/{id}); none for a send that is no News
-- send.
-- name: GetNewsSendSource :one
SELECT mt.sent_by,
       mt.source_ref::text       AS source_ref,
       mt.source_version::int    AS source_version,
       (mt.source_snapshot ->> 'kind')::text AS source_record_kind,
       mt.source_counts,
       a.approved_in,
       a.approved_by,
       a.requested_by,
       a.self_approved,
       a.expected_version,
       a.sent_by                 AS approval_sent_by
FROM mail_tasks mt
         LEFT JOIN news_send_approvals a ON a.task_id = mt.id
WHERE mt.id = sqlc.arg(id)
  AND mt.source_kind = 'news';

-- What came of every News send of a record together (GET /v1/news_sends),
-- one row whatever was sent: the sends core made, the ones made by hand and
-- the extras to who was missing. A recipient is a row still under the
-- record's source_ref: an address has at most one (idx_mail_queue_news_once),
-- so no recipient is in the sum twice. A row that gave its source_ref up
-- (cancelled, or failed for a while with no retry left) is no recipient, nor
-- is one never queued to go. An erased account's row gives it up too: one
-- whose mail went out still counts, found by its send (erased). The sends
-- are read as the partial index on (source_ref, source_audience) keeps them:
-- a fire_failed one never had a row, and a cancelled one whose every
-- recipient is erased is not found, since only reading all of mail_tasks
-- would find it.
--
-- waiting: a row is still to go out, or a send of the record waits for its
-- time (it has no rows yet).
--
-- first_sent_at, last_sent_at: for bounce.Reader.Known; when the rows were
-- queued while none went out.
--
-- tracked: whose mail went out and is still tracked, as the counts kept after
-- 90 days have them: an erased account is out of all three counts.
-- openers: likely people, a click of theirs included. clickers: at least one
-- click that does not look automated (GetTrackingReport's unique_clickers has
-- the scanners' too) on a link of the mail's own (role content); not known
-- (clicks_known) when a tracked send has links none of which has a role.
-- tracked_mails, first_tracked_at: the mails that went out tracked, the ones
-- closed since included, and when the first did: events begin to go 90 days
-- after it. tracking_closed: one of them is closed and not by an erasure,
-- which empties the address: it went out with tracking off, or its events
-- were deleted with everyone's (the purge), so what came of it is not known.
-- Whether the counts are known is the caller's to say.
-- name: GetNewsResults :one
WITH linked AS (SELECT q.id, q.task_id
                FROM mail_queue q
                WHERE q.source_ref = sqlc.arg(source_ref)::text),
     erased AS (SELECT q.id
                FROM mail_queue q
                WHERE q.task_id IN (SELECT l.task_id
                                    FROM linked l
                                    UNION
                                    SELECT mt.id
                                    FROM mail_tasks mt
                                    WHERE mt.source_ref = sqlc.arg(source_ref)::text
                                      AND mt.cancelled_at IS NULL
                                      AND mt.schedule_state IS DISTINCT FROM 'fire_failed')
                  AND q.source_ref IS NULL
                  AND q.recipient_email = ''
                  AND q.status = 'sent'),
     recipients AS (SELECT q.id,
                           q.task_id,
                           q.status,
                           q.sent_at,
                           q.created_at,
                           (mt.tracking_requested AND q.status = 'sent'
                               AND (q.tracking_token IS NOT NULL OR q.tracking_disabled_at IS NOT NULL)) AS was_tracked,
                           (mt.tracking_requested AND q.status = 'sent'
                               AND q.tracking_token IS NOT NULL AND q.tracking_disabled_at IS NULL)      AS tracked,
                           (mt.tracking_requested AND q.status = 'sent'
                               AND q.tracking_disabled_at IS NOT NULL AND q.recipient_email <> '')       AS closed
                    FROM mail_queue q
                             JOIN mail_tasks mt ON mt.id = q.task_id
                    WHERE q.id IN (SELECT l.id FROM linked l UNION ALL SELECT x.id FROM erased x)),
     sends AS (SELECT mt.id, mt.tracking_requested
               FROM mail_tasks mt
               WHERE mt.id IN (SELECT r.task_id FROM recipients r)),
     events AS (SELECT count(DISTINCT e.queue_id) AS openers,
                       count(DISTINCT e.queue_id) FILTER (WHERE e.kind = 'click' AND l.role = 'content') AS clickers
                FROM recipients r
                         JOIN mail_tracking_events e ON e.queue_id = r.id
                         LEFT JOIN mail_task_links l ON l.id = e.link_id
                WHERE r.tracked
                  AND NOT e.automated_likely),
     totals AS (SELECT count(*)                                              AS recipients,
                       count(*) FILTER (WHERE r.status = 'sent')             AS sent,
                       count(*) FILTER (WHERE EXISTS (SELECT 1
                                                      FROM mail_bounces b
                                                      WHERE b.queue_id = r.id
                                                        AND b.action = 'failed'
                                                        AND b.recipient_matched)) AS undelivered,
                       COALESCE(bool_or(r.status IN ('pending', 'processing')), false) AS waiting,
                       COALESCE(min(r.sent_at), min(r.created_at), now())    AS first_sent_at,
                       COALESCE(max(r.sent_at), max(r.created_at), now())    AS last_sent_at,
                       count(*) FILTER (WHERE r.tracked)                     AS tracked,
                       count(*) FILTER (WHERE r.was_tracked)                 AS tracked_mails,
                       COALESCE(bool_or(r.closed), false)                    AS tracking_closed,
                       COALESCE(min(r.sent_at) FILTER (WHERE r.was_tracked), now()) AS first_tracked_at
                FROM recipients r)
SELECT (SELECT count(*) FROM sends)::bigint AS sends,
       t.recipients::bigint                 AS recipients,
       t.sent::bigint                       AS sent,
       t.undelivered::bigint                AS undelivered,
       (t.waiting OR EXISTS (SELECT 1
                             FROM mail_tasks mt
                             WHERE mt.source_ref = sqlc.arg(source_ref)::text
                               AND mt.cancelled_at IS NULL
                               AND mt.schedule_state IS DISTINCT FROM 'fire_failed'
                               AND mt.schedule_state IN ('scheduled', 'firing')))::boolean AS waiting,
       t.first_sent_at::timestamptz         AS first_sent_at,
       t.last_sent_at::timestamptz          AS last_sent_at,
       t.tracked::bigint                    AS tracked,
       t.tracked_mails::bigint              AS tracked_mails,
       t.tracking_closed::boolean           AS tracking_closed,
       t.first_tracked_at::timestamptz      AS first_tracked_at,
       e.openers::bigint                    AS openers,
       e.clickers::bigint                   AS clickers,
       (NOT EXISTS (SELECT 1
                    FROM sends s
                             JOIN mail_task_links l ON l.task_id = s.id
                    WHERE s.tracking_requested
                    GROUP BY s.id
                    HAVING NOT bool_or(l.role IS NOT NULL)))::boolean AS clicks_known
FROM totals t
         CROSS JOIN events e;
