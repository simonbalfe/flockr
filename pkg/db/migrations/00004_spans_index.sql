-- +goose Up
CREATE INDEX IF NOT EXISTS actors_spans_agent_started_idx ON actors.spans (agent_id, started_at DESC);
CREATE INDEX IF NOT EXISTS actors_spans_trace_started_idx ON actors.spans (trace_id, started_at ASC);

-- +goose Down
DROP INDEX IF EXISTS actors.actors_spans_trace_started_idx;
DROP INDEX IF EXISTS actors.actors_spans_agent_started_idx;
