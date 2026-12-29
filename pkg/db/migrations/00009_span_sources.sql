-- +goose Up
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS harness TEXT NOT NULL DEFAULT 'flockr';
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS machine TEXT NOT NULL DEFAULT '';
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS model TEXT NOT NULL DEFAULT '';
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS tool_name TEXT NOT NULL DEFAULT '';
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS input_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS output_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS internal BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX IF NOT EXISTS idx_actors_spans_source ON actors.spans (harness, machine, started_at DESC);

-- +goose Down
DROP INDEX IF EXISTS actors.idx_actors_spans_source;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS internal;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS output_tokens;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS input_tokens;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS tool_name;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS model;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS session_id;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS machine;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS harness;
