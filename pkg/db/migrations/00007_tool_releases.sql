-- +goose Up
CREATE TABLE IF NOT EXISTS core.tools (
  name TEXT PRIMARY KEY,
  summary TEXT NOT NULL DEFAULT '',
  auth_hint TEXT NOT NULL DEFAULT '',
  doc_path TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'binary' CHECK (kind IN ('binary', 'script')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS core.tool_releases (
  id BIGSERIAL PRIMARY KEY,
  tool_name TEXT NOT NULL REFERENCES core.tools(name) ON DELETE CASCADE,
  version TEXT NOT NULL,
  platform TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  size_bytes BIGINT NOT NULL,
  r2_key TEXT NOT NULL,
  is_latest BOOLEAN NOT NULL DEFAULT TRUE,
  published_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE (tool_name, version, platform)
);

CREATE INDEX IF NOT EXISTS idx_core_tool_releases_lookup
  ON core.tool_releases (tool_name, platform, is_latest);

-- +goose Down
DROP TABLE IF EXISTS core.tool_releases;
DROP TABLE IF EXISTS core.tools;
