package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/simonbalfe/flockr/internal/auth"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/internal/llm/llmtest"
	"github.com/simonbalfe/flockr/pkg/db"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type recordingDB struct {
	mu     sync.Mutex
	writes []string
}

type emptyRows struct{ pgx.Rows }

func (emptyRows) Next() bool { return false }
func (emptyRows) Err() error { return nil }
func (emptyRows) Close()     {}

type okRow struct{}

func (okRow) Scan(...any) error { return nil }

type noRow struct{}

func (noRow) Scan(...any) error { return pgx.ErrNoRows }

func (r *recordingDB) record(sql string, args []any) {
	data, _ := json.Marshal(args)
	for _, arg := range args {
		if raw, ok := arg.([]byte); ok {
			data = append(data, raw...)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes = append(r.writes, sql+" "+string(data))
}

func (r *recordingDB) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.writes, "\n")
}

func (r *recordingDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.record(sql, args)
	return pgconn.CommandTag{}, nil
}

func (r *recordingDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return emptyRows{}, nil
}

func (r *recordingDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "INSERT") {
		r.record(sql, args)
		return okRow{}
	}
	return noRow{}
}

func signedInCodex(t *testing.T, fake *llmtest.Fake) *llm.CodexClient {
	t.Helper()
	client := llm.NewCodexClient(filepath.Join(t.TempDir(), "chatgpt-auth.json"))
	client.Issuer = fake.URL
	client.APIBase = fake.URL + "/v1"
	raw, err := client.StartSignIn(false)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, raw, nil)
	fake.SetNonce(req.URL.Query().Get("nonce"))
	callback := "http://127.0.0.1:1455/auth/callback?code=c&client_id=oaiapp_1&state=" + req.URL.Query().Get("state")
	if _, err := client.CompleteSignIn(context.Background(), callback); err != nil {
		t.Fatal(err)
	}
	return client
}

func reasoningThenTool() llmtest.Reply {
	return llmtest.Reply{Body: llmtest.SSE(
		`{"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"SEALED"}}`,
		`{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","namespace":"flockr","call_id":"call_1","name":"docs_list","arguments":"{}"}}`,
		`{"type":"response.completed","response":{"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}}`,
	)}
}

func finalText(text string) llmtest.Reply {
	return llmtest.Reply{Body: llmtest.SSE(
		`{"type":"response.output_text.delta","delta":"`+text+`"}`,
		`{"type":"response.completed","response":{}}`,
	)}
}

func testAgent() sqlcgen.ActorsAgent {
	return sqlcgen.ActorsAgent{ID: uuid.NewString(), Name: "loop-" + uuid.NewString()[:8], Lifecycle: "always_on", SandboxMode: "none", Provider: "pi", Model: llm.DefaultModel, AllowedIntegrations: []byte(`["docs"]`)}
}

func drainEvents(ch chan string) (types []string, all string) {
	for {
		select {
		case raw := <-ch:
			var ev struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(raw), &ev)
			types = append(types, ev.Type)
			all += raw + "\n"
		default:
			return types, all
		}
	}
}

func assertReasoningReplayed(t *testing.T, fake *llmtest.Fake) {
	t.Helper()
	if len(fake.Rejected) != 0 {
		t.Fatalf("fake rejected requests: %v", fake.Rejected)
	}
	last, _ := json.Marshal(fake.Requests[len(fake.Requests)-1]["input"])
	input := string(last)
	reasoning, call, result := strings.Index(input, "SEALED"), strings.Index(input, `"type":"function_call"`), strings.Index(input, "function_call_output")
	if reasoning < 0 || call < reasoning || result < call {
		t.Fatalf("unexpected replay order: %s", input)
	}
}

func TestAgentLoopReplaysReasoning(t *testing.T) {
	fake := llmtest.New(t)
	fake.Queue = []llmtest.Reply{reasoningThenTool(), finalText("All done")}
	records := &recordingDB{}
	now := time.Now()
	srv := &Server{PG: sqlcgen.New(records), Auth: &auth.Manager{Codex: signedInCodex(t, fake)}, boardStore: newMemBoardStore(func() time.Time { return now })}
	events := srv.events.Subscribe()
	defer srv.events.Unsubscribe(events)

	out, err := srv.executeAgentTurn(context.Background(), nil, AgentTurnInput{Agent: testAgent(), ThreadID: "thread", ReqID: "run", Prompt: "list docs"})
	if err != nil || out.Status != "done" || out.FinalReply != "All done" {
		t.Fatalf("%+v %v", out, err)
	}
	if len(fake.Requests) != 2 {
		t.Fatalf("requests: %d", len(fake.Requests))
	}
	assertReasoningReplayed(t, fake)
	_, streamed := drainEvents(events)
	if !strings.Contains(records.all(), "pi.inference step-2") {
		t.Fatal("spans were not recorded")
	}
	if strings.Contains(records.all(), "SEALED") || strings.Contains(records.all(), "encrypted_content") || strings.Contains(streamed, "SEALED") {
		t.Fatal("reasoning leaked into traces or events")
	}
}

func TestSubagentReplaysReasoning(t *testing.T) {
	fake := llmtest.New(t)
	fake.Queue = []llmtest.Reply{reasoningThenTool(), finalText("sub done")}
	now := time.Now()
	srv := &Server{PG: sqlcgen.New(&recordingDB{}), Auth: &auth.Manager{Codex: signedInCodex(t, fake)}, boardStore: newMemBoardStore(func() time.Time { return now })}
	out, err := srv.execSubagent(context.Background(), testAgent(), "thread", "run", "call", map[string]any{"role": "r", "prompt": "p"})
	if err != nil || !strings.Contains(out, "sub done") {
		t.Fatalf("%q %v", out, err)
	}
	assertReasoningReplayed(t, fake)
}

func TestDurableAgentLoop(t *testing.T) {
	url := os.Getenv("FLOCKR_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("FLOCKR_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.OpenAndMigrate(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	queries := sqlcgen.New(pool)

	fake := llmtest.New(t)
	partial := llmtest.Reply{Body: llmtest.SSE(
		`{"type":"response.output_text.delta","delta":"half"}`,
		`{"type":"response.failed","response":{"error":{"code":"server_is_overloaded"}}}`,
	)}
	fake.Queue = []llmtest.Reply{reasoningThenTool(), partial, finalText("All done")}
	client := signedInCodex(t, fake)

	newServer := func() *Server {
		srv := &Server{PG: queries, PGPool: pool, Auth: &auth.Manager{Codex: client}}
		if err := srv.InitDBOS(ctx, url); err != nil {
			t.Fatal(err)
		}
		return srv
	}
	template := testAgent()
	agent, err := queries.CreateAgent(ctx, sqlcgen.CreateAgentParams{ID: template.ID, Name: template.Name, Lifecycle: template.Lifecycle, SandboxMode: template.SandboxMode, Provider: template.Provider, Model: template.Model, AllowedIntegrations: template.AllowedIntegrations})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := queries.CreateThread(ctx, sqlcgen.CreateThreadParams{ID: uuid.NewString(), AgentID: agent.ID, Title: "Main"})
	if err != nil {
		t.Fatal(err)
	}
	reqID := uuid.NewString()

	first := newServer()
	events := first.events.Subscribe()
	handle, err := dbos.RunWorkflow(first.DBOS, first.runAgentTurnWorkflow, AgentTurnInput{Agent: agent, ThreadID: thread.ID, ReqID: reqID, Prompt: "list docs"}, dbos.WithWorkflowID(reqID))
	if err != nil {
		t.Fatal(err)
	}
	out, err := handle.GetResult()
	if err != nil || out.FinalReply != "All done" {
		t.Fatalf("%+v %v", out, err)
	}
	assertReasoningReplayed(t, fake)
	types, streamed := drainEvents(events)
	var text []string
	for _, kind := range types {
		if strings.HasPrefix(kind, "TEXT_MESSAGE") {
			text = append(text, strings.TrimPrefix(kind, "TEXT_MESSAGE_"))
		}
	}
	if got := strings.Join(text, ","); got != "START,CONTENT,RESET,START,CONTENT,END" {
		t.Fatal(got)
	}
	var leaked int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM actors.spans WHERE attributes::text LIKE '%SEALED%'").Scan(&leaked); err != nil || leaked != 0 || strings.Contains(streamed, "SEALED") {
		t.Fatalf("reasoning leaked: %d %v", leaked, err)
	}
	steps, err := dbos.GetWorkflowSteps(first.DBOS, reqID)
	if err != nil {
		t.Fatal(err)
	}
	restartAt := slices.IndexFunc(steps, func(s dbos.StepInfo) bool { return s.StepName == "llm.chat.step_2" })
	if restartAt < 0 {
		t.Fatalf("steps: %+v", steps)
	}
	first.ShutdownDBOS(5 * time.Second)

	second := newServer()
	defer second.ShutdownDBOS(5 * time.Second)
	fake.Queue = []llmtest.Reply{finalText("After restart")}
	before := len(fake.Requests)
	forked, err := dbos.ForkWorkflow[AgentTurnOutput](second.DBOS, dbos.ForkWorkflowInput{OriginalWorkflowID: reqID, StartStep: uint(steps[restartAt].StepID)})
	if err != nil {
		t.Fatal(err)
	}
	out, err = forked.GetResult()
	if err != nil || out.FinalReply != "After restart" || len(fake.Requests) != before+1 {
		t.Fatalf("%+v %v requests=%d", out, err, len(fake.Requests)-before)
	}
	assertReasoningReplayed(t, fake)
}

func TestLiveTextResetsOnRetry(t *testing.T) {
	var got []string
	text := &liveText{emit: func(ev AGUIEvent) { got = append(got, ev.Type+":"+ev.Delta) }}
	attempt := 0
	call := retryAware(text.reset, func() (int, error) {
		attempt++
		text.delta([]string{"", "half", "whole"}[attempt])
		return attempt, nil
	})
	_, _ = call()
	_, _ = call()
	text.end()
	want := "TEXT_MESSAGE_START:,TEXT_MESSAGE_CONTENT:half,TEXT_MESSAGE_RESET:,TEXT_MESSAGE_START:,TEXT_MESSAGE_CONTENT:whole,TEXT_MESSAGE_END:"
	if strings.Join(got, ",") != want {
		t.Fatal(got)
	}
}

func TestExplicitGoogleModelBeatsCodexProvider(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, provider := range []string{"openai-codex", "codex"} {
		client, _, model := (&Server{}).selectLLMClient(provider, "google-ai-ultra/gemini-4-neon")
		if _, ok := client.(*llm.PiClient); !ok || model != "google-ai-ultra/gemini-4-neon" {
			t.Fatalf("%s: %T %s", provider, client, model)
		}
	}
}

func TestCreateAgentModelDefaults(t *testing.T) {
	records := &recordingDB{}
	handler := (&Server{PG: sqlcgen.New(records)}).Handler()
	cases := map[string]string{
		"": llm.DefaultModel, "pi": llm.DefaultModel, "codex": llm.DefaultModel, "openai-codex": llm.DefaultModel,
		"google-ai-ultra": "google-ai-ultra/gemini-4-neon", "openrouter": "", "gemini": "", "anthropic": "", "pi-acp": "",
	}
	for provider, model := range cases {
		records.writes = nil
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(`{"name":"a","provider":"`+provider+`"}`))
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(rec, req)
		if model == "" {
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "model is required") || len(records.writes) != 0 {
				t.Fatalf("%s: %d %s", provider, rec.Code, rec.Body.String())
			}
			continue
		}
		if rec.Code != http.StatusOK || !strings.Contains(records.all(), `"`+model+`"`) {
			t.Fatalf("%s: %d %s %s", provider, rec.Code, rec.Body.String(), records.all())
		}
	}
}

func TestBoardMemberModelFollowsInheritedProvider(t *testing.T) {
	ctx := context.Background()
	for provider, want := range map[string]string{"google-ai-ultra": "google-ai-ultra/gemini-4-neon", "openai-codex": llm.DefaultModel, "openrouter": ""} {
		now := time.Now()
		srv, store, _, _ := newTestBoardServer(&now)
		agentID := uuid.NewString()
		_ = store.WithBoardTx(ctx, func(tx BoardTx) error {
			_, err := tx.CreateAgent(ctx, sqlcgen.CreateAgentParams{ID: agentID, Name: "lead", Provider: provider})
			return err
		})
		detail, err := srv.CreateBoard(ctx, CreateBoardRequest{Title: "b", CoordinatorAgentID: agentID, IncludeMonitor: true})
		if want == "" {
			if err == nil || !strings.Contains(err.Error(), "model is required") {
				t.Fatalf("%s monitor: %v", provider, err)
			}
			detail, err = srv.CreateBoard(ctx, CreateBoardRequest{Title: "c", CoordinatorAgentID: agentID})
		}
		if err != nil {
			t.Fatal(err)
		}
		view, _, err := srv.AddBoardMember(ctx, detail.Board.ID, AddBoardMemberRequest{RosterName: "worker", SenderName: "coordinator"})
		if want == "" {
			if err == nil || !strings.Contains(err.Error(), "model is required") {
				t.Fatalf("%s member: %v", provider, err)
			}
			continue
		}
		if err != nil || view.Model != want {
			t.Fatalf("%s: %+v %v", provider, view, err)
		}
	}
}

func TestProviderAuthOrigins(t *testing.T) {
	client := llm.NewCodexClient(filepath.Join(t.TempDir(), "chatgpt-auth.json"))
	handler := (&Server{Auth: &auth.Manager{Codex: client}}).Handler()
	call := func(method, path, host, origin, contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	const host = "192.0.2.10:8788"
	login := "/api/providers/openai-codex/login"
	allowed := []struct{ host, origin string }{
		{host, ""}, {host, "http://" + host}, {host, "wails://wails"}, {host, "http://wails.localhost"},
		{"127.0.0.1:8787", "http://localhost:5174"}, {"127.0.0.1:8787", "http://127.0.0.1:5174"},
	}
	for _, c := range allowed {
		rec := call(http.MethodPost, login, c.host, c.origin, "", "")
		if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%+v: %d %q", c, rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
		}
	}
	for _, origin := range []string{"https://evil.example", "null", "http://localhost:5174", "http://192.0.2.10:9999"} {
		for _, action := range []string{"login", "complete", "logout"} {
			for _, method := range []string{http.MethodPost, http.MethodOptions} {
				rec := call(method, "/api/providers/openai-codex/"+action, host, origin, "application/json", "{}")
				if rec.Code != http.StatusForbidden || rec.Header().Get("Access-Control-Allow-Origin") != "" {
					t.Fatalf("%s %s %s: %d", origin, method, action, rec.Code)
				}
			}
		}
	}
	for _, path := range []string{login, "/api/providers/openai-codex/complete"} {
		if rec := call(http.MethodPost, path, host, "", "text/plain", `{"new_account":true}`); rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	rec := call(http.MethodPost, login, host, "", "application/json", `{"new_account":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dynamic_agent_client") {
		t.Fatalf("new account: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "/api/providers", host, "https://evil.example", "", ""); rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("other routes must be unchanged")
	}
}
