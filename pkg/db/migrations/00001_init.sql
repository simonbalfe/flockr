-- +goose Up
CREATE SCHEMA IF NOT EXISTS core;
CREATE SCHEMA IF NOT EXISTS actors;
CREATE SCHEMA IF NOT EXISTS work;
CREATE SCHEMA IF NOT EXISTS git;

CREATE TABLE IF NOT EXISTS core.credentials (
  provider TEXT PRIMARY KEY,
  kind TEXT NOT NULL DEFAULT 'api_key',
  base_url TEXT NOT NULL DEFAULT '',
  secret_enc TEXT NOT NULL DEFAULT '',
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS core.integrations (
  name TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('openapi', 'mcp')),
  url TEXT NOT NULL,
  secret_name TEXT NOT NULL DEFAULT '',
  enabled BOOLEAN NOT NULL DEFAULT TRUE,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS core.skill_groups (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO core.skill_groups (id, name, description)
VALUES ('global', 'Global Base', 'Inherited by every project and agent')
ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS core.docs (
  path TEXT PRIMARY KEY,
  group_id TEXT NOT NULL DEFAULT 'global' REFERENCES core.skill_groups(id) ON UPDATE CASCADE,
  storage TEXT NOT NULL DEFAULT 'postgres' CHECK (storage IN ('postgres', 'r2')),
  mime_type TEXT NOT NULL DEFAULT 'text/markdown',
  size_bytes BIGINT NOT NULL DEFAULT 0,
  r2_key TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  version INT NOT NULL DEFAULT 1,
  updated_by TEXT NOT NULL DEFAULT 'simon',
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_core_docs_group ON core.docs (group_id);

CREATE TABLE IF NOT EXISTS core.doc_revisions (
  id BIGSERIAL PRIMARY KEY,
  path TEXT NOT NULL REFERENCES core.docs(path) ON DELETE CASCADE,
  version INT NOT NULL,
  body TEXT NOT NULL,
  author TEXT NOT NULL DEFAULT 'simon',
  message TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_core_doc_revisions_path_ver ON core.doc_revisions (path, version DESC);

CREATE TABLE IF NOT EXISTS actors.agents (
  id UUID PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  lifecycle TEXT NOT NULL DEFAULT 'always_on' CHECK (lifecycle IN ('always_on', 'spawn_per_key')),
  webhook_rule TEXT NOT NULL DEFAULT '',
  sandbox_mode TEXT NOT NULL DEFAULT 'lazy',
  role TEXT NOT NULL DEFAULT '',
  provider TEXT NOT NULL DEFAULT 'pi',
  model TEXT NOT NULL DEFAULT 'google-ai-ultra/gemini-4-neon',
  repo_ref TEXT NOT NULL DEFAULT '',
  allowed_integrations JSONB NOT NULL DEFAULT '[]'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS actors.threads (
  id UUID PRIMARY KEY,
  agent_id UUID NOT NULL REFERENCES actors.agents(id) ON DELETE CASCADE,
  issue_key TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  acp_session_id TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS actors.runs (
  request_id UUID PRIMARY KEY,
  agent_id UUID NOT NULL REFERENCES actors.agents(id) ON DELETE CASCADE,
  thread_id UUID NOT NULL REFERENCES actors.threads(id) ON DELETE CASCADE,
  prompt TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'queued',
  final_answer TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  wake_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_actors_runs_status_wake ON actors.runs (status, wake_at);

CREATE TABLE IF NOT EXISTS actors.messages (
  id BIGSERIAL PRIMARY KEY,
  thread_id UUID NOT NULL REFERENCES actors.threads(id) ON DELETE CASCADE,
  run_id UUID,
  role TEXT NOT NULL,
  content TEXT NOT NULL DEFAULT '',
  tool_calls JSONB NOT NULL DEFAULT '[]'::jsonb,
  tool_call_id TEXT NOT NULL DEFAULT '',
  tokens INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS actors.spans (
  span_id TEXT PRIMARY KEY,
  trace_id TEXT NOT NULL,
  parent_span_id TEXT NOT NULL DEFAULT '',
  agent_id UUID REFERENCES actors.agents(id) ON DELETE SET NULL,
  run_id UUID REFERENCES actors.runs(request_id) ON DELETE SET NULL,
  name TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'internal',
  status TEXT NOT NULL DEFAULT 'ok',
  duration_ms BIGINT NOT NULL DEFAULT 0,
  tokens INT NOT NULL DEFAULT 0,
  attributes JSONB NOT NULL DEFAULT '{}'::jsonb,
  started_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_actors_spans_trace ON actors.spans (trace_id, started_at);
CREATE INDEX IF NOT EXISTS idx_actors_spans_run ON actors.spans (run_id, started_at);

CREATE TABLE IF NOT EXISTS work.projects (
  id UUID PRIMARY KEY,
  key TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  repo_ref TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS core.project_skill_groups (
  project_id UUID NOT NULL REFERENCES work.projects(id) ON DELETE CASCADE,
  group_id TEXT NOT NULL REFERENCES core.skill_groups(id) ON DELETE CASCADE,
  PRIMARY KEY (project_id, group_id)
);

CREATE TABLE IF NOT EXISTS work.issues (
  id UUID PRIMARY KEY,
  key TEXT NOT NULL UNIQUE,
  project_id UUID NOT NULL REFERENCES work.projects(id) ON DELETE CASCADE,
  title TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'task',
  state TEXT NOT NULL DEFAULT 'todo',
  priority TEXT NOT NULL DEFAULT 'medium',
  branch TEXT NOT NULL DEFAULT '',
  assignee_agent_id UUID REFERENCES actors.agents(id) ON DELETE SET NULL,
  pr_url TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS work.comments (
  id UUID PRIMARY KEY,
  issue_id UUID NOT NULL REFERENCES work.issues(id) ON DELETE CASCADE,
  author TEXT NOT NULL,
  body TEXT NOT NULL,
  mentions JSONB NOT NULL DEFAULT '[]'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_work_comments_issue ON work.comments (issue_id, created_at);

CREATE TABLE IF NOT EXISTS work.decisions (
  id UUID PRIMARY KEY,
  issue_id UUID REFERENCES work.issues(id) ON DELETE CASCADE,
  run_id UUID REFERENCES actors.runs(request_id) ON DELETE SET NULL,
  title TEXT NOT NULL,
  context TEXT NOT NULL DEFAULT '',
  options JSONB NOT NULL DEFAULT '[]'::jsonb,
  chosen TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'open',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  resolved_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS git.orgs (
  owner TEXT PRIMARY KEY,
  provider TEXT NOT NULL DEFAULT 'github' CHECK (provider IN ('github', 'artifacts')),
  secret_name TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS git.repositories (
  ref TEXT PRIMARY KEY,
  provider TEXT NOT NULL CHECK (provider IN ('github', 'artifacts')),
  owner TEXT NOT NULL,
  name TEXT NOT NULL,
  default_branch TEXT NOT NULL DEFAULT 'main',
  clone_url TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP SCHEMA IF EXISTS git CASCADE;
DROP SCHEMA IF EXISTS work CASCADE;
DROP SCHEMA IF EXISTS actors CASCADE;
DROP SCHEMA IF EXISTS core CASCADE;
