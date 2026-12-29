-- name: ListAgents :many
SELECT id, name, lifecycle, webhook_rule, sandbox_mode, role, provider, model, repo_ref, allowed_integrations, created_at
FROM actors.agents
ORDER BY created_at ASC;

-- name: GetAgent :one
SELECT id, name, lifecycle, webhook_rule, sandbox_mode, role, provider, model, repo_ref, allowed_integrations, created_at
FROM actors.agents
WHERE id = $1;

-- name: CreateAgent :one
INSERT INTO actors.agents (id, name, lifecycle, webhook_rule, sandbox_mode, role, provider, model, repo_ref, allowed_integrations)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING id, name, lifecycle, webhook_rule, sandbox_mode, role, provider, model, repo_ref, allowed_integrations, created_at;

-- name: UpdateAgentAllowedIntegrations :one
UPDATE actors.agents
SET allowed_integrations = $2
WHERE id = $1
RETURNING id, name, lifecycle, webhook_rule, sandbox_mode, role, provider, model, repo_ref, allowed_integrations, created_at;

-- name: UpdateAgentConfig :one
UPDATE actors.agents
SET provider = $2,
    model = $3
WHERE id = $1
RETURNING id, name, lifecycle, webhook_rule, sandbox_mode, role, provider, model, repo_ref, allowed_integrations, created_at;

-- name: DeleteAgent :exec
DELETE FROM actors.agents
WHERE id = $1;

-- name: ListAgentThreads :many
SELECT id, agent_id, issue_key, title, acp_session_id, created_at
FROM actors.threads
WHERE agent_id = $1
ORDER BY created_at ASC;

-- name: CreateThread :one
INSERT INTO actors.threads (id, agent_id, issue_key, title, acp_session_id)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, agent_id, issue_key, title, acp_session_id, created_at;

-- name: ListThreadMessages :many
SELECT id, thread_id, run_id, role, content, tool_calls, tool_call_id, tokens, created_at
FROM actors.messages
WHERE thread_id = $1
ORDER BY id ASC;

-- name: InsertMessage :one
INSERT INTO actors.messages (thread_id, run_id, role, content, tool_calls, tool_call_id, tokens)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id, thread_id, run_id, role, content, tool_calls, tool_call_id, tokens, created_at;

-- name: CreateRun :one
INSERT INTO actors.runs (request_id, agent_id, thread_id, prompt, status)
VALUES ($1, $2, $3, $4, $5)
RETURNING request_id, agent_id, thread_id, prompt, status, final_answer, error, wake_at, created_at, updated_at;

-- name: GetRun :one
SELECT request_id, agent_id, thread_id, prompt, status, final_answer, error, wake_at, created_at, updated_at
FROM actors.runs
WHERE request_id = $1;

-- name: CompleteRun :exec
UPDATE actors.runs
SET status = $2, final_answer = $3, error = $4, updated_at = NOW()
WHERE request_id = $1;

-- name: InsertSpan :one
INSERT INTO actors.spans (span_id, trace_id, parent_span_id, agent_id, run_id, name, kind, status, duration_ms, tokens, attributes, started_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING span_id, trace_id, parent_span_id, agent_id, run_id, name, kind, status, duration_ms, tokens, attributes, started_at;

-- name: ListSpansByTrace :many
SELECT span_id, trace_id, parent_span_id, agent_id, run_id, name, kind, status, duration_ms, tokens, attributes, started_at
FROM actors.spans
WHERE trace_id = $1
ORDER BY started_at ASC;

-- name: ListSpansByAgent :many
SELECT span_id, trace_id, parent_span_id, agent_id, run_id, name, kind, status, duration_ms, tokens, attributes, started_at
FROM actors.spans
WHERE agent_id = $1
ORDER BY started_at DESC
LIMIT 100;

-- name: ListRecentSpans :many
SELECT span_id, trace_id, parent_span_id, agent_id, run_id, name, kind, status, duration_ms, tokens, attributes, started_at
FROM actors.spans
WHERE trace_id IN (
  SELECT trace_id
  FROM actors.spans
  GROUP BY trace_id
  ORDER BY MAX(started_at) DESC
  LIMIT 25
)
ORDER BY started_at DESC;
