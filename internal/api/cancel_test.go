package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/google/uuid"
	"github.com/simonbalfe/flockr/internal/auth"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/internal/llm/llmtest"
	"github.com/simonbalfe/flockr/pkg/db"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type scriptedModel struct {
	URL     string
	mu      sync.Mutex
	replies []llmtest.Reply
	bodies  []string
}

func newScriptedModel(t *testing.T) *scriptedModel {
	m := &scriptedModel{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.bodies = append(m.bodies, string(raw))
		var next llmtest.Reply
		if len(m.replies) > 0 {
			next, m.replies = m.replies[0], m.replies[1:]
		}
		m.mu.Unlock()
		_, _ = io.WriteString(w, next.Body)
		w.(http.Flusher).Flush()
		if next.Hang {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(server.Close)
	m.URL = server.URL
	return m
}

func (m *scriptedModel) queue(replies ...llmtest.Reply) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replies = replies
}

func (m *scriptedModel) lastBody() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bodies[len(m.bodies)-1]
}

func delta(text string) string {
	raw, _ := json.Marshal(map[string]string{"type": "response.output_text.delta", "delta": text})
	return string(raw)
}

type cancelHarness struct {
	t       *testing.T
	srv     *Server
	queries *sqlcgen.Queries
	agent   sqlcgen.ActorsAgent
	thread  string
	events  chan string
}

func newCancelHarness(t *testing.T, manager *auth.Manager, provider, model string) *cancelHarness {
	t.Helper()
	url := os.Getenv("FLOCKR_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("FLOCKR_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.OpenAndMigrate(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	queries := sqlcgen.New(pool)
	srv := &Server{PG: queries, PGPool: pool, Auth: manager}
	if err := srv.InitDBOS(ctx, url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.ShutdownDBOS(5 * time.Second) })
	template := testAgent()
	agent, err := queries.CreateAgent(ctx, sqlcgen.CreateAgentParams{ID: template.ID, Name: template.Name, Lifecycle: template.Lifecycle, SandboxMode: template.SandboxMode, Provider: provider, Model: model, AllowedIntegrations: template.AllowedIntegrations})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := queries.CreateThread(ctx, sqlcgen.CreateThreadParams{ID: uuid.NewString(), AgentID: agent.ID, Title: "Main"})
	if err != nil {
		t.Fatal(err)
	}
	events := srv.events.Subscribe()
	t.Cleanup(func() { srv.events.Unsubscribe(events) })
	return &cancelHarness{t: t, srv: srv, queries: queries, agent: agent, thread: thread.ID, events: events}
}

func (h *cancelHarness) start(prompt string) (string, dbos.WorkflowHandle[AgentTurnOutput]) {
	h.t.Helper()
	ctx := context.Background()
	runID := uuid.NewString()
	if _, err := h.queries.CreateRun(ctx, sqlcgen.CreateRunParams{RequestID: runID, AgentID: h.agent.ID, ThreadID: h.thread, Prompt: prompt, Status: "running"}); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.queries.InsertMessage(ctx, sqlcgen.InsertMessageParams{ThreadID: h.thread, RunID: &runID, Role: "user", Content: prompt, ToolCalls: []byte("[]")}); err != nil {
		h.t.Fatal(err)
	}
	handle, err := dbos.RunWorkflow(h.srv.DBOS, h.srv.runAgentTurnWorkflow, AgentTurnInput{Agent: h.agent, ThreadID: h.thread, ReqID: runID, Prompt: prompt}, dbos.WithWorkflowID(runID))
	if err != nil {
		h.t.Fatal(err)
	}
	return runID, handle
}

func (h *cancelHarness) waitFor(needle string) {
	h.t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case raw := <-h.events:
			if strings.Contains(raw, needle) {
				return
			}
		case <-deadline:
			h.t.Fatalf("never saw %q", needle)
		}
	}
}

func (h *cancelHarness) replies() []string {
	h.t.Helper()
	messages, err := h.queries.ListThreadMessages(context.Background(), h.thread)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, m := range messages {
		if m.Role == "assistant" {
			out = append(out, m.Content)
		}
	}
	return out
}

func codexHarness(t *testing.T) (*cancelHarness, *scriptedModel) {
	t.Helper()
	client := signedInCodex(t, llmtest.New(t))
	model := newScriptedModel(t)
	client.APIBase = model.URL + "/v1"
	return newCancelHarness(t, &auth.Manager{Codex: client}, "pi", llm.DefaultModel), model
}

func textThenTool(text string) llmtest.Reply {
	return llmtest.Reply{Body: llmtest.SSE(
		delta(text),
		`{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","namespace":"flockr","call_id":"call_1","name":"docs_list","arguments":"{}"}}`,
		`{"type":"response.completed","response":{}}`,
	)}
}

func halfReply(text string) llmtest.Reply {
	return llmtest.Reply{Body: llmtest.SSE(delta(text)), Hang: true}
}

const stoppedReply = "Looking first.\n\nHalf of the ans\n\n_[Stopped by user]_"

func TestCancelKeepsEverythingAlreadyShown(t *testing.T) {
	h, model := codexHarness(t)
	model.queue(textThenTool("Looking first."), halfReply("Half of the ans"))
	runID, handle := h.start("explain")
	h.waitFor("Half of the ans")

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.srv.cancelActiveRun(h.agent.ID)
		}()
	}
	wg.Wait()

	if got := h.replies(); len(got) != 1 || got[0] != stoppedReply {
		t.Fatalf("replies right after cancel: %q", got)
	}
	_, _ = handle.GetResult()
	if got := h.replies(); len(got) != 1 {
		t.Fatalf("replies after the run ended: %q", got)
	}
	run, err := h.queries.GetRun(context.Background(), runID)
	if err != nil || run.Status != "cancelled" {
		t.Fatalf("%+v %v", run, err)
	}

	model.queue(finalText("Carrying on"))
	_, next := h.start("continue")
	if out, err := next.GetResult(); err != nil || out.Status != "done" {
		t.Fatalf("%+v %v", out, err)
	}
	body := model.lastBody()
	if !strings.Contains(body, "Half of the ans") || !strings.Contains(body, "[Stopped by user]") {
		t.Fatalf("next turn does not see the stopped reply: %s", body)
	}
	if got := h.replies(); len(got) != 2 || got[1] != "Carrying on" {
		t.Fatalf("%q", got)
	}
}

func TestCancelBeforeAnyTextSavesNothing(t *testing.T) {
	h, model := codexHarness(t)
	model.queue(llmtest.Reply{Hang: true})
	_, handle := h.start("explain")
	h.waitFor(AGUIEventRunStarted)
	h.srv.cancelActiveRun(h.agent.ID)
	_, _ = handle.GetResult()
	if got := h.replies(); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestErrorKeepsTextAlreadyShown(t *testing.T) {
	h, model := codexHarness(t)
	model.queue(textThenTool("Looking first."), llmtest.Reply{Body: llmtest.SSE(
		delta("Half of the ans"),
		`{"type":"response.failed","response":{"error":{"code":"invalid_prompt","message":"nope"}}}`,
	)})
	_, handle := h.start("explain")
	if out, err := handle.GetResult(); err != nil || out.Status != "error" {
		t.Fatalf("%+v %v", out, err)
	}
	got := h.replies()
	if len(got) != 2 || got[0] != "Looking first.\n\nHalf of the ans\n\n_[Interrupted by an error]_" || !strings.HasPrefix(got[1], "Error: ") {
		t.Fatalf("%q", got)
	}
}

func TestCancelKeepsClaudeReply(t *testing.T) {
	if os.Getenv("FLOCKR_TEST_DATABASE_URL") == "" {
		t.Skip("FLOCKR_TEST_DATABASE_URL not set")
	}
	dir := t.TempDir()
	client := llm.NewClaudeClient(dir)
	bridge := filepath.Join(dir, "claude-bridge")
	if err := os.MkdirAll(bridge, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.ReadFile("../llm/claudebridge/bun.lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bridge, "installed.lock"), lock, 0o600); err != nil {
		t.Fatal(err)
	}
	client.Script = filepath.Join(dir, "worker.ts")
	client.CLI = filepath.Join(dir, "no-claude")
	worker := `process.stdin.once("data", (data) => {
	const { id } = JSON.parse(String(data).split("\n")[0]);
	process.stdout.write(JSON.stringify({ id, type: "text_delta", delta: "Half of the ans" }) + "\n");
});
`
	if err := os.WriteFile(client.Script, []byte(worker), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newCancelHarness(t, &auth.Manager{Claude: client}, "anthropic", llm.DefaultClaudeModel)
	_, handle := h.start("explain")
	h.waitFor("Half of the ans")
	h.srv.cancelActiveRun(h.agent.ID)
	if got := h.replies(); len(got) != 1 || got[0] != "Half of the ans\n\n_[Stopped by user]_" {
		t.Fatalf("%q", got)
	}
	_, _ = handle.GetResult()
}

func TestStopAndFinishOnlyOneWins(t *testing.T) {
	var saved []string
	finished := &runReply{persist: func(content string) { saved = append(saved, content) }}
	finished.stream("done")
	if !finished.claim() {
		t.Fatal("finish should win")
	}
	finished.stop()
	finished.saveStopped()

	stopped := &runReply{persist: func(content string) { saved = append(saved, content) }}
	stopped.stream("```go\nfunc")
	stopped.stop()
	if stopped.claim() || stopped.stream("late") {
		t.Fatal("stop should win")
	}
	stopped.saveStopped()
	stopped.saveStopped()

	if len(saved) != 1 || saved[0] != "```go\nfunc\n```\n\n_[Stopped by user]_" {
		t.Fatalf("%q", saved)
	}
}
