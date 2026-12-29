package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
)

func TestDefaultAllowedIntegrations(t *testing.T) {
	got := defaultAllowedIntegrations("lazy", "", nil)
	for _, want := range []string{"docs", "inbox", "agents", "sandbox"} {
		if !slices.Contains(got, want) {
			t.Fatalf("expected %q in %v", want, got)
		}
	}

	gotRepo := defaultAllowedIntegrations("none", "github:org/repo", []string{"docs"})
	if !slices.Contains(gotRepo, "sandbox") {
		t.Fatalf("expected sandbox for non-empty repo_ref, got %v", gotRepo)
	}
	if !slices.Contains(gotRepo, "agents") {
		t.Fatalf("expected agents by default, got %v", gotRepo)
	}

	gotExcluded := defaultAllowedIntegrations("lazy", "github:org/repo", []string{"docs", "-sandbox", "-agents"})
	if slices.Contains(gotExcluded, "sandbox") || slices.Contains(gotExcluded, "-sandbox") {
		t.Fatalf("expected sandbox to be excluded, got %v", gotExcluded)
	}
	if slices.Contains(gotExcluded, "agents") || slices.Contains(gotExcluded, "-agents") {
		t.Fatalf("expected agents to be excluded, got %v", gotExcluded)
	}
}

func TestEventHubAGUIEvents(t *testing.T) {
	srv := &Server{}
	ch := srv.events.Subscribe()
	defer srv.events.Unsubscribe(ch)

	readEv := func() map[string]any {
		t.Helper()
		raw := <-ch
		var parsed map[string]any
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatal(err)
		}
		if _, ok := parsed["timestamp"].(float64); !ok {
			t.Fatalf("expected numeric timestamp in %+v", parsed)
		}
		return parsed
	}

	srv.emitAGUI(AGUIEvent{
		Type:     AGUIEventRunStarted,
		ThreadID: "t1",
		RunID:    "r1",
		AgentID:  "a1",
	})
	ev := readEv()
	if ev["type"] != "RUN_STARTED" || ev["threadId"] != "t1" || ev["runId"] != "r1" || ev["agentId"] != "a1" {
		t.Fatalf("unexpected RUN_STARTED: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:      AGUIEventTextMessageStart,
		ThreadID:  "t1",
		RunID:     "r1",
		AgentID:   "a1",
		MessageID: "m1",
		Role:      "assistant",
	})
	ev = readEv()
	if ev["type"] != "TEXT_MESSAGE_START" || ev["messageId"] != "m1" || ev["role"] != "assistant" {
		t.Fatalf("unexpected TEXT_MESSAGE_START: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:      AGUIEventTextMessageContent,
		ThreadID:  "t1",
		RunID:     "r1",
		AgentID:   "a1",
		MessageID: "m1",
		Delta:     "hello",
	})
	ev = readEv()
	if ev["type"] != "TEXT_MESSAGE_CONTENT" || ev["messageId"] != "m1" || ev["delta"] != "hello" {
		t.Fatalf("unexpected TEXT_MESSAGE_CONTENT: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:      AGUIEventTextMessageEnd,
		ThreadID:  "t1",
		RunID:     "r1",
		AgentID:   "a1",
		MessageID: "m1",
	})
	ev = readEv()
	if ev["type"] != "TEXT_MESSAGE_END" || ev["messageId"] != "m1" {
		t.Fatalf("unexpected TEXT_MESSAGE_END: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:            AGUIEventToolCallStart,
		ThreadID:        "t1",
		RunID:           "r1",
		AgentID:         "a1",
		ToolCallID:      "tc1",
		ToolCallName:    "docs_list",
		ParentMessageID: "m1",
	})
	ev = readEv()
	if ev["type"] != "TOOL_CALL_START" || ev["toolCallId"] != "tc1" || ev["toolCallName"] != "docs_list" || ev["parentMessageId"] != "m1" {
		t.Fatalf("unexpected TOOL_CALL_START: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:       AGUIEventToolCallArgs,
		ThreadID:   "t1",
		RunID:      "r1",
		AgentID:    "a1",
		ToolCallID: "tc1",
		Delta:      `{"prefix":"skills/"}`,
	})
	ev = readEv()
	if ev["type"] != "TOOL_CALL_ARGS" || ev["toolCallId"] != "tc1" || ev["delta"] != `{"prefix":"skills/"}` {
		t.Fatalf("unexpected TOOL_CALL_ARGS: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:       AGUIEventToolCallEnd,
		ThreadID:   "t1",
		RunID:      "r1",
		AgentID:    "a1",
		ToolCallID: "tc1",
	})
	ev = readEv()
	if ev["type"] != "TOOL_CALL_END" || ev["toolCallId"] != "tc1" {
		t.Fatalf("unexpected TOOL_CALL_END: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:       AGUIEventToolCallResult,
		ThreadID:   "t1",
		RunID:      "r1",
		AgentID:    "a1",
		MessageID:  "m2",
		ToolCallID: "tc1",
		Content:    "skills/a.md",
		Role:       "tool",
	})
	ev = readEv()
	if ev["type"] != "TOOL_CALL_RESULT" || ev["messageId"] != "m2" || ev["toolCallId"] != "tc1" || ev["content"] != "skills/a.md" || ev["role"] != "tool" {
		t.Fatalf("unexpected TOOL_CALL_RESULT: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:     AGUIEventRunFinished,
		ThreadID: "t1",
		RunID:    "r1",
		AgentID:  "a1",
		Outcome:  &AGUIOutcome{Type: "success"},
	})
	ev = readEv()
	outcome, _ := ev["outcome"].(map[string]any)
	if ev["type"] != "RUN_FINISHED" || ev["threadId"] != "t1" || ev["runId"] != "r1" || outcome["type"] != "success" {
		t.Fatalf("unexpected RUN_FINISHED: %+v", ev)
	}

	srv.emitAGUI(AGUIEvent{
		Type:     AGUIEventRunError,
		ThreadID: "t1",
		RunID:    "r2",
		AgentID:  "a1",
		Message:  "boom",
		Code:     "agent_error",
	})
	ev = readEv()
	if ev["type"] != "RUN_ERROR" || ev["message"] != "boom" || ev["code"] != "agent_error" {
		t.Fatalf("unexpected RUN_ERROR: %+v", ev)
	}
}

func TestFlockrToolSpecsAgentDelete(t *testing.T) {
	withAgents := flockrToolSpecsForAgent(map[string]bool{"agents": true})
	var names []string
	for _, spec := range withAgents {
		names = append(names, spec.Function.Name)
	}
	for _, want := range []string{"agent_delete", "agent_read_messages"} {
		if !slices.Contains(names, want) {
			t.Fatalf("expected %s in %v", want, names)
		}
	}
	if !isReadOnlyFlockrTool("agent_read_messages") {
		t.Fatalf("expected agent_read_messages to be read-only")
	}

	withoutAgents := flockrToolSpecsForAgent(map[string]bool{"docs": true})
	for _, spec := range withoutAgents {
		if spec.Function.Name == "agent_delete" || spec.Function.Name == "agent_read_messages" {
			t.Fatalf("did not expect %s when agents capability is disabled", spec.Function.Name)
		}
	}
}

func TestSandboxKeyForAgent(t *testing.T) {
	a1 := sqlcgen.ActorsAgent{ID: "agent-1", RepoRef: "github:Acme/example-app"}
	a2 := sqlcgen.ActorsAgent{ID: "agent-2", RepoRef: "Acme/example-app"}
	a3 := sqlcgen.ActorsAgent{ID: "agent-3", RepoRef: "artifacts:Acme/example-app.git"}
	if k1, k2 := sandboxKeyForAgent(a1), sandboxKeyForAgent(a2); k1 != k2 || k1 != "repo-acme-example-app" {
		t.Fatalf("expected same repo key repo-acme-example-app, got %q and %q", k1, k2)
	}
	if k3 := sandboxKeyForAgent(a3); k3 != "repo-acme-example-app" {
		t.Fatalf("expected artifacts prefix stripped, got %q", k3)
	}

	empty := sqlcgen.ActorsAgent{ID: "agent-empty", RepoRef: "   "}
	if got := sandboxKeyForAgent(empty); got != "agent-empty" {
		t.Fatalf("expected fallback to agent ID, got %q", got)
	}

	long := sqlcgen.ActorsAgent{ID: "agent-long", RepoRef: "github:very-long-organization-name/very-long-repository-name-exceeding-limit"}
	gotLong := sandboxKeyForAgent(long)
	if !strings.HasPrefix(gotLong, "repo-") || len(gotLong) > 40 || strings.HasSuffix(gotLong, "-") {
		t.Fatalf("expected cleanly capped repo key, got %q (len=%d)", gotLong, len(gotLong))
	}
}

func TestResolveSandboxPathAndDir(t *testing.T) {
	ag := sqlcgen.ActorsAgent{ID: "a1", RepoRef: "github:Acme/example-app"}
	if got := resolveSandboxPath(ag, ""); got != "example-app" {
		t.Fatalf("expected example-app, got %q", got)
	}
	if got := resolveSandboxPath(ag, "apps/api/main.go"); got != "example-app/apps/api/main.go" {
		t.Fatalf("expected prefixed repo path, got %q", got)
	}
	if got := resolveSandboxPath(ag, "example-app/apps/api/main.go"); got != "example-app/apps/api/main.go" {
		t.Fatalf("expected no double repo prefix, got %q", got)
	}
	if got := resolveSandboxPath(ag, "/workspace/example-app/README.md"); got != "/workspace/example-app/README.md" {
		t.Fatalf("expected absolute workspace path preserved, got %q", got)
	}

	base, dir := sandboxBaseAndRelDir(ag, "")
	if base != "/workspace/example-app" || dir != "." {
		t.Fatalf("expected /workspace/example-app and ., got %q %q", base, dir)
	}
	base, dir = sandboxBaseAndRelDir(ag, "apps/api")
	if base != "/workspace/example-app" || dir != "apps/api" {
		t.Fatalf("expected /workspace/example-app and apps/api, got %q %q", base, dir)
	}
	base, dir = sandboxBaseAndRelDir(ag, "example-app/apps/api")
	if base != "/workspace/example-app" || dir != "apps/api" {
		t.Fatalf("expected /workspace/example-app and apps/api, got %q %q", base, dir)
	}
}

func TestFlockrToolSpecsIncludeCodemodeExec(t *testing.T) {
	for _, caps := range []map[string]bool{
		{},
		{"docs": true},
		{"sandbox": true, "agents": true},
	} {
		specs := flockrToolSpecsForAgent(caps)
		var names []string
		for _, sp := range specs {
			names = append(names, sp.Function.Name)
		}
		for _, want := range []string{"codemode_search", "codemode_exec"} {
			if !slices.Contains(names, want) {
				t.Fatalf("expected %s in %v for caps=%v", want, names, caps)
			}
		}
	}
}

func TestExecFlockrToolCodemodeExec(t *testing.T) {
	srv := &Server{}
	agent := sqlcgen.ActorsAgent{
		ID:                  "agent-cm",
		Name:                "cm-test",
		AllowedIntegrations: []byte(`["docs"]`),
	}
	argsJSON, _ := json.Marshal(map[string]string{
		"code": `
			const hits = await tools.codemode_search({ query: "docs_read" });
			console.log("found", hits.includes("docs_read"));
			return { hasDocsRead: hits.includes("docs_read") };
		`,
	})
	out, err := srv.execFlockrTool(context.Background(), agent, "thread-1", "run-1", llm.ToolCall{
		ID:   "tc-1",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "codemode_exec",
			Arguments: string(argsJSON),
		},
	})
	if err != nil {
		t.Fatalf("codemode_exec failed: %v", err)
	}
	var parsed struct {
		Result map[string]any `json:"result"`
		Logs   []string       `json:"logs"`
		Calls  []any          `json:"calls"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid json output %q: %v", out, err)
	}
	if parsed.Result["hasDocsRead"] != true {
		t.Fatalf("expected hasDocsRead=true, got %#v", parsed.Result)
	}
	if len(parsed.Calls) != 1 {
		t.Fatalf("expected 1 nested tool call, got %d", len(parsed.Calls))
	}

	deniedArgs, _ := json.Marshal(map[string]string{
		"code": `return await tools.sandbox_exec({ command: "id" });`,
	})
	_, err = srv.execFlockrTool(context.Background(), agent, "thread-1", "run-1", llm.ToolCall{
		ID:   "tc-2",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "codemode_exec",
			Arguments: string(deniedArgs),
		},
	})
	if err == nil || !strings.Contains(err.Error(), "allowed_tools") {
		t.Fatalf("expected sandbox_exec to be blocked by allowlist, got %v", err)
	}

	recurseArgs, _ := json.Marshal(map[string]string{
		"code": `return await tools.codemode_exec({ code: "return 1;" });`,
	})
	_, err = srv.execFlockrTool(context.Background(), agent, "thread-1", "run-1", llm.ToolCall{
		ID:   "tc-3",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "codemode_exec",
			Arguments: string(recurseArgs),
		},
	})
	if err == nil || !strings.Contains(err.Error(), "allowed_tools") {
		t.Fatalf("expected recursive codemode_exec to be blocked, got %v", err)
	}
}

func TestBuildSkillIndex(t *testing.T) {
	docs := []sqlcgen.CoreDoc{
		{Path: "rules/overview.md", Body: "rules"},
		{Path: "skills/planning/spec/SKILL.md", Body: "---\nname: spec\ndescription: Plan and stress-test features.\n---\n# Spec"},
		{Path: "skills/planning/spec/references/extra.md", Body: "ignored nested doc"},
		{Path: "skills/communication/ask-lead/SKILL.md", Body: "---\nname: ask-lead\ndescription: \"Format a decision update for Tim.\"\n---\nBody"},
	}
	idx := buildSkillIndex(docs, nil)
	if !strings.Contains(idx, "- [communication] ask-lead (`skills/communication/ask-lead/SKILL.md`): Format a decision update for Tim.") {
		t.Fatalf("missing ask-lead entry in:\n%s", idx)
	}
	if !strings.Contains(idx, "- [planning] spec (`skills/planning/spec/SKILL.md`): Plan and stress-test features.") {
		t.Fatalf("missing spec entry in:\n%s", idx)
	}
	if strings.Contains(idx, "extra.md") {
		t.Fatalf("expected nested reference file to be excluded:\n%s", idx)
	}
	if strings.Index(idx, "ask-lead") > strings.Index(idx, "spec") {
		t.Fatalf("expected alphabetical order:\n%s", idx)
	}

	filtered := buildSkillIndex(docs, parseSelectedSkills([]byte(`["docs","skill:spec"]`)))
	if !strings.Contains(filtered, "- [planning] spec (`skills/planning/spec/SKILL.md`)") {
		t.Fatalf("expected spec in filtered index:\n%s", filtered)
	}
	if strings.Contains(filtered, "ask-lead") {
		t.Fatalf("did not expect ask-lead in filtered index:\n%s", filtered)
	}
}

type fakeSandboxProvider struct {
	mu           sync.Mutex
	files        map[string]string
	execCalls    []fakeExecCall
	detachedCmds []string
	writeCount   int
	gen          map[string]uint64
	execDelay    time.Duration
	inFlight     atomic.Int32
	maxInFlight  atomic.Int32
	execFn       func(botID, command string, timeout time.Duration) (sandbox.ExecResult, error)
}

type fakeExecCall struct {
	botID   string
	command string
	timeout time.Duration
}

func newFakeSandbox() *fakeSandboxProvider {
	return &fakeSandboxProvider{
		files: map[string]string{},
		gen:   map[string]uint64{},
	}
}

func (f *fakeSandboxProvider) SandboxGeneration(botID string) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen[botID]
}

func (f *fakeSandboxProvider) BumpGeneration(botID string) {
	f.mu.Lock()
	f.gen[botID]++
	f.mu.Unlock()
}

func (f *fakeSandboxProvider) Exec(_ context.Context, botID, _ string, command string, timeout time.Duration) (sandbox.ExecResult, error) {
	cur := f.inFlight.Add(1)
	for {
		prev := f.maxInFlight.Load()
		if cur <= prev || f.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer f.inFlight.Add(-1)

	if f.execDelay > 0 {
		time.Sleep(f.execDelay)
	}
	f.mu.Lock()
	f.execCalls = append(f.execCalls, fakeExecCall{botID: botID, command: command, timeout: timeout})
	fn := f.execFn
	f.mu.Unlock()
	if fn != nil {
		return fn(botID, command, timeout)
	}
	return sandbox.ExecResult{Stdout: "ok", ExitCode: 0}, nil
}

func (f *fakeSandboxProvider) ExecDetached(_ context.Context, botID, command string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detachedCmds = append(f.detachedCmds, command)
	return fmt.Sprintf("exec-detached-%d", len(f.detachedCmds)), nil
}

func (f *fakeSandboxProvider) ReadFile(botID, _, relPath string) (string, error) {
	cur := f.inFlight.Add(1)
	for {
		prev := f.maxInFlight.Load()
		if cur <= prev || f.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer f.inFlight.Add(-1)

	if f.execDelay > 0 {
		time.Sleep(f.execDelay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.files[relPath]
	if !ok {
		return "", fmt.Errorf("file not found: %s", relPath)
	}
	return v, nil
}

func (f *fakeSandboxProvider) WriteFile(_, _, relPath, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeCount++
	f.files[relPath] = content
	return nil
}

func (f *fakeSandboxProvider) ListFiles(_, _, _ string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.files {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

func (f *fakeSandboxProvider) Stop(botID string) error {
	f.BumpGeneration(botID)
	return nil
}

func (f *fakeSandboxProvider) StopAll() {}

func TestTruncateHeadTailPreservesCompilerErrorsAtTail(t *testing.T) {
	short := "short output"
	if got := truncateToolOutput(short); got != short {
		t.Fatalf("expected short string unchanged, got %q", got)
	}

	head := "BUILD START: " + strings.Repeat("a", 3500)
	middle := strings.Repeat("log line\n", 2000)
	tail := strings.Repeat("z", 8500) + "\nFAIL: internal/api/foo.go:42: undefined: bar"
	full := head + middle + tail

	got := truncateToolOutput(full)
	if !strings.HasPrefix(got, "BUILD START: ") {
		t.Fatalf("expected head preserved, got prefix %q", got[:40])
	}
	if !strings.HasSuffix(got, "FAIL: internal/api/foo.go:42: undefined: bar") {
		t.Fatalf("expected tail compiler error preserved, got suffix %q", got[len(got)-60:])
	}
	if !strings.Contains(got, "...[truncated ") {
		t.Fatalf("expected truncation marker")
	}

	utf8Input := strings.Repeat("😀", 4000)
	utf8Out := truncateToolOutput(utf8Input)
	if !utf8.ValidString(utf8Out) {
		t.Fatalf("expected valid UTF-8 after head+tail truncation")
	}
}

func TestSandboxExecTimeoutAndBackgroundTools(t *testing.T) {
	fake := newFakeSandbox()
	fake.execFn = func(_ string, command string, _ time.Duration) (sandbox.ExecResult, error) {
		if strings.Contains(command, "__FLOCKR_STATUS__") {
			return sandbox.ExecResult{
				Stdout:   "__FLOCKR_STATUS__=exited\n__FLOCKR_EXIT__=0\n__FLOCKR_OUTPUT__\nserver started\nall tests passed\n",
				ExitCode: 0,
			}, nil
		}
		if strings.Contains(command, "kill -TERM") {
			return sandbox.ExecResult{Stdout: "stopped\n", ExitCode: 0}, nil
		}
		return sandbox.ExecResult{Stdout: "ok", ExitCode: 0}, nil
	}
	srv := &Server{Sandbox: fake}
	agent := sqlcgen.ActorsAgent{ID: "agent-bg", Name: "coder", RepoRef: "github:org/repo"}

	execCall := func(name string, payload map[string]any) (string, error) {
		raw, _ := json.Marshal(payload)
		return srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
			ID:       "tc",
			Type:     "function",
			Function: llm.ToolFunction{Name: name, Arguments: string(raw)},
		})
	}

	if _, err := execCall("sandbox_exec", map[string]any{"command": "go test ./..."}); err != nil {
		t.Fatalf("sandbox_exec default timeout failed: %v", err)
	}
	if _, err := execCall("sandbox_exec", map[string]any{"command": "go test ./...", "timeout_seconds": 240}); err != nil {
		t.Fatalf("sandbox_exec 240s failed: %v", err)
	}
	if _, err := execCall("sandbox_exec", map[string]any{"command": "go test ./...", "timeout_seconds": 999}); err != nil {
		t.Fatalf("sandbox_exec 999s failed: %v", err)
	}

	var execTimeouts []time.Duration
	for _, c := range fake.execCalls {
		if strings.Contains(c.command, "go test ./...") {
			execTimeouts = append(execTimeouts, c.timeout)
		}
	}
	wantTimeouts := []time.Duration{60 * time.Second, 240 * time.Second, 300 * time.Second}
	if !slices.Equal(execTimeouts, wantTimeouts) {
		t.Fatalf("expected timeouts %v, got %v", wantTimeouts, execTimeouts)
	}

	bgOut, err := execCall("sandbox_exec_background", map[string]any{"command": "pnpm dev"})
	if err != nil {
		t.Fatalf("sandbox_exec_background failed: %v", err)
	}
	var bgRes map[string]any
	if err := json.Unmarshal([]byte(bgOut), &bgRes); err != nil {
		t.Fatalf("invalid json from sandbox_exec_background: %v", err)
	}
	jobID, _ := bgRes["job_id"].(string)
	if !strings.HasPrefix(jobID, "bg-") || bgRes["exec_id"] != "exec-detached-1" {
		t.Fatalf("unexpected background handle: %+v", bgRes)
	}
	if len(fake.detachedCmds) != 1 || !strings.Contains(fake.detachedCmds[0], "pnpm dev") {
		t.Fatalf("expected detached command recorded, got %v", fake.detachedCmds)
	}

	readOut, err := execCall("sandbox_read_background", map[string]any{"job_id": jobID, "tail_lines": 50})
	if err != nil {
		t.Fatalf("sandbox_read_background failed: %v", err)
	}
	if !strings.Contains(readOut, "status=exited exit_code=0") || !strings.Contains(readOut, "all tests passed") {
		t.Fatalf("unexpected sandbox_read_background output: %q", readOut)
	}
	if !isReadOnlyFlockrTool("sandbox_read_background") {
		t.Fatalf("expected sandbox_read_background to be read-only")
	}

	if _, err := execCall("sandbox_read_background", map[string]any{"job_id": "../etc/passwd"}); err == nil {
		t.Fatalf("expected invalid job_id to be rejected")
	}

	stopOut, err := execCall("sandbox_stop_background", map[string]any{"job_id": jobID})
	if err != nil {
		t.Fatalf("sandbox_stop_background failed: %v", err)
	}
	if !strings.Contains(stopOut, `"stopped":true`) {
		t.Fatalf("unexpected stop output: %q", stopOut)
	}
}

func TestSandboxEditFileReplaceAllAndAtomicMultiEdit(t *testing.T) {
	fake := newFakeSandbox()
	fake.files["repo/app.go"] = "package main\nvar a = foo\nvar b = foo\nvar c = bar\n"
	srv := &Server{Sandbox: fake}
	agent := sqlcgen.ActorsAgent{ID: "agent-edit", Name: "coder", RepoRef: "github:org/repo"}

	callEdit := func(payload map[string]any) (string, error) {
		raw, _ := json.Marshal(payload)
		return srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
			ID:       "tc",
			Type:     "function",
			Function: llm.ToolFunction{Name: "sandbox_edit_file", Arguments: string(raw)},
		})
	}

	if _, err := callEdit(map[string]any{"path": "app.go", "old_text": "foo", "new_text": "baz"}); err == nil || !strings.Contains(err.Error(), "replace_all=true") {
		t.Fatalf("expected ambiguous match error mentioning replace_all=true, got %v", err)
	}
	if fake.writeCount != 0 {
		t.Fatalf("expected 0 writes on ambiguous error, got %d", fake.writeCount)
	}

	_, err := callEdit(map[string]any{
		"path": "app.go",
		"edits": []map[string]any{
			{"old_text": "var c = bar", "new_text": "var c = qux"},
			{"old_text": "nonexistent", "new_text": "nope"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "edit 2/2") {
		t.Fatalf("expected atomic failure on edit 2/2, got %v", err)
	}
	if fake.writeCount != 0 || strings.Contains(fake.files["repo/app.go"], "qux") {
		t.Fatalf("expected atomic multi-edit to not write on failure; writeCount=%d content=%q", fake.writeCount, fake.files["repo/app.go"])
	}

	out, err := callEdit(map[string]any{
		"path": "app.go",
		"edits": []map[string]any{
			{"old_text": "foo", "new_text": "baz", "replace_all": true},
			{"old_text": "var c = bar", "new_text": "var c = qux"},
		},
	})
	if err != nil {
		t.Fatalf("multi-edit failed: %v", err)
	}
	if !strings.Contains(out, "applied 2 edits, replaced 3 occurrences") {
		t.Fatalf("unexpected edit summary: %q", out)
	}
	want := "package main\nvar a = baz\nvar b = baz\nvar c = qux\n"
	if fake.files["repo/app.go"] != want {
		t.Fatalf("unexpected file content:\ngot:  %q\nwant: %q", fake.files["repo/app.go"], want)
	}
}

func TestSandboxWriteFilePreservesWhitespace(t *testing.T) {
	fake := newFakeSandbox()
	srv := &Server{Sandbox: fake}
	agent := sqlcgen.ActorsAgent{ID: "agent-w", Name: "coder", RepoRef: "github:org/repo"}

	content := "\n  leading and trailing\n\n"
	raw, _ := json.Marshal(map[string]any{"path": "notes.txt", "content": content})
	if _, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:       "tc",
		Type:     "function",
		Function: llm.ToolFunction{Name: "sandbox_write_file", Arguments: string(raw)},
	}); err != nil {
		t.Fatalf("sandbox_write_file failed: %v", err)
	}
	if fake.files["repo/notes.txt"] != content {
		t.Fatalf("whitespace stripped: got %q, want %q", fake.files["repo/notes.txt"], content)
	}
}

func TestSandboxGrepFlagsAndQuoting(t *testing.T) {
	cmd := buildSandboxGrepCommand("/workspace/repo", "src", "$HOME's", "*.go", true, 50)
	for _, want := range []string{
		"-i",
		"-C 10",
		"--glob '*.go'",
		"--include='*.go'",
		`'$HOME'"'"'s'`,
		"head -n 200",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("expected %q in grep cmd:\n%s", want, cmd)
		}
	}

	fake := newFakeSandbox()
	srv := &Server{Sandbox: fake}
	agent := sqlcgen.ActorsAgent{ID: "agent-g", Name: "coder", RepoRef: "github:org/repo"}
	raw, _ := json.Marshal(map[string]any{
		"pattern":          "HandleFoo",
		"path":             "internal",
		"glob":             "*.go",
		"case_insensitive": true,
		"context_lines":    3,
	})
	if _, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:       "tc",
		Type:     "function",
		Function: llm.ToolFunction{Name: "sandbox_grep", Arguments: string(raw)},
	}); err != nil {
		t.Fatalf("sandbox_grep failed: %v", err)
	}
	foundGrep := false
	for _, c := range fake.execCalls {
		if strings.Contains(c.command, "rg ") && strings.Contains(c.command, "--glob '*.go'") && strings.Contains(c.command, "-i") && strings.Contains(c.command, "-C 3") {
			foundGrep = true
		}
	}
	if !foundGrep {
		t.Fatalf("expected grep exec call with flags, got %+v", fake.execCalls)
	}
}

func TestEnsureAgentSandboxReadyCachesAndAllowsParallelReads(t *testing.T) {
	fake := newFakeSandbox()
	fake.files["repo/a.go"] = "line1\nline2"
	fake.files["repo/b.go"] = "line1\nline2"
	fake.execDelay = 25 * time.Millisecond

	srv := &Server{Sandbox: fake}
	agent := sqlcgen.ActorsAgent{ID: "agent-cache", Name: "coder", RepoRef: "github:org/repo@feat-x"}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := srv.ensureAgentSandboxReady(context.Background(), agent); err != nil {
				t.Errorf("ensureAgentSandboxReady failed: %v", err)
			}
		}()
	}
	wg.Wait()

	testDirCount := 0
	checkoutCount := 0
	for _, c := range fake.execCalls {
		if strings.HasPrefix(c.command, "test -d ") {
			testDirCount++
		}
		if strings.Contains(c.command, "checkout ") {
			checkoutCount++
		}
	}
	if testDirCount != 1 || checkoutCount != 1 {
		t.Fatalf("expected exactly 1 test -d and 1 git checkout across 6 concurrent callers, got test=%d checkout=%d", testDirCount, checkoutCount)
	}

	fake.maxInFlight.Store(0)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			path := "a.go"
			if idx%2 == 1 {
				path = "b.go"
			}
			raw, _ := json.Marshal(map[string]any{"path": path})
			if _, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
				ID:       fmt.Sprintf("tc-%d", idx),
				Type:     "function",
				Function: llm.ToolFunction{Name: "sandbox_read_file", Arguments: string(raw)},
			}); err != nil {
				t.Errorf("sandbox_read_file failed: %v", err)
			}
		}(i)
	}
	wg.Wait()

	if fake.maxInFlight.Load() < 2 {
		t.Fatalf("expected parallel sandbox_read_file calls without serialization, maxInFlight=%d", fake.maxInFlight.Load())
	}
	testDirCountAfter := 0
	for _, c := range fake.execCalls {
		if strings.HasPrefix(c.command, "test -d ") {
			testDirCountAfter++
		}
	}
	if testDirCountAfter != 1 {
		t.Fatalf("expected zero redundant test -d calls on warm reads, got %d", testDirCountAfter)
	}

	fake.BumpGeneration(sandboxKeyForAgent(agent))
	if _, err := srv.ensureAgentSandboxReady(context.Background(), agent); err != nil {
		t.Fatalf("ensureAgentSandboxReady after recreate failed: %v", err)
	}
	testDirCountRebuilt := 0
	for _, c := range fake.execCalls {
		if strings.HasPrefix(c.command, "test -d ") {
			testDirCountRebuilt++
		}
	}
	if testDirCountRebuilt != 2 {
		t.Fatalf("expected cache miss after sandbox generation bump, got testDirCount=%d", testDirCountRebuilt)
	}
}

func TestPartitionToolCallBatchesAndSpanSnapshot(t *testing.T) {
	calls := []llm.ToolCall{
		{ID: "1", Function: llm.ToolFunction{Name: "sandbox_read_file"}},
		{ID: "2", Function: llm.ToolFunction{Name: "sandbox_grep"}},
		{ID: "3", Function: llm.ToolFunction{Name: "sandbox_edit_file"}},
		{ID: "4", Function: llm.ToolFunction{Name: "sandbox_find"}},
		{ID: "5", Function: llm.ToolFunction{Name: "sandbox_list_files"}},
		{ID: "6", Function: llm.ToolFunction{Name: "sandbox_exec"}},
	}
	batches := partitionToolCallBatches(calls, isParallelSafeFlockrTool)
	if len(batches) != 4 {
		t.Fatalf("expected 4 batches, got %d: %+v", len(batches), batches)
	}
	if !batches[0].parallel || len(batches[0].calls) != 2 || batches[0].startIdx != 0 {
		t.Fatalf("unexpected batch 0: %+v", batches[0])
	}
	if batches[1].parallel || len(batches[1].calls) != 1 || batches[1].startIdx != 2 {
		t.Fatalf("unexpected batch 1: %+v", batches[1])
	}
	if !batches[2].parallel || len(batches[2].calls) != 2 || batches[2].startIdx != 3 {
		t.Fatalf("unexpected batch 2: %+v", batches[2])
	}
	if batches[3].parallel || len(batches[3].calls) != 1 || batches[3].startIdx != 5 {
		t.Fatalf("unexpected batch 3: %+v", batches[3])
	}

	msgs := []llm.ChatMessage{
		{Role: "system", Content: strings.Repeat("S", 3000)},
		{Role: "user", Content: "fix bug"},
		{Role: "assistant", Content: "reading"},
		{Role: "tool", ToolCallID: "1", Content: strings.Repeat("T", 2500)},
	}
	snap1 := buildSpanMessagesSnapshot(msgs[:2], 0)
	if len(snap1) != 2 || len(snap1[0].Content) > 1600 {
		t.Fatalf("expected truncated initial snapshot, got len=%d contentLen=%d", len(snap1), len(snap1[0].Content))
	}
	snap2 := buildSpanMessagesSnapshot(msgs, 2)
	if len(snap2) != 3 || !strings.Contains(snap2[0].Content, "2 earlier messages omitted") {
		t.Fatalf("expected delta snapshot with omission marker, got %+v", snap2)
	}
	if len(snap2[2].Content) > 1600 {
		t.Fatalf("expected tool message capped in span snapshot, got %d", len(snap2[2].Content))
	}
}

func TestSandboxReadFilesParallelBatch(t *testing.T) {
	fake := newFakeSandbox()
	fake.files["repo/a.go"] = "a1\na2\na3"
	fake.files["repo/b.go"] = "b1\nb2\nb3\nb4"
	fake.execDelay = 25 * time.Millisecond

	srv := &Server{Sandbox: fake}
	agent := sqlcgen.ActorsAgent{ID: "agent-batch-read", Name: "coder", RepoRef: "github:org/repo"}

	raw, _ := json.Marshal(map[string]any{
		"files": []any{
			map[string]any{"path": "a.go", "start_line": 2, "end_line": 3},
			map[string]any{"path": "b.go"},
			map[string]any{"path": "missing.go"},
		},
	})
	out, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:       "tc-batch",
		Type:     "function",
		Function: llm.ToolFunction{Name: "sandbox_read_files", Arguments: string(raw)},
	})
	if err != nil {
		t.Fatalf("sandbox_read_files failed: %v", err)
	}
	for _, want := range []string{
		"FILE: repo/a.go (lines 2-3 of 3)",
		"2: a2",
		"3: a3",
		"FILE: repo/b.go (lines 1-4 of 4)",
		"1: b1",
		"4: b4",
		"FILE: repo/missing.go",
		"ERROR:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in output:\n%s", want, out)
		}
	}
	if !isReadOnlyFlockrTool("sandbox_read_files") || !isParallelSafeFlockrTool("sandbox_read_files") {
		t.Fatalf("expected sandbox_read_files to be read-only and parallel-safe")
	}
	if fake.maxInFlight.Load() < 2 {
		t.Fatalf("expected sandbox_read_files to read concurrently, maxInFlight=%d", fake.maxInFlight.Load())
	}
}
