package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type decisionReply struct {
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
	if asked.Status != "open" || asked.Chosen != "" || !strings.Contains(asked.Next, "decision_answer") {
		t.Fatalf("unexpected reply: %+v", asked)
	}
	stored, err := a.srv.PG.GetDecision(context.Background(), asked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Title != "Which colour?" || stored.Context != "The button needs one." || string(stored.Options) != `["Red", "Blue"]` || stored.RunID != nil || stored.Diagram != "" {
		t.Fatalf("unexpected row: %+v options=%s", stored, stored.Options)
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
	if status != http.StatusOK || got.ID != asked.ID || got.Status != "resolved" || got.Chosen != "Blue" {
		t.Fatalf("unexpected reply %d: %s", status, body)
	}
	for _, id := range []string{uuid.NewString(), "not-an-id"} {
		if status, body := a.call(http.MethodGet, "/api/v1/decisions/"+id, ""); status != http.StatusNotFound {
			t.Errorf("id %q returned %d: %s", id, status, body)
		}
	}
}

type decisionRowReply struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Chosen  string `json:"chosen"`
	Diagram string `json:"diagram"`
}
