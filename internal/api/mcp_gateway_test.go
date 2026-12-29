package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/codemode"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

func newTestGatewayServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	var apiSrv *httptest.Server
	apiSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"openapi":"3.0.3",
				"info":{"title":"Exa Mock"},
				"servers":[{"url":"` + apiSrv.URL + `"}],
				"paths":{
					"/search":{
						"post":{
							"operationId":"search",
							"summary":"Search the web",
							"requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"query":{"type":"string"}}}}}}
						}
					}
				}
			}`))
		case "/search":
			if r.Header.Get("x-api-key") != "exa-live-key" {
				http.Error(w, "bad key", http.StatusUnauthorized)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"title": "Hit for " + body["query"].(string)}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(apiSrv.Close)

	var mu sync.Mutex
	configs := map[string]codemode.ConnectorConfig{
		"exa": {
			Name:        "exa",
			Kind:        "openapi",
			URL:         apiSrv.URL,
			BaseURL:     apiSrv.URL,
			SpecURL:     apiSrv.URL + "/openapi.json",
			SpecFormat:  "openapi",
			Description: "Exa web search",
			Auth:        codemode.AuthConfig{Type: "static", Headers: map[string]string{"x-api-key": "{{EXA_API_KEY}}"}},
			Enabled:     true,
			Builtin:     true,
		},
	}

	s := &Server{}
	s.registry = &codemode.ConnectorRegistry{
		HTTPClient: apiSrv.Client(),
		ResolveSecret: func(name string) string {
			if name == "EXA_API_KEY" {
				return "exa-live-key"
			}
			return ""
		},
		LoadConfigs: func(_ context.Context) ([]codemode.ConnectorConfig, error) {
			mu.Lock()
			defer mu.Unlock()
			out := make([]codemode.ConnectorConfig, 0, len(configs))
			for _, c := range configs {
				out = append(out, c)
			}
			return out, nil
		},
		SaveConfig: func(_ context.Context, cfg codemode.ConnectorConfig) error {
			mu.Lock()
			defer mu.Unlock()
			configs[cfg.Name] = cfg
			return nil
		},
		DeleteConfig: func(_ context.Context, name string) error {
			mu.Lock()
			defer mu.Unlock()
			delete(configs, name)
			return nil
		},
	}
	return s, apiSrv
}

func postMCP(t *testing.T, handler http.Handler, token string, payload map[string]any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestMCPGatewayAuthAndTools(t *testing.T) {
	t.Setenv("FLOCKR_MCP_TOKEN", "secret-mcp-tok")
	s, _ := newTestGatewayServer(t)
	h := s.Handler()

	code, _ := postMCP(t, h, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", code)
	}

	code, initRes := postMCP(t, h, "secret-mcp-tok", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on initialize, got %d", code)
	}
	result := initRes["result"].(map[string]any)
	info := result["serverInfo"].(map[string]any)
	if info["name"] != "flockr-codemode" {
		t.Fatalf("unexpected serverInfo: %#v", info)
	}

	code, listRes := postMCP(t, h, "secret-mcp-tok", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on tools/list, got %d", code)
	}
	toolsList := listRes["result"].(map[string]any)["tools"].([]any)
	if len(toolsList) != 4 {
		t.Fatalf("expected 4 gateway tools, got %d", len(toolsList))
	}

	code, searchRes := postMCP(t, h, "secret-mcp-tok", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "search",
			"arguments": map[string]any{"query": "exa search"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on search, got %d", code)
	}
	searchText := searchRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(searchText, "exa.search") {
		t.Fatalf("expected exa.search in search output, got %s", searchText)
	}

	code, execRes := postMCP(t, h, "secret-mcp-tok", map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "execute",
			"arguments": map[string]any{
				"code": `async () => {
					const desc = await codemode.describe("exa.search");
					const res = await exa.search({ body: { query: "flockr" } });
					return { path: desc.path, title: res.results[0].title };
				}`,
			},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on execute, got %d", code)
	}
	execText := execRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(execText, "Hit for flockr") {
		t.Fatalf("expected Hit for flockr in execute output, got %s", execText)
	}

	code, callRes := postMCP(t, h, "secret-mcp-tok", map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "call",
			"arguments": map[string]any{
				"calls": []map[string]any{
					{"path": "exa.search", "input": map[string]any{"body": map[string]any{"query": "batch"}}},
					{"path": "exa.unknownMethod", "input": map[string]any{}},
				},
			},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on call, got %d", code)
	}
	callText := callRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var outcomes []codemode.CallOutcome
	if err := json.Unmarshal([]byte(callText), &outcomes); err != nil {
		t.Fatalf("decode call outcomes: %v (%s)", err, callText)
	}
	if len(outcomes) != 2 || !outcomes[0].OK || outcomes[1].OK {
		t.Fatalf("unexpected call outcomes: %+v", outcomes)
	}

	code, docsRes := postMCP(t, h, "secret-mcp-tok", map[string]any{
		"jsonrpc": "2.0",
		"id":      6,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "docs",
			"arguments": map[string]any{"query": "rules"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on docs, got %d", code)
	}
	docsText := docsRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(docsText, "docs") {
		t.Fatalf("unexpected docs response: %s", docsText)
	}
}

func TestAgentIntegrationsToolsAndCodemodeExec(t *testing.T) {
	s, apiSrv := newTestGatewayServer(t)
	agent := sqlcgen.ActorsAgent{
		ID:                  "agent-1",
		AllowedIntegrations: []byte(`["docs","github"]`),
	}

	out, err := s.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:       "tc1",
		Type:     "function",
		Function: llm.ToolFunction{Name: "integrations_list", Arguments: `{}`},
	})
	if err != nil || !strings.Contains(out, `"exa"`) {
		t.Fatalf("expected exa in integrations_list, got %s err=%v", out, err)
	}

	out, err = s.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:   "tc2",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "integrations_add",
			Arguments: `{"name":"exa_two","url":"` + apiSrv.URL + `/openapi.json","auth":{"type":"header","name":"x-api-key","secret_ref":"EXA_API_KEY"}}`,
		},
	})
	if err != nil || !strings.Contains(out, `"exa_two"`) {
		t.Fatalf("expected exa_two added, got %s err=%v", out, err)
	}

	out, err = s.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:   "tc3",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "codemode_exec",
			Arguments: `{"code":"const r = await exa_two.search({ body: { query: 'agent' } }); return r.results[0].title;"}`,
		},
	})
	if err != nil || !strings.Contains(out, "Hit for agent") {
		t.Fatalf("expected Hit for agent from codemode_exec, got %s err=%v", out, err)
	}

	out, err = s.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:       "tc4",
		Type:     "function",
		Function: llm.ToolFunction{Name: "integrations_remove", Arguments: `{"name":"exa_two"}`},
	})
	if err != nil || !strings.Contains(out, `"removed":true`) {
		t.Fatalf("expected removed:true, got %s err=%v", out, err)
	}
}
