-- name: ListProjects :many
SELECT id, key, name, repo_ref, created_at
FROM work.projects
ORDER BY created_at ASC;

-- name: CreateProject :one
INSERT INTO work.projects (id, key, name, repo_ref)
VALUES ($1, $2, $3, $4)
RETURNING id, key, name, repo_ref, created_at;

-- name: ListIssues :many
SELECT id, key, project_id, title, body, kind, state, priority, branch, assignee_agent_id, pr_url, created_at, updated_at
FROM work.issues
ORDER BY updated_at DESC
LIMIT 200;

-- name: CreateIssue :one
INSERT INTO work.issues (id, key, project_id, title, body, kind, state, priority, branch)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING id, key, project_id, title, body, kind, state, priority, branch, assignee_agent_id, pr_url, created_at, updated_at;

-- name: UpdateIssueState :one
UPDATE work.issues
SET state = $2, pr_url = COALESCE(NULLIF($3::text, ''), pr_url), updated_at = NOW()
WHERE key = $1 OR id::text = $1
RETURNING id, key, project_id, title, body, kind, state, priority, branch, assignee_agent_id, pr_url, created_at, updated_at;

-- name: ListIssueComments :many
SELECT id, issue_id, author, body, mentions, created_at
FROM work.comments
WHERE issue_id = $1
ORDER BY created_at ASC;

-- name: CreateIssueComment :one
INSERT INTO work.comments (id, issue_id, author, body, mentions)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, issue_id, author, body, mentions, created_at;

-- name: ListOpenDecisions :many
SELECT id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at
FROM work.decisions
WHERE status = 'open'
ORDER BY created_at DESC;

-- name: CreateDecision :one
INSERT INTO work.decisions (id, issue_id, run_id, title, context, options)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at;

-- name: ResolveDecision :one
UPDATE work.decisions
SET chosen = $2, status = 'resolved', resolved_at = NOW()
WHERE id = $1
RETURNING id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at;
