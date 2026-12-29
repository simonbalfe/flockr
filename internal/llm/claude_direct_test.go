package llm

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
)

type claudeDirectRecorder struct {
	mu      sync.Mutex
	headers []http.Header
	refresh []map[string]any
	body    []map[string]any
}

func claudeDirectReplyJSON(text string) string {
	raw, _ := json.Marshal(map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"usage":   map[string]any{"input_tokens": 3, "output_tokens": 2},
	})
	return string(raw)
}

func claudeDirectTestEnv(t *testing.T, messagesURL, tokenURL string) (*ClaudeClient, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("FLOCKR_CLAUDE_DIRECT_MESSAGES_URL", messagesURL)
	t.Setenv("FLOCKR_CLAUDE_DIRECT_TOKEN_URL", tokenURL)
	t.Setenv("FLOCKR_CLAUDE_DIRECT_DISABLE_KEYCHAIN", "1")
	dir := t.TempDir()
	return NewClaudeClient(dir), dir, home
}

func claudeDirectWriteAuthFile(t *testing.T, c *ClaudeClient, token string) {
	t.Helper()
	if err := os.WriteFile(c.authPath(), []byte(`{"oauth_token":"`+token+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func claudeDirectWriteCredentialsFile(t *testing.T, home, access, refresh string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{"claudeAiOauth":{"accessToken":"` + access + `"`
	if refresh != "" {
		raw += `,"refreshToken":"` + refresh + `"`
	}
	raw += `}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeDirectRequestContract(t *testing.T) {
	rec := &claudeDirectRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		rec.mu.Lock()
		rec.body = append(rec.body, body)
		rec.headers = append(rec.headers, r.Header.Clone())
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, claudeDirectReplyJSON("ok"))
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"userID":"device-1","oauthAccount":{"accountUuid":"account-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeDirectWriteCredentialsFile(t, home, "contract-token", "")

	out, err := c.ChatDirect(context.Background(), ChatRequest{
		Model:    "anthropic-direct/claude-sonnet-5-6",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil || out.Content != "ok" {
		t.Fatalf("%+v %v", out, err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	h := rec.headers[0]
	for key, want := range map[string]string{
		"anthropic-version": "2023-06-01",
		"anthropic-beta":    "oauth-2025-04-20,interleaved-thinking-2025-05-14,context-management-2025-06-27,prompt-caching-scope-2026-01-05,advisor-tool-2026-03-01,advanced-tool-use-2025-11-20,effort-2025-11-24",
		"Accept":            "application/json",
		"User-Agent":        "flockr-claude-direct",
		"Content-Type":      "application/json",
	} {
		if h.Get(key) != want {
			t.Fatalf("header %s = %q, want %q", key, h.Get(key), want)
		}
	}
	if h.Get("Authorization") != "Bearer contract-token" || h.Get("x-client-request-id") == "" {
		t.Fatal("missing Authorization or request id")
	}
	body := rec.body[0]
	if body["model"] != "claude-sonnet-5-6" || body["max_tokens"] != float64(claudeDirectMaxTokens) {
		t.Fatalf("unexpected model fields: %v", body)
	}
	system, ok := body["system"].([]any)
	if !ok || len(system) != 1 {
		t.Fatalf("system must be exactly the billing block: %v", body["system"])
	}
	block, _ := system[0].(map[string]any)
	if block["type"] != "text" || block["text"] != claudeDirectBillingBlock {
		t.Fatalf("unexpected system block: %v", block)
	}
	meta, _ := body["metadata"].(map[string]any)
	userID, _ := meta["user_id"].(string)
	var ids map[string]string
	if err := json.Unmarshal([]byte(userID), &ids); err != nil {
		t.Fatal(err)
	}
	if ids["device_id"] != "device-1" || ids["account_uuid"] != "account-1" || ids["session_id"] == "" {
		t.Fatalf("unexpected metadata: %v", ids)
	}
}

func TestClaudeDirectSSEParsing(t *testing.T) {
	sse := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":0}}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"docs_read","input":{}}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"/tmp\"}"}}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":25}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	claudeDirectWriteCredentialsFile(t, home, "sse-token", "")

	var streamed strings.Builder
	out, err := c.ChatDirect(context.Background(), ChatRequest{
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		OnDelta:  func(d string) { streamed.WriteString(d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "Hello" || streamed.String() != "Hello" {
		t.Fatalf("unexpected content %q streamed %q", out.Content, streamed.String())
	}
	if out.InputTokens != 10 || out.OutputTokens != 25 || out.TotalTokens != 35 {
		t.Fatalf("unexpected usage %+v", out)
	}
	if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "toolu_1" || out.ToolCalls[0].Function.Name != "docs_read" || out.ToolCalls[0].Function.Arguments != `{"path":"/tmp"}` {
		t.Fatalf("unexpected tool calls %+v", out.ToolCalls)
	}
}

func TestClaudeDirectSingleJSONParsing(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": "Here you go"},
			{"type": "tool_use", "id": "toolu_2", "name": "docs_list", "input": map[string]any{"path": "/src"}},
		},
		"usage": map[string]any{"input_tokens": 40, "output_tokens": 60},
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, string(raw))
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	claudeDirectWriteCredentialsFile(t, home, "json-token", "")

	var streamed strings.Builder
	out, err := c.ChatDirect(context.Background(), ChatRequest{
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		OnDelta:  func(d string) { streamed.WriteString(d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "Here you go" || streamed.String() != "Here you go" {
		t.Fatalf("unexpected content %q streamed %q", out.Content, streamed.String())
	}
	if out.InputTokens != 40 || out.OutputTokens != 60 || out.TotalTokens != 100 {
		t.Fatalf("unexpected usage %+v", out)
	}
	if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "toolu_2" || out.ToolCalls[0].Function.Name != "docs_list" || out.ToolCalls[0].Function.Arguments != `{"path":"/src"}` {
		t.Fatalf("unexpected tool calls %+v", out.ToolCalls)
	}
}

func TestClaudeDirectNDJSONParsing(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"type":"message_start","message":{"usage":{"input_tokens":1,"output_tokens":0}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"nd"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"json"}}`,
		`{"type":"message_delta","usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`,
	}, "\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, ndjson)
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	claudeDirectWriteCredentialsFile(t, home, "ndjson-token", "")

	out, err := c.ChatDirect(context.Background(), ChatRequest{
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "ndjson" || out.InputTokens != 1 || out.OutputTokens != 7 || out.TotalTokens != 8 {
		t.Fatalf("unexpected response %+v", out)
	}
}

func TestClaudeDirectRequestConversion(t *testing.T) {
	rec := &claudeDirectRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		rec.mu.Lock()
		rec.body = append(rec.body, body)
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, claudeDirectReplyJSON("ok"))
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	claudeDirectWriteCredentialsFile(t, home, "conv-token", "")

	_, err := c.ChatDirect(context.Background(), ChatRequest{
		Model: "anthropic-direct/claude-opus-5-6",
		Messages: []ChatMessage{
			{Role: "user", Content: "list files"},
			{Role: "assistant", Content: "Checking", ToolCalls: []ToolCall{{ID: "toolu_9", Function: ToolFunction{Name: "docs_list", Arguments: `{"path":"/a"}`}}}},
			{Role: "tool", ToolCallID: "toolu_9", Content: "none"},
			{Role: "system", Content: "ignored"},
		},
		Tools: []ToolSpec{{Type: "function", Function: ToolSpecFunc{Name: "docs_list", Description: "list", Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	body := rec.body[0]
	if body["model"] != "claude-opus-5-6" {
		t.Fatalf("unexpected model %v", body["model"])
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("expected 3 messages, got %d: %v", len(messages), messages)
	}
	userMsg, _ := messages[0].(map[string]any)
	if userMsg["role"] != "user" {
		t.Fatalf("unexpected first message %v", userMsg)
	}
	userBlocks, _ := userMsg["content"].([]any)
	if len(userBlocks) != 1 || userBlocks[0].(map[string]any)["text"] != "list files" {
		t.Fatalf("unexpected user content %v", userBlocks)
	}
	assistantMsg, _ := messages[1].(map[string]any)
	assistantBlocks, _ := assistantMsg["content"].([]any)
	if assistantMsg["role"] != "assistant" || len(assistantBlocks) != 2 {
		t.Fatalf("unexpected assistant message %v", assistantMsg)
	}
	toolUse, _ := assistantBlocks[1].(map[string]any)
	if toolUse["type"] != "tool_use" || toolUse["id"] != "toolu_9" || toolUse["name"] != "docs_list" {
		t.Fatalf("unexpected tool_use block %v", toolUse)
	}
	toolInput, _ := toolUse["input"].(map[string]any)
	if toolInput["path"] != "/a" {
		t.Fatalf("unexpected tool input %v", toolInput)
	}
	toolMsg, _ := messages[2].(map[string]any)
	toolBlocks, _ := toolMsg["content"].([]any)
	toolResult, _ := toolBlocks[0].(map[string]any)
	if toolMsg["role"] != "user" || toolResult["type"] != "tool_result" || toolResult["tool_use_id"] != "toolu_9" || toolResult["content"] != "none" {
		t.Fatalf("unexpected tool_result %v", toolMsg)
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected 1 tool, got %v", tools)
	}
	tool, _ := tools[0].(map[string]any)
	if tool["name"] != "docs_list" || tool["description"] != "list" {
		t.Fatalf("unexpected tool %v", tool)
	}
	schema, _ := tool["input_schema"].(map[string]any)
	if schema["type"] != "object" || schema["properties"].(map[string]any)["path"].(map[string]any)["type"] != "string" {
		t.Fatalf("unexpected input_schema %v", schema)
	}
}

func TestClaudeDirect429RetriesOnce(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, claudeDirectReplyJSON("ok"))
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	claudeDirectWriteCredentialsFile(t, home, "retry-token", "")

	out, err := c.ChatDirect(context.Background(), ChatRequest{
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil || out.Content != "ok" {
		t.Fatalf("%+v %v", out, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("expected one 429 retry, got %d requests", calls)
	}
}

func TestClaudeDirectRefreshOnExpired401(t *testing.T) {
	rec := &claudeDirectRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			rec.mu.Lock()
			rec.refresh = append(rec.refresh, body)
			rec.mu.Unlock()
			if _, scoped := body["scope"]; scoped {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"code":"invalid_scope"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"fresh-token","expires_in":3600}`)
		case "/v1/messages":
			rec.mu.Lock()
			rec.headers = append(rec.headers, r.Header.Clone())
			n := len(rec.headers)
			rec.mu.Unlock()
			if n == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"expired"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, claudeDirectReplyJSON("ok"))
		}
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	claudeDirectWriteCredentialsFile(t, home, "stale-token", "refresh-1")

	out, err := c.ChatDirect(context.Background(), ChatRequest{
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil || out.Content != "ok" {
		t.Fatalf("%+v %v", out, err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.headers) != 2 || rec.headers[0].Get("Authorization") != "Bearer stale-token" || rec.headers[1].Get("Authorization") != "Bearer fresh-token" {
		t.Fatalf("unexpected auth headers: %v", rec.headers)
	}
	if len(rec.refresh) != 2 {
		t.Fatalf("expected scoped then scopeless refresh, got %d", len(rec.refresh))
	}
	first := rec.refresh[0]
	if first["grant_type"] != "refresh_token" || first["refresh_token"] != "refresh-1" || first["client_id"] != claudeDirectClientID || first["scope"] != claudeDirectScopes {
		t.Fatalf("unexpected scoped refresh body: %v", first)
	}
	if _, scoped := rec.refresh[1]["scope"]; scoped || rec.refresh[1]["refresh_token"] != "refresh-1" {
		t.Fatalf("unexpected scopeless refresh body: %v", rec.refresh[1])
	}
}

func TestClaudeDirectRefreshPersistsToAuthFile(t *testing.T) {
	rec := &claudeDirectRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"fresh-token","expires_in":3600}`)
		case "/v1/messages":
			rec.mu.Lock()
			rec.headers = append(rec.headers, r.Header.Clone())
			n := len(rec.headers)
			rec.mu.Unlock()
			if n == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"expired"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, claudeDirectReplyJSON("ok"))
		}
	}))
	t.Cleanup(server.Close)
	c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
	claudeDirectWriteAuthFile(t, c, "saved-stale")
	claudeDirectWriteCredentialsFile(t, home, "file-token", "refresh-2")

	out, err := c.ChatDirect(context.Background(), ChatRequest{
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil || out.Content != "ok" {
		t.Fatalf("%+v %v", out, err)
	}
	creds, err := c.load()
	if err != nil || creds.Token != "fresh-token" {
		t.Fatalf("refreshed token not persisted: %+v %v", creds, err)
	}
}

func TestClaudeDirectCredentialDiscoveryOrderAndFallback(t *testing.T) {
	t.Run("auth file wins", func(t *testing.T) {
		rec := &claudeDirectRecorder{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec.mu.Lock()
			rec.headers = append(rec.headers, r.Header.Clone())
			rec.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, claudeDirectReplyJSON("ok"))
		}))
		t.Cleanup(server.Close)
		c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
		claudeDirectWriteAuthFile(t, c, "auth-token")
		claudeDirectWriteCredentialsFile(t, home, "file-token", "")

		out, err := c.ChatDirect(context.Background(), ChatRequest{
			Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil || out.Content != "ok" {
			t.Fatalf("%+v %v", out, err)
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if len(rec.headers) != 1 || rec.headers[0].Get("Authorization") != "Bearer auth-token" {
			t.Fatalf("expected the saved token to win, got %v", rec.headers)
		}
	})
	t.Run("stale auth file falls back", func(t *testing.T) {
		rec := &claudeDirectRecorder{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec.mu.Lock()
			rec.headers = append(rec.headers, r.Header.Clone())
			n := len(rec.headers)
			rec.mu.Unlock()
			if n == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"expired"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, claudeDirectReplyJSON("ok"))
		}))
		t.Cleanup(server.Close)
		c, _, home := claudeDirectTestEnv(t, server.URL+"/v1/messages", server.URL+"/oauth/token")
		claudeDirectWriteAuthFile(t, c, "stale-auth")
		claudeDirectWriteCredentialsFile(t, home, "file-token", "")

		out, err := c.ChatDirect(context.Background(), ChatRequest{
			Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil || out.Content != "ok" {
			t.Fatalf("%+v %v", out, err)
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if len(rec.headers) != 2 || rec.headers[0].Get("Authorization") != "Bearer stale-auth" || rec.headers[1].Get("Authorization") != "Bearer file-token" {
			t.Fatalf("expected fallback to the credentials file, got %v", rec.headers)
		}
	})
}

func TestClaudeDirectCredsExpiresAtNormalization(t *testing.T) {
	for raw, want := range map[string]int64{
		`{"claudeAiOauth":{"accessToken":"a","expiresAt":1893456000}}`:    1893456000,
		`{"claudeAiOauth":{"accessToken":"a","expiresAt":1893456000000}}`: 1893456000,
	} {
		creds, ok := claudeDirectCredsFromJSON([]byte(raw))
		if !ok || creds.ExpiresAt != want {
			t.Fatalf("%s -> %+v, want %d", raw, creds, want)
		}
	}
	if _, ok := claudeDirectCredsFromJSON([]byte(`{"claudeAiOauth":{"refreshToken":"r"}}`)); ok {
		t.Fatal("a file without an access token must not yield credentials")
	}
}

func TestClaudeDirectRetryAfterClamp(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"5":    5 * time.Second,
		"9999": claudeDirectMax429Wait,
		"x":    claudeDirectMin429Wait,
		"0":    claudeDirectMin429Wait,
	} {
		if got := claudeDirectRetryAfter(raw); got != want {
			t.Fatalf("%q -> %s, want %s", raw, got, want)
		}
	}
}

func TestLiveDirectChat(t *testing.T) {
	if os.Getenv("FLOCKR_LIVE_TEST") == "" {
		t.Skip("FLOCKR_LIVE_TEST not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := NewClaudeClient("").ChatDirect(ctx, ChatRequest{
		Model:    DefaultClaudeModel,
		Messages: []ChatMessage{{Role: "user", Content: "Reply with: ok"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(out.Content), "ok") {
		t.Fatalf("unexpected reply %q", out.Content)
	}
}
