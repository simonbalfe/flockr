-- name: ListProjects :many
SELECT id, key, name, repo_ref, created_at
FROM work.projects
ORDER BY created_at ASC;

-- name: CreateProject :one
INSERT INTO work.projects (id, key, name, repo_ref)
VALUES ($1, $2, $3, $4)
RETURNING id, key, name, repo_ref, created_at;

-- name: ListIssues :many
WITH RECURSIVE subtree AS (
  SELECT r.id AS root_id, r.id, r.estimate_minutes FROM work.issues r
  UNION ALL
  SELECT s.root_id, c.id, c.estimate_minutes FROM subtree s JOIN work.issues c ON c.parent_id = s.id
), totals AS (
  SELECT root_id, SUM(estimate_minutes) AS total FROM subtree GROUP BY root_id
)
SELECT i.id, i.key, i.project_id, i.title, i.body, i.kind, i.state, i.priority, i.branch, i.assignee_agent_id, i.pr_url, i.created_at, i.updated_at, i.estimate_minutes, i.parent_id, p.key AS parent_key, COALESCE(t.total, 0)::bigint AS total_estimate_minutes
FROM work.issues i
JOIN totals t ON t.root_id = i.id
LEFT JOIN work.issues p ON p.id = i.parent_id
WHERE (sqlc.narg('project_id')::uuid IS NULL OR i.project_id = sqlc.narg('project_id')::uuid)
  AND (sqlc.narg('state')::text IS NULL OR i.state = sqlc.narg('state')::text)
  AND (NOT sqlc.arg('top_level')::boolean OR i.parent_id IS NULL)
  AND (sqlc.narg('priority')::text IS NULL OR i.priority = sqlc.narg('priority')::text)
  AND (sqlc.narg('kind')::text IS NULL OR i.kind = sqlc.narg('kind')::text)
  AND (sqlc.narg('parent_id')::uuid IS NULL OR i.parent_id = sqlc.narg('parent_id')::uuid)
ORDER BY i.updated_at DESC
LIMIT sqlc.arg('row_limit')::integer;

-- name: GetIssue :one
SELECT id, key, project_id, title, body, kind, state, priority, branch, assignee_agent_id, pr_url, created_at, updated_at, estimate_minutes, parent_id
FROM work.issues
WHERE key = sqlc.arg('id_or_key')::text OR id::text = sqlc.arg('id_or_key')::text;

-- name: CreateIssue :one
INSERT INTO work.issues (id, key, project_id, title, body, kind, state, priority, branch, estimate_minutes, parent_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING id, key, project_id, title, body, kind, state, priority, branch, assignee_agent_id, pr_url, created_at, updated_at, estimate_minutes, parent_id;

-- name: UpdateIssue :one
UPDATE work.issues
SET state = COALESCE(sqlc.narg('state')::text, state),
  pr_url = COALESCE(NULLIF(sqlc.narg('pr_url')::text, ''), pr_url),
  priority = COALESCE(sqlc.narg('priority')::text, priority),
  kind = COALESCE(sqlc.narg('kind')::text, kind),
  estimate_minutes = CASE WHEN sqlc.arg('set_estimate')::boolean THEN sqlc.narg('estimate_minutes')::integer ELSE estimate_minutes END,
  parent_id = CASE WHEN sqlc.arg('set_parent')::boolean THEN sqlc.narg('parent_id')::uuid ELSE parent_id END,
  updated_at = NOW()
WHERE key = sqlc.arg('id_or_key')::text OR id::text = sqlc.arg('id_or_key')::text
RETURNING id, key, project_id, title, body, kind, state, priority, branch, assignee_agent_id, pr_url, created_at, updated_at, estimate_minutes, parent_id;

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
SELECT id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at, diagram, number, brief
FROM work.decisions
WHERE status = 'open'
ORDER BY created_at DESC;

-- name: GetDecision :one
SELECT id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at, diagram, number, brief
FROM work.decisions
WHERE id = $1;

-- name: GetDecisionByNumber :one
SELECT id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at, diagram, number, brief
FROM work.decisions
WHERE number = $1;

-- name: CreateDecision :one
INSERT INTO work.decisions (id, issue_id, run_id, title, context, options, brief, diagram)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at, diagram, number, brief;

-- name: ResolveDecision :one
UPDATE work.decisions
SET chosen = $2, status = 'resolved', resolved_at = NOW()
WHERE id = $1
RETURNING id, issue_id, run_id, title, context, options, chosen, status, created_at, resolved_at, diagram, number, brief;
