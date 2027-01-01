package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	decisionMaxWait                = 24 * time.Hour
	decisionMaxWaitWithoutProgress = 50 * time.Second
	decisionMaxDiagramBytes        = 256 * 1024
	decisionMaxTitleRunes          = 80
	decisionMaxSummaryRunes        = 140
	decisionMaxExternalWriteRunes  = 60
	decisionMaxRisksRunes          = 200
	decisionMaxUndoRunes           = 200
	decisionMaxOptionLabelRunes    = 40
	decisionMaxOptionDoesRunes     = 90
	decisionMaxOptionFollowsRunes  = 240
	decisionsEvent                 = `{"topic":"decisions"}`

	mcpDecisionSentence = "To ask the person something only they can decide, call decision_ask, then decision_answer to wait for their choice."

	decisionAskDescription = "Ask the person who runs this Flockr a question. It appears in their Decision Inbox as buttons, one per option, written so they can decide in 10 seconds by sight or voice. " +
		"Keep it short: one plain question, one sentence, everyday words, no code names, no task key in the title, a real number when there is one; the longer background goes in context. " +
		"Write title (the question, max 80 characters), summary (one sentence, max 140), external_write (required with a brief: the exact system or customer pages changed, such as Acme's HubSpot, or \"none\" if nothing outside changes, max 60), options (2 to 4 choices, each with label max 40, does max 90 and follows including cost, exactly one marked recommended: true and listed first), risks (what could go wrong, max 200) and undo (how to undo it, max 200). " +
		"The person sees title, summary, labels, does and external_write; follows, risks, undo, context and diagram stay closed under Details. " +
		"Use it only for what a person must decide, and look up everything else yourself. Returns the decision key (such as D-12) and id at once; pass either to decision_answer to get their choice. " +
		"Keep working on everything that does not depend on the answer. Never resolve your own question. " +
		"The inbox does not record who pressed the button, so an answer is a choice, not proof of approval: " +
		"before a delete, a payment or a message to people, still confirm with the person directly."

	decisionAnswerDescription = "Get the person's answer to a question filed with decision_ask. By default this call stays open until they answer, which can take hours, and returns the moment they do. " +
		"If your client moves long calls to the background, start it once and carry on with other work. " +
		"Returns status resolved with the chosen option and the time, or status open when the time limit passes: call it again with the same id or key. " +
		"If the call fails or the server is not connected, Flockr is probably restarting and the question is still there: do not ask it again and do not give up. " +
		"Start a one minute timer in the background, call again with the same id or key when it ends, and repeat until you have the answer. " +
		"Never resolve the question yourself. Before a delete, a payment or a message to people, still confirm with the person directly."
)

var decisionHeartbeat = 30 * time.Second

var errDecisionNotFound = errors.New("decision not found")

type DecisionOptionDetail struct {
	Label       string `json:"label"`
	Does        string `json:"does"`
	Follows     string `json:"follows"`
	Recommended bool   `json:"recommended,omitempty"`
	Destructive bool   `json:"destructive,omitempty"`
}

type DecisionBrief struct {
	Summary       string                 `json:"summary,omitempty"`
	ExternalWrite string                 `json:"external_write,omitempty"`
	Options       []DecisionOptionDetail `json:"options,omitempty"`
	Risks         string                 `json:"risks,omitempty"`
	Undo          string                 `json:"undo,omitempty"`
}

type Decision struct {
	Key        string         `json:"key"`
	Number     int32          `json:"number"`
	ID         string         `json:"id"`
	IssueID    *string        `json:"issue_id"`
	RunID      *string        `json:"run_id"`
	Title      string         `json:"title"`
	Context    string         `json:"context"`
	Options    []string       `json:"options"`
	Brief      *DecisionBrief `json:"brief,omitempty"`
	Chosen     string         `json:"chosen"`
	Status     string         `json:"status"`
	CreatedAt  time.Time      `json:"created_at"`
	ResolvedAt *time.Time     `json:"resolved_at"`
	Diagram    string         `json:"diagram"`
}

func formatDecisionKey(number int32) string {
	return fmt.Sprintf("D-%d", number)
}

func parseDecisionRef(raw string) (string, int32, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", 0, false
	}
	if parsed, err := uuid.Parse(trimmed); err == nil {
		return parsed.String(), 0, true
	}
	if len(trimmed) > 2 && (trimmed[0] == 'D' || trimmed[0] == 'd') && trimmed[1] == '-' {
		digits := trimmed[2:]
		n, err := strconv.ParseInt(digits, 10, 32)
		if err == nil && n > 0 && strconv.FormatInt(n, 10) == digits {
			return "", int32(n), true
		}
	}
	return "", 0, false
}

func toDecision(item sqlcgen.WorkDecision) Decision {
	options := []string{}
	if len(item.Options) > 0 {
		var parsed []string
		if err := json.Unmarshal(item.Options, &parsed); err == nil && parsed != nil {
			options = parsed
		}
	}
	var brief *DecisionBrief
	rawBrief := strings.TrimSpace(string(item.Brief))
	if rawBrief != "" && rawBrief != "null" && rawBrief != "{}" {
		var parsed DecisionBrief
		if err := json.Unmarshal(item.Brief, &parsed); err == nil {
			brief = &parsed
		}
	}
	return Decision{
		Key:        formatDecisionKey(item.Number),
		Number:     item.Number,
		ID:         item.ID,
		IssueID:    item.IssueID,
		RunID:      item.RunID,
		Title:      item.Title,
		Context:    item.Context,
		Options:    options,
		Brief:      brief,
		Chosen:     item.Chosen,
		Status:     item.Status,
		CreatedAt:  item.CreatedAt,
		ResolvedAt: item.ResolvedAt,
		Diagram:    item.Diagram,
	}
}

func toDecisions(items []sqlcgen.WorkDecision) []Decision {
	out := make([]Decision, len(items))
	for i, item := range items {
		out[i] = toDecision(item)
	}
	return out
}

func normalizeExternalWrite(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.EqualFold(trimmed, "none") {
		return "none"
	}
	return trimmed
}

func validateAndNormalizeBrief(brief *DecisionBrief) (*DecisionBrief, []string, error) {
	if brief == nil {
		return nil, nil, nil
	}
	normalized := DecisionBrief{
		Summary:       strings.TrimSpace(brief.Summary),
		ExternalWrite: normalizeExternalWrite(brief.ExternalWrite),
		Risks:         strings.TrimSpace(brief.Risks),
		Undo:          strings.TrimSpace(brief.Undo),
	}
	if normalized.Summary == "" && normalized.ExternalWrite == "" && len(brief.Options) == 0 && normalized.Risks == "" && normalized.Undo == "" {
		return nil, nil, nil
	}
	if normalized.ExternalWrite == "" {
		return nil, nil, fmt.Errorf("external_write is required in a brief: name the exact system or customer pages changed, or write \"none\"")
	}
	if utf8.RuneCountInString(normalized.Summary) > decisionMaxSummaryRunes {
		return nil, nil, fmt.Errorf("summary exceeds maximum length of %d characters", decisionMaxSummaryRunes)
	}
	if utf8.RuneCountInString(normalized.ExternalWrite) > decisionMaxExternalWriteRunes {
		return nil, nil, fmt.Errorf("external_write exceeds maximum length of %d characters", decisionMaxExternalWriteRunes)
	}
	if utf8.RuneCountInString(normalized.Risks) > decisionMaxRisksRunes {
		return nil, nil, fmt.Errorf("risks exceeds maximum length of %d characters", decisionMaxRisksRunes)
	}
	if utf8.RuneCountInString(normalized.Undo) > decisionMaxUndoRunes {
		return nil, nil, fmt.Errorf("undo exceeds maximum length of %d characters", decisionMaxUndoRunes)
	}
	if len(brief.Options) > 0 {
		if len(brief.Options) < 2 || len(brief.Options) > 4 {
			return nil, nil, fmt.Errorf("structured options must have between 2 and 4 choices")
		}
		if normalized.Summary == "" || normalized.Risks == "" || normalized.Undo == "" {
			return nil, nil, fmt.Errorf("summary, risks and undo are required with structured options")
		}
		opts := make([]DecisionOptionDetail, len(brief.Options))
		labels := make([]string, len(brief.Options))
		seen := make(map[string]struct{}, len(brief.Options))
		recommendedCount := 0
		for i, opt := range brief.Options {
			label := strings.TrimSpace(opt.Label)
			does := strings.TrimSpace(opt.Does)
			follows := strings.TrimSpace(opt.Follows)
			if label == "" || does == "" || follows == "" {
				return nil, nil, fmt.Errorf("option %d requires label, does and follows", i+1)
			}
			if utf8.RuneCountInString(label) > decisionMaxOptionLabelRunes {
				return nil, nil, fmt.Errorf("option %d label exceeds maximum length of %d characters", i+1, decisionMaxOptionLabelRunes)
			}
			if utf8.RuneCountInString(does) > decisionMaxOptionDoesRunes {
				return nil, nil, fmt.Errorf("option %d does exceeds maximum length of %d characters", i+1, decisionMaxOptionDoesRunes)
			}
			if utf8.RuneCountInString(follows) > decisionMaxOptionFollowsRunes {
				return nil, nil, fmt.Errorf("option %d follows exceeds maximum length of %d characters", i+1, decisionMaxOptionFollowsRunes)
			}
			lower := strings.ToLower(label)
			if _, exists := seen[lower]; exists {
				return nil, nil, fmt.Errorf("option labels must be unique: %q", label)
			}
			seen[lower] = struct{}{}
			if opt.Recommended {
				recommendedCount++
			}
			opts[i] = DecisionOptionDetail{
				Label:       label,
				Does:        does,
				Follows:     follows,
				Recommended: opt.Recommended,
				Destructive: opt.Destructive,
			}
			labels[i] = label
		}
		if recommendedCount != 1 || !opts[0].Recommended {
			return nil, nil, fmt.Errorf("exactly one option must be marked recommended and listed first")
		}
		normalized.Options = opts
		return &normalized, labels, nil
	}
	return &normalized, nil, nil
}

func decisionToolDefs() []map[string]any {
	return []map[string]any{
		{
			"name":        "decision_ask",
			"description": decisionAskDescription,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":          map[string]any{"type": "string", "description": "One plain question in everyday words, with no task key or code names (max 80 chars with a brief)"},
					"summary":        map[string]any{"type": "string", "description": "One plain sentence on what needs deciding, with a real number when there is one (max 140 chars)"},
					"external_write": map[string]any{"type": "string", "description": "Changes something outside? Required with a brief. Name the exact system or customer pages changed (such as Acme's HubSpot or customers' live pages), or write \"none\" if nothing outside changes (max 60 chars)"},
					"options": map[string]any{
						"type":        "array",
						"minItems":    2,
						"maxItems":    4,
						"description": "2 to 4 choices, recommended option first. Exactly one option must have recommended: true and be first.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"label":       map[string]any{"type": "string", "description": "Short button label (max 40 chars)"},
								"does":        map[string]any{"type": "string", "description": "What it does in one short plain line (max 90 chars)"},
								"follows":     map[string]any{"type": "string", "description": "What follows in one plain line, including any cost (max 240 chars)"},
								"recommended": map[string]any{"type": "boolean", "description": "Set true on exactly one option, which must be first"},
								"destructive": map[string]any{"type": "boolean", "description": "Set true only if this option deletes data or cannot be undone"},
							},
							"required": []string{"label", "does", "follows"},
						},
					},
					"risks":   map[string]any{"type": "string", "description": "What could go wrong, in plain words (max 200 chars)"},
					"undo":    map[string]any{"type": "string", "description": "How to undo it, in plain words (max 200 chars)"},
					"context": map[string]any{"type": "string", "description": "Optional longer background in clean markdown (headings, bold, lists, tables, links, code; no raw HTML), shown closed by default"},
					"diagram": map[string]any{"type": "string", "description": "Optional, only for complex decisions where a visual helps. A self-contained static HTML/CSS/SVG diagram (up to 256 KB), rendered in a sandboxed iframe with no JavaScript"},
				},
				"required": []string{"title", "summary", "external_write", "options", "risks", "undo"},
			},
		},
		{
			"name":        "decision_answer",
			"description": decisionAnswerDescription,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":           map[string]any{"type": "string", "description": "The decision key (such as D-12) or UUID returned by decision_ask"},
					"wait_seconds": map[string]any{"type": "number", "description": "Longest time to wait. Leave out to wait as long as possible (24 hours, or 50 seconds for a client that takes no progress updates). 0 only looks"},
				},
				"required": []string{"id"},
			},
			"annotations": map[string]any{"readOnlyHint": true},
		},
	}
}

type decisionResult struct {
	Key        string          `json:"key"`
	Number     int32           `json:"number"`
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
		Key:        formatDecisionKey(item.Number),
		Number:     item.Number,
		ID:         item.ID,
		Status:     item.Status,
		Title:      item.Title,
		Options:    item.Options,
		Chosen:     item.Chosen,
		ResolvedAt: item.ResolvedAt,
		Next:       next,
	})
}

func (s *Server) createDecision(ctx context.Context, issueID, runID, title, details string, options []string, brief *DecisionBrief, diagram string) (sqlcgen.WorkDecision, error) {
	if len(diagram) > decisionMaxDiagramBytes {
		return sqlcgen.WorkDecision{}, fmt.Errorf("diagram exceeds maximum size of %d bytes", decisionMaxDiagramBytes)
	}
	normalizedBrief, briefLabels, err := validateAndNormalizeBrief(brief)
	if err != nil {
		return sqlcgen.WorkDecision{}, err
	}
	cleanOptions := make([]string, 0, len(options))
	for _, option := range options {
		if option = strings.TrimSpace(option); option != "" {
			cleanOptions = append(cleanOptions, option)
		}
	}
	if len(briefLabels) > 0 {
		if len(cleanOptions) == 0 {
			cleanOptions = briefLabels
		} else {
			if len(cleanOptions) != len(briefLabels) {
				return sqlcgen.WorkDecision{}, fmt.Errorf("options must match brief option labels")
			}
			for i := range cleanOptions {
				if cleanOptions[i] != briefLabels[i] {
					return sqlcgen.WorkDecision{}, fmt.Errorf("options must match brief option labels")
				}
			}
		}
	}
	title = strings.TrimSpace(title)
	details = strings.TrimSpace(details)
	if normalizedBrief != nil && utf8.RuneCountInString(title) > decisionMaxTitleRunes {
		return sqlcgen.WorkDecision{}, fmt.Errorf("title exceeds maximum length of %d characters", decisionMaxTitleRunes)
	}
	if title == "" || len(cleanOptions) < 2 {
		return sqlcgen.WorkDecision{}, fmt.Errorf("title and at least 2 options are required")
	}
	raw, err := json.Marshal(cleanOptions)
	if err != nil {
		return sqlcgen.WorkDecision{}, err
	}
	var rawBrief []byte
	if normalizedBrief != nil {
		rawBrief, err = json.Marshal(normalizedBrief)
		if err != nil {
			return sqlcgen.WorkDecision{}, err
		}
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
		Brief:   rawBrief,
		Diagram: strings.TrimSpace(diagram),
	})
}

func (s *Server) getDecision(ctx context.Context, ref string) (sqlcgen.WorkDecision, error) {
	id, number, ok := parseDecisionRef(ref)
	if !ok {
		return sqlcgen.WorkDecision{}, errDecisionNotFound
	}
	var (
		item sqlcgen.WorkDecision
		err  error
	)
	if id != "" {
		item, err = s.PG.GetDecision(ctx, id)
	} else {
		item, err = s.PG.GetDecisionByNumber(ctx, number)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return item, errDecisionNotFound
	}
	return item, err
}

func mergeBriefFields(base *DecisionBrief, summary, externalWrite, risks, undo string) *DecisionBrief {
	if base == nil && strings.TrimSpace(summary) == "" && strings.TrimSpace(externalWrite) == "" && strings.TrimSpace(risks) == "" && strings.TrimSpace(undo) == "" {
		return nil
	}
	out := DecisionBrief{}
	if base != nil {
		out = *base
	}
	if strings.TrimSpace(out.Summary) == "" {
		out.Summary = summary
	}
	if strings.TrimSpace(out.ExternalWrite) == "" {
		out.ExternalWrite = externalWrite
	}
	if strings.TrimSpace(out.Risks) == "" {
		out.Risks = risks
	}
	if strings.TrimSpace(out.Undo) == "" {
		out.Undo = undo
	}
	return &out
}

func (s *Server) execDecisionAsk(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	var in struct {
		Title         string          `json:"title"`
		Summary       string          `json:"summary"`
		ExternalWrite string          `json:"external_write"`
		Risks         string          `json:"risks"`
		Undo          string          `json:"undo"`
		Context       string          `json:"context"`
		Options       json.RawMessage `json:"options"`
		Brief         *DecisionBrief  `json:"brief"`
		Diagram       string          `json:"diagram"`
	}
	if err := json.Unmarshal(rawArgs, &in); err != nil {
		return "", err
	}
	title, details := strings.TrimSpace(in.Title), strings.TrimSpace(in.Context)
	rawOptions := strings.TrimSpace(string(in.Options))
	if rawOptions == "" || rawOptions == "null" {
		return "", fmt.Errorf("title, context and at least 2 options are required")
	}
	var (
		options []string
		brief   *DecisionBrief
	)
	var legacyOptions []string
	if err := json.Unmarshal(in.Options, &legacyOptions); err == nil {
		options = make([]string, 0, len(legacyOptions))
		for _, option := range legacyOptions {
			if option = strings.TrimSpace(option); option != "" {
				options = append(options, option)
			}
		}
		brief = mergeBriefFields(in.Brief, in.Summary, in.ExternalWrite, in.Risks, in.Undo)
		hasSummary := brief != nil && strings.TrimSpace(brief.Summary) != ""
		if title == "" || (details == "" && !hasSummary) || len(options) < 2 {
			return "", fmt.Errorf("title, context and at least 2 options are required")
		}
	} else {
		var detailedOptions []DecisionOptionDetail
		if err := json.Unmarshal(in.Options, &detailedOptions); err != nil {
			return "", fmt.Errorf("options must be a list of option objects or label strings")
		}
		brief = mergeBriefFields(in.Brief, in.Summary, in.ExternalWrite, in.Risks, in.Undo)
		if brief == nil {
			brief = &DecisionBrief{}
		}
		brief.Options = detailedOptions
		if title == "" {
			return "", fmt.Errorf("title is required")
		}
		normalized, labels, err := validateAndNormalizeBrief(brief)
		if err != nil {
			return "", err
		}
		brief = normalized
		options = labels
	}
	if s.PG == nil {
		return "", fmt.Errorf("DATABASE_URL is not configured")
	}
	item, err := s.createDecision(ctx, "", "", title, details, options, brief, in.Diagram)
	if err != nil {
		return "", err
	}
	return formatDecision(item, fmt.Sprintf("Call decision_answer with %s (or this id) to wait for the answer.", formatDecisionKey(item.Number))), nil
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
		return formatDecision(item, fmt.Sprintf("Still open. Call decision_answer again with %s (or this id) to keep waiting.", formatDecisionKey(item.Number))), nil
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
