package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	decisionMaxWait                = 24 * time.Hour
	decisionMaxWaitWithoutProgress = 50 * time.Second
	decisionMaxDiagramBytes        = 256 * 1024
	decisionsEvent                 = `{"topic":"decisions"}`

	mcpDecisionSentence = "To ask the person something only they can decide, call decision_ask, then decision_answer to wait for their choice."

	decisionAskDescription = "Ask the person who runs this Flockr a question. It appears in their Decision Inbox as buttons, one per option. " +
		"Use it only for what a person must decide, and look up everything else yourself. Returns the decision id at once; pass it to decision_answer to get their choice. " +
		"Keep working on everything that does not depend on the answer. Never resolve your own question. " +
		"The inbox does not record who pressed the button, so an answer is a choice, not proof of approval: " +
		"before a delete, a payment or a message to people, still confirm with the person directly."

	decisionAnswerDescription = "Get the person's answer to a question filed with decision_ask. By default this call stays open until they answer, which can take hours, and returns the moment they do. " +
		"If your client moves long calls to the background, start it once and carry on with other work. " +
		"Returns status resolved with the chosen option and the time, or status open when the time limit passes: call it again with the same id. " +
		"If the call fails or the server is not connected, Flockr is probably restarting and the question is still there: do not ask it again and do not give up. " +
		"Start a one minute timer in the background, call again with the same id when it ends, and repeat until you have the answer. " +
		"Never resolve the question yourself. Before a delete, a payment or a message to people, still confirm with the person directly."
)

var decisionHeartbeat = 30 * time.Second

var errDecisionNotFound = errors.New("decision not found")

func decisionToolDefs() []map[string]any {
	return []map[string]any{
		{
			"name":        "decision_ask",
			"description": decisionAskDescription,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":   map[string]any{"type": "string", "description": "The question in one short line"},
					"context": map[string]any{"type": "string", "description": "What the person needs to know to choose, in plain words: who is asking, what each option means and your recommendation"},
					"options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 2, "description": "The choices, each a short button label"},
					"diagram": map[string]any{"type": "string", "description": "Optional, only for complex decisions where a visual helps. A self-contained static HTML/CSS/SVG diagram (up to 256 KB), rendered in a sandboxed iframe with no JavaScript"},
				},
				"required": []string{"title", "context", "options"},
			},
		},
		{
			"name":        "decision_answer",
			"description": decisionAnswerDescription,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":           map[string]any{"type": "string", "description": "The id decision_ask returned"},
					"wait_seconds": map[string]any{"type": "number", "description": "Longest time to wait. Leave out to wait as long as possible (24 hours, or 50 seconds for a client that takes no progress updates). 0 only looks"},
				},
				"required": []string{"id"},
			},
			"annotations": map[string]any{"readOnlyHint": true},
		},
	}
}

type decisionResult struct {
	ID         string          `json:"id"`
	Status     string          `json:"status"`
	Title      string          `json:"title"`
	Options    json.RawMessage `json:"options"`
	Chosen     string          `json:"chosen,omitempty"`
	ResolvedAt *time.Time      `json:"resolved_at,omitempty"`
	Next       string          `json:"next,omitempty"`
}

func formatDecision(item sqlcgen.WorkDecision, next string) string {
	return formatMCPValue(decisionResult{
		ID:         item.ID,
		Status:     item.Status,
		Title:      item.Title,
		Options:    item.Options,
		Chosen:     item.Chosen,
		ResolvedAt: item.ResolvedAt,
		Next:       next,
	})
}

func (s *Server) createDecision(ctx context.Context, issueID, runID, title, details string, options []string, diagram string) (sqlcgen.WorkDecision, error) {
	if len(diagram) > decisionMaxDiagramBytes {
		return sqlcgen.WorkDecision{}, fmt.Errorf("diagram exceeds maximum size of %d bytes", decisionMaxDiagramBytes)
	}
	raw, err := json.Marshal(options)
	if err != nil {
		return sqlcgen.WorkDecision{}, err
	}
	optional := func(id string) *string {
		if id == "" {
			return nil
		}
		return &id
	}
	return s.PG.CreateDecision(ctx, sqlcgen.CreateDecisionParams{
		ID:      uuid.NewString(),
		IssueID: optional(issueID),
		RunID:   optional(runID),
		Title:   title,
		Context: details,
		Options: raw,
		Diagram: strings.TrimSpace(diagram),
	})
}

func (s *Server) getDecision(ctx context.Context, id string) (sqlcgen.WorkDecision, error) {
	parsed, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return sqlcgen.WorkDecision{}, errDecisionNotFound
	}
	item, err := s.PG.GetDecision(ctx, parsed.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return item, errDecisionNotFound
	}
	return item, err
}

func (s *Server) execDecisionAsk(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var in struct {
		Title   string   `json:"title"`
		Context string   `json:"context"`
		Options []string `json:"options"`
		Diagram string   `json:"diagram"`
	}
	if err := json.Unmarshal(rawArgs, &in); err != nil {
		return "", err
	}
	options := make([]string, 0, len(in.Options))
	for _, option := range in.Options {
		if option = strings.TrimSpace(option); option != "" {
			options = append(options, option)
		}
	}
	title, details := strings.TrimSpace(in.Title), strings.TrimSpace(in.Context)
	if title == "" || details == "" || len(options) < 2 {
		return "", fmt.Errorf("title, context and at least 2 options are required")
	}
	if s.PG == nil {
		return "", fmt.Errorf("DATABASE_URL is not configured")
	}
	item, err := s.createDecision(ctx, "", "", title, details, options, in.Diagram)
	if err != nil {
		return "", err
	}
	return formatDecision(item, "Call decision_answer with this id to wait for the answer."), nil
}

func decisionWaitLimit(requestedSeconds *float64, reportsProgress bool) time.Duration {
	limit := decisionMaxWait
	if !reportsProgress {
		limit = decisionMaxWaitWithoutProgress
	}
	if requestedSeconds == nil {
		return limit
	}
	seconds := math.Min(math.Max(*requestedSeconds, 0), limit.Seconds())
	return time.Duration(seconds * float64(time.Second))
}

func (s *Server) execDecisionAnswer(ctx context.Context, rawArgs json.RawMessage, stream *mcpToolStream) (string, error) {
	var in struct {
		ID          string   `json:"id"`
		WaitSeconds *float64 `json:"wait_seconds"`
	}
	if err := json.Unmarshal(rawArgs, &in); err != nil {
		return "", err
	}
	if s.PG == nil {
		return "", fmt.Errorf("DATABASE_URL is not configured")
	}
	item, err := s.waitForDecision(ctx, in.ID, decisionWaitLimit(in.WaitSeconds, stream.reportsProgress()), stream)
	if err != nil {
		return "", err
	}
	if item.Status == "open" {
		return formatDecision(item, "Still open. Call decision_answer again with this id to keep waiting."), nil
	}
	return formatDecision(item, ""), nil
}

func (s *Server) waitForDecision(ctx context.Context, id string, limit time.Duration, stream *mcpToolStream) (sqlcgen.WorkDecision, error) {
	events := s.events.Subscribe()
	defer s.events.Unsubscribe(events)
	item, err := s.getDecision(ctx, id)
	if err != nil || item.Status != "open" || limit <= 0 {
		return item, err
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	heartbeat := time.NewTicker(decisionHeartbeat)
	defer heartbeat.Stop()
	message := fmt.Sprintf("Waiting for an answer to %q", item.Title)
	stream.progress(message)
	for {
		select {
		case <-ctx.Done():
			return item, ctx.Err()
		case <-deadline.C:
			return s.getDecision(ctx, id)
		case <-heartbeat.C:
			stream.progress(message)
		case event := <-events:
			if event != decisionsEvent {
				continue
			}
		}
		latest, err := s.getDecision(ctx, id)
		if errors.Is(err, errDecisionNotFound) {
			return item, err
		}
		if err == nil && latest.Status != "open" {
			return latest, nil
		}
	}
}

type mcpToolStream struct {
	w     http.ResponseWriter
	token json.RawMessage
	sent  int
}

func newMCPToolStream(w http.ResponseWriter, params json.RawMessage) *mcpToolStream {
	var in struct {
		Meta struct {
			ProgressToken json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	}
	_ = json.Unmarshal(params, &in)
	if string(in.Meta.ProgressToken) == "null" {
		in.Meta.ProgressToken = nil
	}
	return &mcpToolStream{w: w, token: in.Meta.ProgressToken}
}

func (t *mcpToolStream) reportsProgress() bool { return len(t.token) > 0 }

func (t *mcpToolStream) progress(message string) {
	if !t.reportsProgress() {
		return
	}
	if t.sent == 0 {
		t.w.Header().Set("Content-Type", "text/event-stream")
		t.w.Header().Set("Cache-Control", "no-cache")
		t.w.Header().Set("X-Accel-Buffering", "no")
		t.w.WriteHeader(http.StatusOK)
	}
	t.sent++
	t.write(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/progress",
		"params":  map[string]any{"progressToken": t.token, "progress": t.sent, "message": message},
	})
}

func (t *mcpToolStream) finish(response map[string]any) {
	if t.sent == 0 {
		writeJSON(t.w, http.StatusOK, response)
		return
	}
	t.write(response)
}

func (t *mcpToolStream) write(message map[string]any) {
	raw, err := json.Marshal(message)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(t.w, "event: message\ndata: %s\n\n", raw)
	_ = http.NewResponseController(t.w).Flush()
}
