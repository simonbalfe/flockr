-- name: ListSkillGroups :many
SELECT id, name, description, created_at
FROM core.skill_groups
ORDER BY id ASC;

-- name: UpsertSkillGroup :one
INSERT INTO core.skill_groups (id, name, description)
VALUES ($1, $2, $3)
ON CONFLICT (id) DO UPDATE
SET name = EXCLUDED.name,
    description = EXCLUDED.description
RETURNING id, name, description, created_at;

-- name: BindProjectSkillGroup :exec
INSERT INTO core.project_skill_groups (project_id, group_id)
VALUES ($1, $2)
ON CONFLICT DO NOTHING;

-- name: UnbindProjectSkillGroup :exec
DELETE FROM core.project_skill_groups
WHERE project_id = $1 AND group_id = $2;

-- name: ListProjectSkillGroups :many
SELECT sg.id, sg.name, sg.description, sg.created_at
FROM core.skill_groups sg
JOIN core.project_skill_groups psg ON psg.group_id = sg.id
WHERE psg.project_id = $1
ORDER BY sg.id ASC;

-- name: ListDocs :many
SELECT path, group_id, storage, mime_type, size_bytes, r2_key, body, version, updated_by, updated_at
FROM core.docs
ORDER BY path ASC;

-- name: ListDocsByGroup :many
SELECT path, group_id, storage, mime_type, size_bytes, r2_key, body, version, updated_by, updated_at
FROM core.docs
WHERE group_id = $1
ORDER BY path ASC;

-- name: GetDoc :one
SELECT path, group_id, storage, mime_type, size_bytes, r2_key, body, version, updated_by, updated_at
FROM core.docs
WHERE path = $1;

-- name: UpsertDoc :one
INSERT INTO core.docs (path, group_id, storage, mime_type, size_bytes, r2_key, body, version, updated_by, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8, NOW())
ON CONFLICT (path) DO UPDATE
SET group_id = EXCLUDED.group_id,
    storage = EXCLUDED.storage,
    mime_type = EXCLUDED.mime_type,
    size_bytes = EXCLUDED.size_bytes,
    r2_key = EXCLUDED.r2_key,
    body = EXCLUDED.body,
    version = core.docs.version + 1,
    updated_by = EXCLUDED.updated_by,
    updated_at = NOW()
RETURNING path, group_id, storage, mime_type, size_bytes, r2_key, body, version, updated_by, updated_at;

-- name: AppendDocRevision :one
INSERT INTO core.doc_revisions (path, version, body, author, message, created_at)
VALUES ($1, $2, $3, $4, $5, clock_timestamp())
RETURNING id, path, version, body, author, message, created_at;

-- name: FindDocRevision :many
SELECT id, path, version, body, author, message, created_at
FROM core.doc_revisions
WHERE path = sqlc.arg(path)
  AND (sqlc.arg(version)::int = 0 OR version = sqlc.arg(version)::int)
  AND (sqlc.arg(before)::timestamptz <= '0001-01-01T00:00:00Z'::timestamptz OR created_at <= sqlc.arg(before)::timestamptz)
ORDER BY version DESC
LIMIT 1;

-- name: ListDocRevisions :many
SELECT id, path, version, body, author, message, created_at
FROM core.doc_revisions
WHERE path = $1
ORDER BY version DESC
LIMIT 50;

-- name: ListIntegrations :many
SELECT name, kind, url, secret_name, enabled, updated_at, base_url, spec_url, spec_format, auth_json, origins, description, builtin
FROM core.integrations
ORDER BY builtin DESC, name ASC;

-- name: GetIntegration :one
SELECT name, kind, url, secret_name, enabled, updated_at, base_url, spec_url, spec_format, auth_json, origins, description, builtin
FROM core.integrations
WHERE name = $1;

-- name: UpsertIntegration :one
INSERT INTO core.integrations (name, kind, url, base_url, spec_url, spec_format, auth_json, origins, description, secret_name, enabled, builtin, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW())
ON CONFLICT (name) DO UPDATE
SET kind = EXCLUDED.kind,
    url = EXCLUDED.url,
    base_url = EXCLUDED.base_url,
    spec_url = EXCLUDED.spec_url,
    spec_format = EXCLUDED.spec_format,
    auth_json = EXCLUDED.auth_json,
    origins = EXCLUDED.origins,
    description = EXCLUDED.description,
    secret_name = EXCLUDED.secret_name,
    enabled = EXCLUDED.enabled,
    builtin = EXCLUDED.builtin,
    updated_at = NOW()
RETURNING name, kind, url, secret_name, enabled, updated_at, base_url, spec_url, spec_format, auth_json, origins, description, builtin;

-- name: DeleteIntegration :exec
DELETE FROM core.integrations
WHERE name = $1;

-- name: ListSkillDocs :many
SELECT path, group_id, storage, mime_type, size_bytes, r2_key, body, version, updated_by, updated_at
FROM core.docs
WHERE path LIKE 'skills/%'
ORDER BY path ASC;

-- name: GetSkillDocsRevision :one
SELECT (COUNT(*) || '-' || COALESCE(SUM(version), 0) || '-' || COALESCE(EXTRACT(EPOCH FROM MAX(updated_at)), 0))::text AS revision
FROM core.docs
WHERE path LIKE 'skills/%';

-- name: ListVisibleSkillGroups :many
SELECT sg.id, sg.name, sg.description, sg.created_at
FROM core.skill_groups sg
WHERE sg.id = 'global'
   OR NOT EXISTS (SELECT 1 FROM core.project_skill_groups b WHERE b.group_id = sg.id)
   OR EXISTS (
     SELECT 1
     FROM core.project_skill_groups b
     JOIN work.projects p ON p.id = b.project_id
     WHERE b.group_id = sg.id AND (p.id::text = sqlc.arg(project)::text OR LOWER(p.key) = LOWER(sqlc.arg(project)::text))
   )
ORDER BY sg.id DESC;

-- name: SearchSkills :many
WITH skill AS (
  SELECT s.value->>'uri' AS uri,
    setweight(to_tsvector('english', translate(s.value->>'name', '-_', '  ')), 'A') ||
    setweight(to_tsvector('english', s.value->>'description'), 'B') ||
    setweight(to_tsvector('english', translate(s.value->>'group', '-_', '  ')), 'C') AS terms
  FROM jsonb_array_elements(sqlc.arg(skills)::jsonb) AS s
),
word AS (
  SELECT plainto_tsquery('simple', lexeme) AS q
  FROM unnest(tsvector_to_array(to_tsvector('english', translate(sqlc.arg(query)::text, '-_', '  ')))) AS lexeme
),
hit AS (
  SELECT skill.uri, ts_rank(skill.terms, word.q, 1) AS rank, COUNT(*) OVER (PARTITION BY word.q) AS matches
  FROM skill
  JOIN word ON skill.terms @@ word.q
)
SELECT uri::text AS uri
FROM hit
GROUP BY uri
ORDER BY SUM(rank * ln(1 + (SELECT COUNT(*) FROM skill)::float8 / matches)) DESC, uri
LIMIT sqlc.arg(max_results)::int;
