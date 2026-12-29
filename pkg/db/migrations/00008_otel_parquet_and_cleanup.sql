-- +goose Up
DROP INDEX IF EXISTS actors.actors_spans_trace_started_idx;
ALTER TABLE actors.spans ADD COLUMN IF NOT EXISTS exported_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_actors_spans_unexported ON actors.spans (started_at) WHERE exported_at IS NULL;
DELETE FROM core.integrations WHERE name = 'twitterapi';

-- +goose Down
DROP INDEX IF EXISTS actors.idx_actors_spans_unexported;
ALTER TABLE actors.spans DROP COLUMN IF EXISTS exported_at;
CREATE INDEX IF NOT EXISTS actors_spans_trace_started_idx ON actors.spans (trace_id, started_at ASC);
