package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

type decisionReply struct {
	Key        string     `json:"key"`
	Number     int32      `json:"number"`
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	Title      string     `json:"title"`
	Options    []string   `json:"options"`
	Chosen     string     `json:"chosen"`
	ResolvedAt *time.Time `json:"resolved_at"`
	Next       string     `json:"next"`
}

type mcpToolReply struct {
	contentType string
	progress    []float64
	isError     bool
	text        string
}

func (r mcpToolReply) decision(t *testing.T) decisionReply {
	t.Helper()
	var out decisionReply
	if r.isError {
		t.Fatalf("tool failed: %s", r.text)
	}
	if err := json.Unmarshal([]byte(r.text), &out); err != nil {
		t.Fatalf("tool returned %q: %v", r.text, err)
	}
	return out
}

func decisionServer(t *testing.T) (*issueAPI, *httptest.Server) {
	t.Helper()
	a := openIssueAPI(t, freshIssueDatabase(t))
	ts := httptest.NewServer(a.srv.Handler())
	t.Cleanup(ts.Close)
	return a, ts
}

func callMCPTool(ctx context.Context, baseURL, name string, args map[string]any, progressToken any) (mcpToolReply, error) {
	params := map[string]any{"name": name, "arguments": args}
	if progressToken != nil {
		params["_meta"] = map[string]any{"progressToken": progressToken}
	}
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/mcp", strings.NewReader(string(raw)))
	if err != nil {
		return mcpToolReply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return mcpToolReply{}, err
	}
	defer res.Body.Close()
	out := mcpToolReply{contentType: res.Header.Get("Content-Type")}
	lines := bufio.NewScanner(res.Body)
	for lines.Scan() {
		line := strings.TrimPrefix(lines.Text(), "data: ")
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var msg struct {
			Method string `json:"method"`
			Params struct {
				ProgressToken any     `json:"progressToken"`
				Progress      float64 `json:"progress"`
			} `json:"params"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			return out, err
		}
		if msg.Method == "notifications/progress" && msg.Params.ProgressToken == progressToken {
			out.progress = append(out.progress, msg.Params.Progress)
		}
		if len(msg.Result.Content) > 0 {
			out.isError = msg.Result.IsError
			out.text = msg.Result.Content[0].Text
		}
	}
	return out, lines.Err()
}

func mustCallMCPTool(t *testing.T, baseURL, name string, args map[string]any, progressToken any) mcpToolReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := callMCPTool(ctx, baseURL, name, args, progressToken)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func askDecision(t *testing.T, baseURL string) decisionReply {
	t.Helper()
	return mustCallMCPTool(t, baseURL, "decision_ask", map[string]any{
		"title":   "Which colour?",
		"context": "The button needs one.",
		"options": []string{"Red", " Blue "},
	}, nil).decision(t)
}

func resolveDecision(t *testing.T, baseURL, id, chosen string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"chosen": chosen})
	res, err := http.Post(baseURL+"/api/v1/decisions/"+id+"/resolve", "application/json", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("resolve returned %d", res.StatusCode)
	}
}

func waitForSubscribers(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.events.mu.Lock()
		got := len(s.events.subs)
		s.events.mu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d waiting calls, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func setDecisionHeartbeat(t *testing.T, every time.Duration) {
	t.Helper()
	before := decisionHeartbeat
	decisionHeartbeat = every
	t.Cleanup(func() { decisionHeartbeat = before })
}

func TestDecisionAskFilesAnOpenDecision(t *testing.T) {
	a, ts := decisionServer(t)
	asked := askDecision(t, ts.URL)
	if asked.Key != "D-1" || asked.Number != 1 {
		t.Fatalf("unexpected key/number: %+v", asked)
	}
	if asked.Status != "open" || asked.Chosen != "" || !strings.Contains(asked.Next, "decision_answer") || !strings.Contains(asked.Next, "D-1") {
		t.Fatalf("unexpected reply: %+v", asked)
	}
	if len(asked.Options) != 2 || asked.Options[0] != "Red" || asked.Options[1] != "Blue" {
		t.Fatalf("unexpected options: %+v", asked.Options)
	}
	stored, err := a.srv.PG.GetDecision(context.Background(), asked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Number != 1 || stored.Title != "Which colour?" || stored.Context != "The button needs one." || string(stored.Options) != `["Red", "Blue"]` || len(stored.Brief) != 0 || stored.RunID != nil || stored.Diagram != "" {
		t.Fatalf("unexpected row: %+v options=%s brief=%s", stored, stored.Options, stored.Brief)
	}
}

func TestDecisionSequentialAndConcurrentNumbersAndBackfill(t *testing.T) {
	_, ts := decisionServer(t)
	first := askDecision(t, ts.URL)
	second := askDecision(t, ts.URL)
	if first.Key != "D-1" || first.Number != 1 || second.Key != "D-2" || second.Number != 2 {
		t.Fatalf("expected D-1 then D-2, got %+v and %+v", first, second)
	}

	const workers = 12
	results := make(chan decisionReply, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			out, err := callMCPTool(ctx, ts.URL, "decision_ask", map[string]any{
				"title":   "Concurrent question",
				"context": "Checking sequence uniqueness.",
				"options": []string{"One", "Two"},
			}, nil)
			if err != nil {
				errs <- err
				return
			}
			results <- out.decision(t)
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := map[int32]bool{first.Number: true, second.Number: true}
	for reply := range results {
		if reply.Number <= 0 || reply.Key != formatDecisionKey(reply.Number) {
			t.Fatalf("bad reply key/number: %+v", reply)
		}
		if seen[reply.Number] {
			t.Fatalf("duplicate decision number %d", reply.Number)
		}
		seen[reply.Number] = true
	}
	if len(seen) != workers+2 {
		t.Fatalf("got %d unique numbers, want %d", len(seen), workers+2)
	}

	ctx := context.Background()
	dsn := freshIssueDatabase(t)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, os.DirFS("../../pkg/db/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 11); err != nil {
		t.Fatal(err)
	}
	idOldest, idMiddle, idNewest := uuid.NewString(), uuid.NewString(), uuid.NewString()
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id string
		at time.Time
	}{
		{idNewest, base.Add(2 * time.Minute)},
		{idOldest, base},
		{idMiddle, base.Add(time.Minute)},
	} {
		if _, err := pool.Exec(ctx, "INSERT INTO work.decisions (id, title, context, options, created_at) VALUES ($1, 'old', 'ctx', '[\"A\",\"B\"]', $2)", row.id, row.at); err != nil {
			t.Fatal(err)
		}
	}

	migrated := openIssueAPI(t, dsn)
	for _, want := range []struct {
		id  string
		num int32
	}{
		{idOldest, 1},
		{idMiddle, 2},
		{idNewest, 3},
	} {
		row, err := migrated.srv.PG.GetDecision(ctx, want.id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Number != want.num {
			t.Fatalf("backfilled %s got number %d, want %d", want.id, row.Number, want.num)
		}
	}
	created, err := migrated.srv.createDecision(ctx, "", "", "Next", "ctx", []string{"Yes", "No"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if created.Number != 4 {
		t.Fatalf("post-backfill decision got number %d, want 4", created.Number)
	}
}

func TestDecisionLookupAndResolveByKeyAndUUID(t *testing.T) {
	a, ts := decisionServer(t)
	asked := askDecision(t, ts.URL)
	for _, ref := range []string{"D-1", "d-1", asked.ID} {
		status, body := a.call(http.MethodGet, "/api/v1/decisions/"+ref, "")
		var got decisionRowReply
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusOK || got.ID != asked.ID || got.Key != "D-1" || got.Number != 1 {
			t.Fatalf("GET %s returned %d: %s", ref, status, body)
		}
		looked := mustCallMCPTool(t, ts.URL, "decision_answer", map[string]any{"id": ref, "wait_seconds": 0}, "tok").decision(t)
		if looked.ID != asked.ID || looked.Key != "D-1" || looked.Status != "open" {
			t.Fatalf("decision_answer %s returned %+v", ref, looked)
		}
	}

	resolveStatus, resolveBody := a.call(http.MethodPost, "/api/v1/decisions/d-1/resolve", `{"chosen":"Blue"}`)
	var resolved decisionRowReply
	if err := json.Unmarshal(resolveBody, &resolved); err != nil {
		t.Fatal(err)
	}
	if resolveStatus != http.StatusOK || resolved.ID != asked.ID || resolved.Key != "D-1" || resolved.Status != "resolved" || resolved.Chosen != "Blue" {
		t.Fatalf("resolve d-1 returned %d: %s", resolveStatus, resolveBody)
	}

	for _, ref := range []string{"D-999999", "D-0", "d-abc", "D-01", uuid.NewString()} {
		if status, body := a.call(http.MethodGet, "/api/v1/decisions/"+ref, ""); status != http.StatusNotFound {
			t.Errorf("GET %s returned %d: %s", ref, status, body)
		}
		if status, body := a.call(http.MethodPost, "/api/v1/decisions/"+ref+"/resolve", `{"chosen":"Red"}`); status != http.StatusNotFound {
			t.Errorf("POST resolve %s returned %d: %s", ref, status, body)
		}
		out := mustCallMCPTool(t, ts.URL, "decision_answer", map[string]any{"id": ref}, "tok")
		if !out.isError || !strings.Contains(out.text, "decision not found") {
			t.Errorf("decision_answer %s returned %+v", ref, out)
		}
	}
}

func TestDecisionAskStructuredBriefAndValidation(t *testing.T) {
	a, ts := decisionServer(t)
	html := "<!doctype html><html><body><p>Diagram</p></body></html>"
	asked := mustCallMCPTool(t, ts.URL, "decision_ask", map[string]any{
		"title":          "Archive old HubSpot leads?",
		"summary":        "312 leads have not moved in 180 days. Archiving clears the sales board.",
		"external_write": "Acme's HubSpot",
		"options": []map[string]any{
			{
				"label":       "Archive leads",
				"does":        "Moves 312 leads into archived status.",
				"follows":     "Board shrinks by 312 rows, $0 cost.",
				"recommended": true,
			},
			{
				"label":       "Delete leads",
				"does":        "Permanently removes 312 lead records.",
				"follows":     "History is gone forever, $0 cost.",
				"destructive": true,
			},
			{
				"label":   "Leave alone",
				"does":    "Keeps all 312 leads active.",
				"follows": "No change to the board, $0 cost.",
			},
		},
		"risks":   "A slow buyer might still reply later.",
		"undo":    "Restore archived leads from HubSpot archive list.",
		"context": "## Details\n\nChecked last activity date.",
		"diagram": html,
	}, nil).decision(t)
	if asked.Key != "D-1" || asked.Number != 1 {
		t.Fatalf("unexpected key/number: %+v", asked)
	}
	wantLabels := []string{"Archive leads", "Delete leads", "Leave alone"}
	if len(asked.Options) != len(wantLabels) || asked.Options[0] != wantLabels[0] || asked.Options[1] != wantLabels[1] || asked.Options[2] != wantLabels[2] {
		t.Fatalf("MCP options mismatch: got %+v want %+v", asked.Options, wantLabels)
	}

	status, body := a.call(http.MethodGet, "/api/v1/decisions/D-1", "")
	var got decisionRowReply
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || got.Key != "D-1" || got.Diagram != html || got.Brief == nil {
		t.Fatalf("unexpected HTTP reply %d: %s", status, body)
	}
	if len(got.Options) != 3 || got.Options[0] != "Archive leads" || got.Brief.ExternalWrite != "Acme's HubSpot" || len(got.Brief.Options) != 3 || !got.Brief.Options[0].Recommended || !got.Brief.Options[1].Destructive {
		t.Fatalf("unexpected HTTP brief: %+v", got)
	}

	validOpts := func(opts ...map[string]any) []map[string]any { return opts }
	optA := map[string]any{"label": "A", "does": "Does A", "follows": "Follows A", "recommended": true}
	optB := map[string]any{"label": "B", "does": "Does B", "follows": "Follows B"}
	optC := map[string]any{"label": "C", "does": "Does C", "follows": "Follows C"}
	optD := map[string]any{"label": "D", "does": "Does D", "follows": "Follows D"}
	optE := map[string]any{"label": "E", "does": "Does E", "follows": "Follows E"}
	for name, args := range map[string]map[string]any{
		"missing recommended": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(map[string]any{"label": "A", "does": "d", "follows": "f"}, optB),
			"risks":          "R",
			"undo":           "U",
		},
		"multiple recommended": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(optA, map[string]any{"label": "B", "does": "d", "follows": "f", "recommended": true}),
			"risks":          "R",
			"undo":           "U",
		},
		"recommended not first": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(optB, optA),
			"risks":          "R",
			"undo":           "U",
		},
		"more than 4 options": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(optA, optB, optC, optD, optE),
			"risks":          "R",
			"undo":           "U",
		},
		"missing does": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(map[string]any{"label": "A", "follows": "f", "recommended": true}, optB),
			"risks":          "R",
			"undo":           "U",
		},
		"missing follows": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(map[string]any{"label": "A", "does": "d", "recommended": true}, optB),
			"risks":          "R",
			"undo":           "U",
		},
		"missing summary": {
			"title":          "Q",
			"external_write": "none",
			"options":        validOpts(optA, optB),
			"risks":          "R",
			"undo":           "U",
		},
		"missing risks": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(optA, optB),
			"undo":           "U",
		},
		"missing undo": {
			"title":          "Q",
			"summary":        "S",
			"external_write": "none",
			"options":        validOpts(optA, optB),
			"risks":          "R",
		},
	} {
		if out := mustCallMCPTool(t, ts.URL, "decision_ask", args, nil); !out.isError {
			t.Errorf("%s was accepted: %s", name, out.text)
		}
	}

	for _, tc := range []struct {
		name  string
		brief map[string]any
	}{
		{
			name: "omitted",
			brief: map[string]any{
				"summary": "S",
				"options": validOpts(optA, optB),
				"risks":   "R",
				"undo":    "U",
			},
		},
		{
			name: "whitespace",
			brief: map[string]any{
				"summary":        "S",
				"external_write": "   ",
				"options":        validOpts(optA, optB),
				"risks":          "R",
				"undo":           "U",
			},
		},
	} {
		mcpArgs := map[string]any{
			"title":   "Q",
			"summary": "S",
			"options": validOpts(optA, optB),
			"risks":   "R",
			"undo":    "U",
		}
		if ext, ok := tc.brief["external_write"]; ok {
			mcpArgs["external_write"] = ext
		}
		out := mustCallMCPTool(t, ts.URL, "decision_ask", mcpArgs, nil)
		if !out.isError || !strings.Contains(out.text, "external_write") || !strings.Contains(out.text, `"none"`) {
			t.Errorf("MCP missing external_write (%s): got %+v", tc.name, out)
		}
		reqBody, _ := json.Marshal(map[string]any{
			"title":   "Q",
			"options": []string{"A", "B"},
			"brief":   tc.brief,
		})
		httpStatus, httpBody := a.call(http.MethodPost, "/api/v1/decisions", string(reqBody))
		var httpErr struct {
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(httpBody, &httpErr); err != nil {
			t.Errorf("HTTP missing external_write (%s): bad JSON %d %s: %v", tc.name, httpStatus, httpBody, err)
			continue
		}
		if httpStatus != http.StatusBadRequest || !strings.Contains(httpErr.Detail, "external_write") || !strings.Contains(httpErr.Detail, `"none"`) {
			t.Errorf("HTTP missing external_write (%s): got %d %s", tc.name, httpStatus, httpBody)
		}
	}

	if open, err := a.srv.PG.ListOpenDecisions(context.Background()); err != nil || len(open) != 1 || open[0].Number != 1 {
		t.Fatalf("unexpected open decisions after rejected calls: %v %v", open, err)
	}

	for _, rawExt := range []string{"none", "None"} {
		noneAsked := mustCallMCPTool(t, ts.URL, "decision_ask", map[string]any{
			"title":          "Internal decision " + rawExt,
			"summary":        "S",
			"external_write": rawExt,
			"options":        validOpts(optA, optB),
			"risks":          "R",
			"undo":           "U",
		}, nil).decision(t)
		noneStatus, noneBody := a.call(http.MethodGet, "/api/v1/decisions/"+noneAsked.ID, "")
		var noneGot decisionRowReply
		if err := json.Unmarshal(noneBody, &noneGot); err != nil {
			t.Fatal(err)
		}
		if noneStatus != http.StatusOK || noneGot.Brief == nil || noneGot.Brief.ExternalWrite != "none" {
			t.Fatalf("external_write %q returned %d: %s", rawExt, noneStatus, noneBody)
		}
	}

	legacyAsked := askDecision(t, ts.URL)
	legacyStatus, legacyBody := a.call(http.MethodGet, "/api/v1/decisions/"+legacyAsked.ID, "")
	var legacyGot decisionRowReply
	if err := json.Unmarshal(legacyBody, &legacyGot); err != nil {
		t.Fatal(err)
	}
	if legacyStatus != http.StatusOK || legacyGot.Brief != nil {
		t.Fatalf("legacy decision returned %d: %s", legacyStatus, legacyBody)
	}

	if open, err := a.srv.PG.ListOpenDecisions(context.Background()); err != nil || len(open) != 4 || open[0].Number != legacyAsked.Number {
		t.Fatalf("unexpected open decisions: %v %v", open, err)
	}
}

func TestDecisionAskLimitsEachFieldOfABrief(t *testing.T) {
	_, ts := decisionServer(t)
	for _, tc := range []struct {
		field string
		limit int
	}{
		{"title", 80},
		{"summary", 140},
		{"external_write", 60},
		{"risks", 200},
		{"undo", 200},
		{"label", 40},
		{"does", 90},
	} {
		for _, length := range []int{tc.limit, tc.limit + 1} {
			first := map[string]any{"label": "A", "does": "d", "follows": "f", "recommended": true}
			args := map[string]any{
				"title":          "Q",
				"summary":        "S",
				"external_write": "none",
				"options":        []map[string]any{first, {"label": "B", "does": "d", "follows": "f"}},
				"risks":          "R",
				"undo":           "U",
			}
			target := args
			if tc.field == "label" || tc.field == "does" {
				target = first
			}
			target[tc.field] = strings.Repeat("é", length)
			out := mustCallMCPTool(t, ts.URL, "decision_ask", args, nil)
			if length == tc.limit {
				if out.isError {
					t.Errorf("%s at %d characters was refused: %s", tc.field, length, out.text)
				}
				continue
			}
			want := fmt.Sprintf("%s exceeds maximum length of %d characters", tc.field, tc.limit)
			if !out.isError || !strings.Contains(out.text, want) {
				t.Errorf("%s at %d characters: got %+v, want %q", tc.field, length, out, want)
			}
		}
	}
	long := mustCallMCPTool(t, ts.URL, "decision_ask", map[string]any{
		"title":   strings.Repeat("t", 300),
		"context": "c",
		"options": []string{strings.Repeat("a", 100), "B"},
	}, nil)
	if long.isError {
		t.Errorf("a long question without a brief was refused: %s", long.text)
	}
}

func TestDecisionAskStoresOptionalDiagramAndRejectsOversizedDiagram(t *testing.T) {
	a, ts := decisionServer(t)
	html := "<!doctype html><html><body><svg><rect width=\"10\" height=\"10\"/></svg></body></html>"
	asked := mustCallMCPTool(t, ts.URL, "decision_ask", map[string]any{
		"title":   "Pick a layout",
		"context": "Compare the two topologies.",
		"options": []string{"Single queue", "Split queue"},
		"diagram": "  " + html + "  ",
	}, nil).decision(t)
	stored, err := a.srv.PG.GetDecision(context.Background(), asked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Diagram != html {
		t.Fatalf("diagram mismatch: got %q want %q", stored.Diagram, html)
	}
	status, body := a.call(http.MethodGet, "/api/v1/decisions/"+asked.ID, "")
	var got decisionRowReply
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || got.Diagram != html {
		t.Fatalf("unexpected reply %d: %s", status, body)
	}
	oversized := strings.Repeat("a", decisionMaxDiagramBytes+1)
	if out := mustCallMCPTool(t, ts.URL, "decision_ask", map[string]any{
		"title":   "Too big",
		"context": "Should fail.",
		"options": []string{"A", "B"},
		"diagram": oversized,
	}, nil); !out.isError || !strings.Contains(out.text, "diagram exceeds maximum size") {
		t.Fatalf("oversized MCP diagram was not rejected: %+v", out)
	}
	reqBody, _ := json.Marshal(map[string]any{
		"title":   "Too big HTTP",
		"context": "Should fail.",
		"options": []string{"A", "B"},
		"diagram": oversized,
	})
	httpStatus, _ := a.call(http.MethodPost, "/api/v1/decisions", string(reqBody))
	if httpStatus != http.StatusBadRequest && httpStatus != http.StatusUnprocessableEntity {
		t.Fatalf("oversized HTTP diagram returned %d, want 400 or 422", httpStatus)
	}
	open, err := a.srv.PG.ListOpenDecisions(context.Background())
	if err != nil || len(open) != 1 || open[0].ID != asked.ID {
		t.Fatalf("unexpected open decisions: %v %v", open, err)
	}
}

func TestDecisionAskRefusesAnUnanswerableQuestion(t *testing.T) {
	a, ts := decisionServer(t)
	for name, args := range map[string]map[string]any{
		"no title":    {"title": " ", "context": "c", "options": []string{"A", "B"}},
		"no context":  {"title": "t", "context": "", "options": []string{"A", "B"}},
		"one option":  {"title": "t", "context": "c", "options": []string{"A", " "}},
		"no options":  {"title": "t", "context": "c"},
		"wrong shape": {"title": "t", "context": "c", "options": "A or B"},
	} {
		if out := mustCallMCPTool(t, ts.URL, "decision_ask", args, nil); !out.isError {
			t.Errorf("%s was accepted: %s", name, out.text)
		}
	}
	if open, err := a.srv.PG.ListOpenDecisions(context.Background()); err != nil || len(open) != 0 {
		t.Fatalf("refused questions reached the inbox: %v %v", open, err)
	}
}

func TestDecisionAnswerArrivesWhileWaiting(t *testing.T) {
	setDecisionHeartbeat(t, time.Hour)
	a, ts := decisionServer(t)
	for _, token := range []any{"tok-1", nil} {
		asked := askDecision(t, ts.URL)
		done := make(chan mcpToolReply, 1)
		go func() {
			out, err := callMCPTool(context.Background(), ts.URL, "decision_answer", map[string]any{"id": asked.ID}, token)
			if err != nil {
				t.Error(err)
			}
			done <- out
		}()
		waitForSubscribers(t, a.srv, 1)
		resolveDecision(t, ts.URL, asked.ID, "Blue")
		select {
		case out := <-done:
			got := out.decision(t)
			if got.Status != "resolved" || got.Chosen != "Blue" || got.ResolvedAt == nil {
				t.Fatalf("token %v: unexpected answer: %+v", token, got)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("token %v: the answer never reached the waiting call", token)
		}
		waitForSubscribers(t, a.srv, 0)
	}
}

func TestDecisionAnswerIgnoresOtherDecisions(t *testing.T) {
	setDecisionHeartbeat(t, time.Hour)
	a, ts := decisionServer(t)
	mine, other := askDecision(t, ts.URL), askDecision(t, ts.URL)
	done := make(chan mcpToolReply, 1)
	go func() {
		out, err := callMCPTool(context.Background(), ts.URL, "decision_answer", map[string]any{"id": mine.ID}, "tok")
		if err != nil {
			t.Error(err)
		}
		done <- out
	}()
	waitForSubscribers(t, a.srv, 1)
	resolveDecision(t, ts.URL, other.ID, "Red")
	select {
	case out := <-done:
		t.Fatalf("another decision ended the wait: %s", out.text)
	case <-time.After(200 * time.Millisecond):
	}
	resolveDecision(t, ts.URL, mine.ID, "Blue")
	if got := (<-done).decision(t); got.ID != mine.ID || got.Chosen != "Blue" {
		t.Fatalf("unexpected answer: %+v", got)
	}
}

func TestDecisionAnswerReturnsAtOnceWhenAlreadyResolved(t *testing.T) {
	_, ts := decisionServer(t)
	asked := askDecision(t, ts.URL)
	resolveDecision(t, ts.URL, asked.ID, "Red")
	out := mustCallMCPTool(t, ts.URL, "decision_answer", map[string]any{"id": asked.ID}, "tok")
	if got := out.decision(t); got.Status != "resolved" || got.Chosen != "Red" {
		t.Fatalf("unexpected answer: %+v", got)
	}
	if !strings.HasPrefix(out.contentType, "application/json") || len(out.progress) != 0 {
		t.Fatalf("a ready answer opened a stream: %s %v", out.contentType, out.progress)
	}
}

func TestDecisionAnswerReportsProgressThenStillOpen(t *testing.T) {
	setDecisionHeartbeat(t, 100*time.Millisecond)
	_, ts := decisionServer(t)
	asked := askDecision(t, ts.URL)
	out := mustCallMCPTool(t, ts.URL, "decision_answer", map[string]any{"id": asked.ID, "wait_seconds": 1}, "tok")
	if got := out.decision(t); got.Status != "open" || got.Chosen != "" || !strings.Contains(got.Next, "again") {
		t.Fatalf("unexpected answer: %+v", got)
	}
	if !strings.HasPrefix(out.contentType, "text/event-stream") || len(out.progress) < 3 {
		t.Fatalf("expected a stream with progress, got %s %v", out.contentType, out.progress)
	}
	for i := 1; i < len(out.progress); i++ {
		if out.progress[i] <= out.progress[i-1] {
			t.Fatalf("progress did not increase: %v", out.progress)
		}
	}
	looked := mustCallMCPTool(t, ts.URL, "decision_answer", map[string]any{"id": asked.ID, "wait_seconds": 0}, "tok")
	if got := looked.decision(t); got.Status != "open" || !strings.HasPrefix(looked.contentType, "application/json") {
		t.Fatalf("wait_seconds 0 did not return at once: %+v %s", got, looked.contentType)
	}
}

func TestDecisionAnswerWaitLimitDependsOnProgressSupport(t *testing.T) {
	seconds := func(n float64) *float64 { return &n }
	for _, tc := range []struct {
		requested *float64
		progress  bool
		want      time.Duration
	}{
		{nil, true, decisionMaxWait},
		{nil, false, decisionMaxWaitWithoutProgress},
		{seconds(90), true, 90 * time.Second},
		{seconds(90), false, decisionMaxWaitWithoutProgress},
		{seconds(1e12), true, decisionMaxWait},
		{seconds(-5), true, 0},
	} {
		if got := decisionWaitLimit(tc.requested, tc.progress); got != tc.want {
			t.Errorf("limit for %v progress=%v is %s, want %s", tc.requested, tc.progress, got, tc.want)
		}
	}
}

func TestDecisionAnswerFindsAnAnswerWhoseEventWasMissed(t *testing.T) {
	setDecisionHeartbeat(t, 100*time.Millisecond)
	a, ts := decisionServer(t)
	asked := askDecision(t, ts.URL)
	done := make(chan mcpToolReply, 1)
	go func() {
		out, err := callMCPTool(context.Background(), ts.URL, "decision_answer", map[string]any{"id": asked.ID}, "tok")
		if err != nil {
			t.Error(err)
		}
		done <- out
	}()
	waitForSubscribers(t, a.srv, 1)
	if _, err := a.pool.Exec(context.Background(), "UPDATE work.decisions SET chosen = 'Red', status = 'resolved', resolved_at = NOW() WHERE id = $1", asked.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if got := out.decision(t); got.Chosen != "Red" {
			t.Fatalf("unexpected answer: %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the heartbeat did not re-read the decision")
	}
}

func TestDecisionAnswerRefusesAnUnknownID(t *testing.T) {
	_, ts := decisionServer(t)
	for _, id := range []string{uuid.NewString(), "not-an-id", ""} {
		out := mustCallMCPTool(t, ts.URL, "decision_answer", map[string]any{"id": id}, "tok")
		if !out.isError || !strings.Contains(out.text, "not found") {
			t.Errorf("id %q: unexpected reply: %+v", id, out)
		}
	}
}

func TestDecisionAnswerStopsWhenTheClientDisconnects(t *testing.T) {
	setDecisionHeartbeat(t, time.Hour)
	a, ts := decisionServer(t)
	for _, token := range []any{"tok", nil} {
		asked := askDecision(t, ts.URL)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = callMCPTool(ctx, ts.URL, "decision_answer", map[string]any{"id": asked.ID}, token)
		}()
		waitForSubscribers(t, a.srv, 1)
		cancel()
		<-done
		waitForSubscribers(t, a.srv, 0)
		resolveDecision(t, ts.URL, asked.ID, "Blue")
		again := mustCallMCPTool(t, ts.URL, "decision_answer", map[string]any{"id": asked.ID}, token)
		if got := again.decision(t); got.Chosen != "Blue" {
			t.Fatalf("token %v: the answer was lost after a disconnect: %+v", token, got)
		}
	}
}

func TestGetDecisionReadsAResolvedDecision(t *testing.T) {
	a, ts := decisionServer(t)
	asked := askDecision(t, ts.URL)
	resolveDecision(t, ts.URL, asked.ID, "Blue")
	status, body := a.call(http.MethodGet, "/api/v1/decisions/"+asked.ID, "")
	var got decisionRowReply
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || got.ID != asked.ID || got.Key != "D-1" || got.Number != 1 || got.Status != "resolved" || got.Chosen != "Blue" {
		t.Fatalf("unexpected reply %d: %s", status, body)
	}
	for _, id := range []string{uuid.NewString(), "not-an-id"} {
		if status, body := a.call(http.MethodGet, "/api/v1/decisions/"+id, ""); status != http.StatusNotFound {
			t.Errorf("id %q returned %d: %s", id, status, body)
		}
	}
}

type decisionRowReply struct {
	Key     string         `json:"key"`
	Number  int32          `json:"number"`
	ID      string         `json:"id"`
	Status  string         `json:"status"`
	Chosen  string         `json:"chosen"`
	Options []string       `json:"options"`
	Brief   *DecisionBrief `json:"brief"`
	Diagram string         `json:"diagram"`
}
