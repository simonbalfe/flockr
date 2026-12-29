package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"
	"github.com/simonbalfe/flockr/internal/objvfs"
)

type SpanRow struct {
	TraceID        string    `parquet:"trace_id"`
	SpanID         string    `parquet:"span_id"`
	ParentSpanID   string    `parquet:"parent_span_id"`
	RunID          string    `parquet:"run_id"`
	AgentID        string    `parquet:"agent_id"`
	Name           string    `parquet:"name"`
	Kind           string    `parquet:"kind"`
	Status         string    `parquet:"status"`
	StartedAt      time.Time `parquet:"started_at"`
	EndedAt        time.Time `parquet:"ended_at"`
	DurationMs     int64     `parquet:"duration_ms"`
	Tokens         int32     `parquet:"tokens"`
	AttributesJSON string    `parquet:"attributes_json"`
	Harness        string    `parquet:"harness"`
	Machine        string    `parquet:"machine"`
	SessionID      string    `parquet:"session_id"`
	Model          string    `parquet:"model"`
	ToolName       string    `parquet:"tool_name"`
	InputTokens    int64     `parquet:"input_tokens"`
	OutputTokens   int64     `parquet:"output_tokens"`
}

type FlushResult struct {
	Exported int      `json:"exported"`
	Files    []string `json:"files"`
	Pruned   int64    `json:"pruned"`
}

type ParquetExporter struct {
	Pool         *pgxpool.Pool
	Store        objvfs.ObjectStore
	Prefix       string
	BatchSize    int
	MaxBatches   int
	Retention    time.Duration
	Interval     time.Duration
	InitialDelay time.Duration

	flushMu sync.Mutex
	mu      sync.Mutex
	stopCh  chan struct{}
	doneCh  chan struct{}
	started bool
}

func NewParquetExporter(pool *pgxpool.Pool, store objvfs.ObjectStore) *ParquetExporter {
	return &ParquetExporter{
		Pool:         pool,
		Store:        store,
		Prefix:       "otel/spans",
		BatchSize:    5000,
		MaxBatches:   20,
		Retention:    14 * 24 * time.Hour,
		Interval:     5 * time.Minute,
		InitialDelay: 15 * time.Second,
	}
}

func (e *ParquetExporter) Start(ctx context.Context) {
	if e == nil || e.Pool == nil || e.Store == nil {
		return
	}
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.stopCh = make(chan struct{})
	e.doneCh = make(chan struct{})
	stopCh := e.stopCh
	doneCh := e.doneCh
	e.mu.Unlock()

	initialDelay := e.InitialDelay
	if initialDelay <= 0 {
		initialDelay = 15 * time.Second
	}
	interval := e.Interval
	if interval <= 0 {
		interval = 5 * time.Minute
	}

	go func() {
		defer close(doneCh)
		initTimer := time.NewTimer(initialDelay)
		defer initTimer.Stop()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		runFlush := func(label string) {
			fctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			res, err := e.Flush(fctx)
			if err != nil {
				log.Printf("otel parquet %s flush error: %v", label, err)
				return
			}
			if res.Exported > 0 || res.Pruned > 0 {
				log.Printf("otel parquet %s flush: exported=%d files=%d pruned=%d", label, res.Exported, len(res.Files), res.Pruned)
			}
		}

		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-initTimer.C:
				runFlush("initial")
			case <-ticker.C:
				runFlush("periodic")
			}
		}
	}()
}

func (e *ParquetExporter) Stop(timeout time.Duration) {
	if e == nil {
		return
	}
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return
	}
	e.started = false
	close(e.stopCh)
	doneCh := e.doneCh
	e.mu.Unlock()

	<-doneCh

	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if res, err := e.Flush(ctx); err != nil {
		log.Printf("otel parquet shutdown flush error: %v", err)
	} else if res.Exported > 0 || res.Pruned > 0 {
		log.Printf("otel parquet shutdown flush: exported=%d files=%d pruned=%d", res.Exported, len(res.Files), res.Pruned)
	}
}

func (e *ParquetExporter) Flush(ctx context.Context) (FlushResult, error) {
	if e == nil || e.Pool == nil || e.Store == nil {
		return FlushResult{Files: []string{}}, nil
	}
	e.flushMu.Lock()
	defer e.flushMu.Unlock()

	batchSize := e.BatchSize
	if batchSize <= 0 {
		batchSize = 5000
	}
	maxBatches := e.MaxBatches
	if maxBatches <= 0 {
		maxBatches = 20
	}
	prefix := strings.Trim(strings.TrimSpace(e.Prefix), "/")
	if prefix == "" {
		prefix = "otel/spans"
	}

	result := FlushResult{Files: []string{}}
	for batch := 0; batch < maxBatches; batch++ {
		rows, err := e.fetchUnexported(ctx, batchSize)
		if err != nil {
			return result, err
		}
		if len(rows) == 0 {
			break
		}

		byDate := make(map[string][]SpanRow)
		for _, r := range rows {
			day := r.StartedAt.UTC().Format("2006-01-02")
			byDate[day] = append(byDate[day], r)
		}
		dates := make([]string, 0, len(byDate))
		for d := range byDate {
			dates = append(dates, d)
		}
		sort.Strings(dates)

		for _, day := range dates {
			dayRows := byDate[day]
			data, err := EncodeSpansParquet(dayRows)
			if err != nil {
				return result, fmt.Errorf("encode parquet (%s): %w", day, err)
			}
			key := fmt.Sprintf("%s/date=%s/spans-%d-%s.parquet", prefix, day, time.Now().UTC().UnixMilli(), randomShortID())
			if err := e.Store.Put(ctx, key, data); err != nil {
				return result, fmt.Errorf("upload parquet %s: %w", key, err)
			}

			ids := make([]string, len(dayRows))
			for i, r := range dayRows {
				ids[i] = r.SpanID
			}
			if _, err := e.Pool.Exec(ctx, `UPDATE actors.spans SET exported_at = NOW() WHERE span_id = ANY($1::text[])`, ids); err != nil {
				return result, fmt.Errorf("mark exported (%s): %w", key, err)
			}
			result.Exported += len(dayRows)
			result.Files = append(result.Files, key)
		}

		if len(rows) < batchSize {
			break
		}
	}

	retention := e.Retention
	if retention <= 0 {
		retention = 14 * 24 * time.Hour
	}
	tag, err := e.Pool.Exec(ctx,
		`DELETE FROM actors.spans WHERE exported_at IS NOT NULL AND started_at < NOW() - ($1::bigint * INTERVAL '1 second')`,
		int64(retention.Seconds()),
	)
	if err != nil {
		return result, fmt.Errorf("prune expired spans: %w", err)
	}
	result.Pruned = tag.RowsAffected()
	steps, err := e.Pool.Exec(ctx, `DELETE FROM actors.spans WHERE internal AND started_at < NOW() - INTERVAL '1 day'`)
	if err != nil {
		return result, fmt.Errorf("prune internal spans: %w", err)
	}
	result.Pruned += steps.RowsAffected()
	return result, nil
}

func (e *ParquetExporter) fetchUnexported(ctx context.Context, limit int) ([]SpanRow, error) {
	pgRows, err := e.Pool.Query(ctx, `
		SELECT
			span_id,
			trace_id,
			parent_span_id,
			COALESCE(run_id::text, ''),
			COALESCE(agent_id::text, ''),
			name,
			kind,
			status,
			started_at,
			duration_ms,
			tokens,
			attributes::text,
			harness,
			machine,
			session_id,
			model,
			tool_name,
			input_tokens,
			output_tokens
		FROM actors.spans
		WHERE exported_at IS NULL AND NOT internal
		ORDER BY started_at ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("query unexported spans: %w", err)
	}
	defer pgRows.Close()

	out := make([]SpanRow, 0, min(limit, 256))
	for pgRows.Next() {
		var r SpanRow
		if err := pgRows.Scan(
			&r.SpanID,
			&r.TraceID,
			&r.ParentSpanID,
			&r.RunID,
			&r.AgentID,
			&r.Name,
			&r.Kind,
			&r.Status,
			&r.StartedAt,
			&r.DurationMs,
			&r.Tokens,
			&r.AttributesJSON,
			&r.Harness,
			&r.Machine,
			&r.SessionID,
			&r.Model,
			&r.ToolName,
			&r.InputTokens,
			&r.OutputTokens,
		); err != nil {
			return nil, fmt.Errorf("scan span row: %w", err)
		}
		r.StartedAt = r.StartedAt.UTC()
		dur := r.DurationMs
		if dur < 0 {
			dur = 0
		}
		r.EndedAt = r.StartedAt.Add(time.Duration(dur) * time.Millisecond)
		out = append(out, r)
	}
	if err := pgRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate unexported spans: %w", err)
	}
	return out, nil
}

func EncodeSpansParquet(rows []SpanRow) ([]byte, error) {
	var buf bytes.Buffer
	writer := parquet.NewGenericWriter[SpanRow](&buf, parquet.Compression(&parquet.Snappy))
	if len(rows) > 0 {
		if _, err := writer.Write(rows); err != nil {
			_ = writer.Close()
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func randomShortID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}
