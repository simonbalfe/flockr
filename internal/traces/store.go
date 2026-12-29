package traces

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultTraces = 25
	maxTraces     = 100
)

type TraceSpan struct {
	SpanID       string    `json:"span_id"`
	TraceID      string    `json:"trace_id"`
	ParentSpanID string    `json:"parent_span_id"`
	AgentID      *string   `json:"agent_id"`
	RunID        *string   `json:"run_id"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Status       string    `json:"status"`
	DurationMs   int64     `json:"duration_ms"`
	Tokens       int32     `json:"tokens"`
	Attributes   []byte    `json:"attributes"`
	StartedAt    time.Time `json:"started_at"`
	Harness      string    `json:"harness"`
	Machine      string    `json:"machine"`
	SessionID    string    `json:"session_id"`
	Model        string    `json:"model"`
	ToolName     string    `json:"tool_name"`
	InputTokens  int64     `json:"input_tokens"`
	OutputTokens int64     `json:"output_tokens"`
	Internal     bool      `json:"internal"`
}

type Source struct {
	Harness string `json:"harness"`
	Machine string `json:"machine"`
}

type Filter struct {
	TraceID string
	AgentID string
	Harness string
	Machine string
	Limit   int
}

type Store struct {
	Pool    *pgxpool.Pool
	Machine string
}

const insertSpan = `
INSERT INTO actors.spans (span_id, trace_id, parent_span_id, name, kind, status, duration_ms, tokens, attributes, started_at,
  harness, machine, session_id, model, tool_name, input_tokens, output_tokens, internal)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
ON CONFLICT (span_id) DO NOTHING`

func (s Store) Save(ctx context.Context, spans []Span) error {
	if len(spans) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, span := range spans {
		tokens := min(span.InputTokens+span.OutputTokens, math.MaxInt32)
		batch.Queue(insertSpan, span.SpanID, span.TraceID, span.ParentSpanID, span.Name, span.Kind, span.Status,
			span.DurationMs, int32(tokens), span.Attributes, span.StartedAt, span.Harness, span.Machine, span.SessionID,
			span.Model, span.ToolName, span.InputTokens, span.OutputTokens, span.Internal)
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, batch).Close()
	})
}

const spanColumns = `
SELECT span_id, trace_id, parent_span_id, agent_id::text, run_id::text, name, kind, status, duration_ms, tokens, attributes, started_at,
  harness, COALESCE(NULLIF(machine, ''), CASE WHEN harness = 'flockr' THEN $1 ELSE '' END) AS machine,
  session_id, model, tool_name, input_tokens, output_tokens, internal
FROM actors.spans `

func (s Store) List(ctx context.Context, f Filter) ([]TraceSpan, error) {
	var rows pgx.Rows
	var err error
	switch {
	case f.TraceID != "":
		rows, err = s.Pool.Query(ctx, spanColumns+`WHERE trace_id = $2 ORDER BY started_at ASC`, s.Machine, f.TraceID)
	case f.AgentID != "":
		rows, err = s.Pool.Query(ctx, spanColumns+`WHERE agent_id = $2::uuid ORDER BY started_at DESC LIMIT 100`, s.Machine, f.AgentID)
	default:
		limit := f.Limit
		if limit <= 0 {
			limit = defaultTraces
		}
		rows, err = s.Pool.Query(ctx, spanColumns+`
WHERE NOT internal AND trace_id IN (
  SELECT trace_id FROM actors.spans
  WHERE NOT internal AND ($2 = '' OR harness = $2)
    AND ($3 = '' OR machine = $3 OR (machine = '' AND harness = 'flockr' AND $3 = $1))
  GROUP BY trace_id ORDER BY MAX(started_at) DESC LIMIT $4
)
ORDER BY started_at DESC`, s.Machine, f.Harness, f.Machine, min(limit, maxTraces))
	}
	if err != nil {
		return nil, err
	}
	spans, err := pgx.CollectRows(rows, pgx.RowToStructByPos[TraceSpan])
	if err != nil {
		return nil, err
	}
	for i := range spans {
		spans[i].fillOwn()
	}
	return spans, nil
}

func (t *TraceSpan) fillOwn() {
	if t.Harness != "flockr" || t.Model != "" || t.ToolName != "" {
		return
	}
	attrs := map[string]any{}
	if json.Unmarshal(t.Attributes, &attrs) != nil {
		return
	}
	f := Normalise(nil, attrs)
	t.Model, t.ToolName = f.Model, f.ToolName
	if name, isTool := strings.CutPrefix(t.Name, "tool."); isTool {
		t.ToolName = name
	}
	t.InputTokens, t.OutputTokens = f.InputTokens, f.OutputTokens
}

func (s Store) Sources(ctx context.Context) ([]Source, error) {
	rows, err := s.Pool.Query(ctx, `
SELECT DISTINCT harness, COALESCE(NULLIF(machine, ''), CASE WHEN harness = 'flockr' THEN $1 ELSE '' END) AS machine
FROM actors.spans ORDER BY 1, 2`, s.Machine)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Source])
}
