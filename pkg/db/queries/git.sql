-- name: ListGitOrgs :many
SELECT owner, provider, secret_name, created_at, base_url
FROM git.orgs
ORDER BY owner ASC;

-- name: GetGitOrg :one
SELECT owner, provider, secret_name, created_at, base_url
FROM git.orgs
WHERE owner = $1;

-- name: UpsertGitOrg :one
INSERT INTO git.orgs (owner, provider, secret_name, base_url)
VALUES ($1, $2, $3, $4)
ON CONFLICT (owner) DO UPDATE
SET provider = EXCLUDED.provider,
    secret_name = EXCLUDED.secret_name,
    base_url = EXCLUDED.base_url
RETURNING owner, provider, secret_name, created_at, base_url;

-- name: DeleteGitOrg :exec
DELETE FROM git.orgs
WHERE owner = $1;

-- name: ListRepositories :many
SELECT ref, provider, owner, name, default_branch, clone_url, updated_at, secret_name
FROM git.repositories
ORDER BY ref ASC;

-- name: GetRepositoryByRef :one
SELECT ref, provider, owner, name, default_branch, clone_url, updated_at, secret_name
FROM git.repositories
WHERE ref = $1;

-- name: GetRepositoryByOwnerName :one
SELECT ref, provider, owner, name, default_branch, clone_url, updated_at, secret_name
FROM git.repositories
WHERE lower(owner) = lower(sqlc.arg(owner)::text) AND lower(name) = lower(sqlc.arg(name)::text)
ORDER BY updated_at DESC
LIMIT 1;

-- name: UpsertRepository :one
INSERT INTO git.repositories (ref, provider, owner, name, default_branch, clone_url, secret_name, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
ON CONFLICT (ref) DO UPDATE
SET provider = EXCLUDED.provider,
    owner = EXCLUDED.owner,
    name = EXCLUDED.name,
    default_branch = EXCLUDED.default_branch,
    clone_url = EXCLUDED.clone_url,
    secret_name = EXCLUDED.secret_name,
    updated_at = NOW()
RETURNING ref, provider, owner, name, default_branch, clone_url, updated_at, secret_name;

-- name: DeleteRepository :exec
DELETE FROM git.repositories
WHERE lower(owner) = lower(sqlc.arg(owner)::text) AND lower(name) = lower(sqlc.arg(name)::text);
