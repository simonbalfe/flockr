-- name: ListTools :many
SELECT name, summary, auth_hint, doc_path, kind, created_at, updated_at
FROM core.tools
ORDER BY name ASC;

-- name: GetTool :one
SELECT name, summary, auth_hint, doc_path, kind, created_at, updated_at
FROM core.tools
WHERE name = $1;

-- name: UpsertTool :one
INSERT INTO core.tools (name, summary, auth_hint, doc_path, kind, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, NOW(), NOW())
ON CONFLICT (name) DO UPDATE
SET summary = CASE WHEN EXCLUDED.summary <> '' THEN EXCLUDED.summary ELSE core.tools.summary END,
    auth_hint = CASE WHEN EXCLUDED.auth_hint <> '' THEN EXCLUDED.auth_hint ELSE core.tools.auth_hint END,
    doc_path = CASE WHEN EXCLUDED.doc_path <> '' THEN EXCLUDED.doc_path ELSE core.tools.doc_path END,
    kind = CASE WHEN EXCLUDED.kind <> '' THEN EXCLUDED.kind ELSE core.tools.kind END,
    updated_at = NOW()
RETURNING name, summary, auth_hint, doc_path, kind, created_at, updated_at;

-- name: ReplaceToolMetadata :one
INSERT INTO core.tools (name, summary, auth_hint, doc_path, kind, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, NOW(), NOW())
ON CONFLICT (name) DO UPDATE
SET summary = EXCLUDED.summary,
    auth_hint = EXCLUDED.auth_hint,
    doc_path = EXCLUDED.doc_path,
    kind = EXCLUDED.kind,
    updated_at = NOW()
RETURNING name, summary, auth_hint, doc_path, kind, created_at, updated_at;

-- name: DeleteTool :exec
DELETE FROM core.tools
WHERE name = $1;

-- name: ListLatestToolReleases :many
SELECT id, tool_name, version, platform, sha256, size_bytes, r2_key, is_latest, published_at
FROM core.tool_releases
WHERE is_latest = TRUE
ORDER BY tool_name ASC, platform ASC;

-- name: ListToolReleases :many
SELECT id, tool_name, version, platform, sha256, size_bytes, r2_key, is_latest, published_at
FROM core.tool_releases
WHERE tool_name = $1
ORDER BY is_latest DESC, published_at DESC, id DESC;

-- name: GetLatestToolRelease :one
SELECT id, tool_name, version, platform, sha256, size_bytes, r2_key, is_latest, published_at
FROM core.tool_releases
WHERE tool_name = $1 AND platform = $2 AND is_latest = TRUE
ORDER BY published_at DESC, id DESC
LIMIT 1;

-- name: GetToolReleaseByVersion :one
SELECT id, tool_name, version, platform, sha256, size_bytes, r2_key, is_latest, published_at
FROM core.tool_releases
WHERE tool_name = $1 AND version = $2 AND platform = $3;

-- name: ClearLatestToolRelease :exec
UPDATE core.tool_releases
SET is_latest = FALSE
WHERE tool_name = $1 AND platform = $2 AND is_latest = TRUE;

-- name: UpsertToolRelease :one
INSERT INTO core.tool_releases (tool_name, version, platform, sha256, size_bytes, r2_key, is_latest, published_at)
VALUES ($1, $2, $3, $4, $5, $6, TRUE, NOW())
ON CONFLICT (tool_name, version, platform) DO UPDATE
SET sha256 = EXCLUDED.sha256,
    size_bytes = EXCLUDED.size_bytes,
    r2_key = EXCLUDED.r2_key,
    is_latest = TRUE,
    published_at = NOW()
RETURNING id, tool_name, version, platform, sha256, size_bytes, r2_key, is_latest, published_at;
