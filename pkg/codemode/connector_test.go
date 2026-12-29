package codemode

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestBundledSpecsLoadAndParse(t *testing.T) {
	for name := range bundledSpecFiles {
		raw, err := BundledSpec(name)
		if err != nil {
			t.Fatalf("BundledSpec(%s): %v", name, err)
		}
		view, err := ParseSpecBytes(raw, "openapi")
		if err != nil {
			t.Fatalf("ParseSpecBytes(%s): %v", name, err)
		}
		ops := ApiOperations(view)
		if len(ops) == 0 {
			t.Fatalf("expected operations in bundled spec %s", name)
		}
	}
	if want := 10 + len(extraConnectors); len(BuiltinConnectors()) != want {
		t.Fatalf("expected %d builtin connectors, got %d", want, len(BuiltinConnectors()))
	}
}

func TestOpenAPIAndSwaggerParsing(t *testing.T) {
	yamlSpec := `
openapi: 3.0.3
info:
  title: Demo API
servers:
  - url: https://api.demo.test/v1
paths:
  /items/{id}:
    get:
      operationId: getItem
      summary: Fetch one item
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: string
        - name: verbose
          in: query
          schema:
            type: boolean
  /items:
    post:
      operationId: createItem
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/ItemInput'
components:
  schemas:
    ItemInput:
      type: object
      properties:
        name:
          type: string
`
	view, err := ParseSpecBytes([]byte(yamlSpec), "openapi")
	if err != nil {
		t.Fatalf("ParseSpecBytes YAML: %v", err)
	}
	ops := ApiOperations(view)
	if len(ops) != 2 {
		t.Fatalf("expected 2 operations, got %d", len(ops))
	}
	var createOp *ApiOperation
	for i := range ops {
		if ops[i].Name == "createItem" {
			createOp = &ops[i]
		}
	}
	if createOp == nil {
		t.Fatalf("missing createItem op: %+v", ops)
	}
	inlined := InlineRefs(OperationInputSchema(createOp.Endpoint), view.Schemas, 0).(map[string]any)
	props := inlined["properties"].(map[string]any)
	body := props["body"].(map[string]any)
	if body["type"] != "object" {
		t.Fatalf("expected inlined object schema, got %#v", body)
	}

	swaggerSpec := `{
		"swagger": "2.0",
		"host": "api.demo.test",
		"basePath": "/api",
		"schemes": ["https"],
		"paths": {
			"/conversations.list": {
				"get": {
					"operationId": "conversations_list",
					"summary": "Lists all channels",
					"parameters": [
						{"name": "limit", "in": "query", "type": "integer"}
					]
				}
			}
		}
	}`
	swView, err := ParseSpecBytes([]byte(swaggerSpec), "swagger")
	if err != nil {
		t.Fatalf("ParseSpecBytes Swagger: %v", err)
	}
	swOps := ApiOperations(swView)
	if len(swOps) != 1 || swOps[0].Name != "conversations_list" || swOps[0].Endpoint.Path != "/api/conversations.list" {
		t.Fatalf("unexpected swagger ops: %+v", swOps)
	}
}

func TestSecretTemplatesAndAuth(t *testing.T) {
	secrets := map[string]string{
		"EXA_API_KEY": "exa-secret-1",
		"TWILIO_USER": "AC123",
		"TWILIO_PASS": "pw456",
	}
	resolve := func(k string) string { return secrets[k] }

	staticAuth := AuthConfig{
		Type:    "static",
		Headers: map[string]string{"x-api-key": "{{EXA_API_KEY}}"},
		Query:   map[string]string{"k": "{{EXA_API_KEY}}"},
	}
	hdrs, err := ResolveAuthHeaders(staticAuth, resolve, nil)
	if err != nil || hdrs["x-api-key"] != "exa-secret-1" {
		t.Fatalf("unexpected static headers: %v err=%v", hdrs, err)
	}
	q, err := ResolveAuthQuery(staticAuth, resolve)
	if err != nil || q["k"] != "exa-secret-1" {
		t.Fatalf("unexpected static query: %v err=%v", q, err)
	}

	basicAuth := AuthConfig{Type: "basic", Username: "{{TWILIO_USER}}", Password: "{{TWILIO_PASS}}"}
	bh, err := ResolveAuthHeaders(basicAuth, resolve, nil)
	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("AC123:pw456"))
	if err != nil || bh["Authorization"] != wantBasic {
		t.Fatalf("unexpected basic auth: %v err=%v", bh, err)
	}

	cfg := ConnectorConfig{
		Name:    "acme",
		Kind:    "openapi",
		BaseURL: "{{ACME_API_URL}}",
		SpecURL: "{{ACME_API_URL}}/spec.json",
		Auth:    AuthConfig{Type: "static", Headers: map[string]string{"x-api-key": "{{ACME_API_KEY}}"}},
	}
	missing := MissingSecrets(cfg, resolve)
	if len(missing) != 2 || missing[0] != "ACME_API_KEY" || missing[1] != "ACME_API_URL" {
		t.Fatalf("unexpected missing secrets: %v", missing)
	}
}

func TestDetectIntegrationAutoDetect(t *testing.T) {
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"name":"Demo MCP"},"instructions":"Demo MCP server"}}`))
	}))
	defer mcpSrv.Close()

	det, err := DetectIntegration(context.Background(), mcpSrv.Client(), mcpSrv.URL)
	if err != nil || det.Kind != "mcp" || det.Description != "Demo MCP server" {
		t.Fatalf("unexpected MCP detection: %+v err=%v", det, err)
	}

	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"openapi":"3.1.0","info":{"title":"Billing API"},"servers":[{"url":"https://billing.example.com"}],"paths":{}}`))
	}))
	defer oaSrv.Close()

	det, err = DetectIntegration(context.Background(), oaSrv.Client(), oaSrv.URL+"/openapi.json")
	if err != nil || det.Kind != "openapi" || det.URL != "https://billing.example.com" || det.SpecURL != oaSrv.URL+"/openapi.json" || det.Description != "Billing API" {
		t.Fatalf("unexpected OpenAPI detection: %+v err=%v", det, err)
	}

	gqlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["method"] == "initialize" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"__typename":"Query"}}`))
	}))
	defer gqlSrv.Close()

	det, err = DetectIntegration(context.Background(), gqlSrv.Client(), gqlSrv.URL)
	if err != nil || det.Kind != "graphql" {
		t.Fatalf("unexpected GraphQL detection: %+v err=%v", det, err)
	}
}

func TestRegistrySearchDescribeCallAndCRUD(t *testing.T) {
	var apiSrv *httptest.Server
	apiSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"openapi":"3.0.3",
				"info":{"title":"Widget API"},
				"servers":[{"url":"` + apiSrv.URL + `"}],
				"paths":{
					"/widgets/{id}":{
						"get":{
							"operationId":"getWidget",
							"summary":"Get a widget by ID",
							"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}]
						}
					}
				}
			}`))
		case "/widgets/w42":
			if r.Header.Get("X-Api-Key") != "secret-key-9" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"w42","name":"Sprocket"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	var mu sync.Mutex
	store := map[string]ConnectorConfig{}
	reg := &ConnectorRegistry{
		HTTPClient: apiSrv.Client(),
		ResolveSecret: func(name string) string {
			if name == "WIDGET_KEY" {
				return "secret-key-9"
			}
			return ""
		},
		LoadConfigs: func(_ context.Context) ([]ConnectorConfig, error) {
			mu.Lock()
			defer mu.Unlock()
			out := make([]ConnectorConfig, 0, len(store))
			for _, v := range store {
				out = append(out, v)
			}
			return out, nil
		},
		SaveConfig: func(_ context.Context, cfg ConnectorConfig) error {
			mu.Lock()
			defer mu.Unlock()
			store[cfg.Name] = cfg
			return nil
		},
		DeleteConfig: func(_ context.Context, name string) error {
			mu.Lock()
			defer mu.Unlock()
			delete(store, name)
			return nil
		},
	}

	added, err := reg.Add(context.Background(), AddIntegrationInput{
		Name: "widgets",
		URL:  apiSrv.URL + "/openapi.json",
		Auth: &AuthConfig{Type: "header", Name: "X-Api-Key", SecretRef: "WIDGET_KEY"},
	})
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}
	if added.Kind != "openapi" || added.Methods != 2 || added.Status != "ready" {
		t.Fatalf("unexpected Add result: %+v", added)
	}

	searchRes, err := reg.Search(context.Background(), "get widget", "", 10)
	if err != nil || len(searchRes.Results) == 0 || searchRes.Results[0].Path != "widgets.getWidget" {
		t.Fatalf("unexpected Search result: %+v err=%v", searchRes, err)
	}

	desc, err := reg.Describe(context.Background(), "widgets.getWidget")
	if err != nil || desc.Kind != "method" || !strings.Contains(desc.Types, "getWidget") {
		t.Fatalf("unexpected Describe result: %+v err=%v", desc, err)
	}

	val, err := reg.Call(context.Background(), "widgets", "getWidget", map[string]any{"id": "w42"})
	if err != nil {
		t.Fatalf("Call failed: %v", err)
	}
	m := val.(map[string]any)
	if m["name"] != "Sprocket" {
		t.Fatalf("unexpected Call value: %#v", val)
	}

	reqVal, err := reg.Call(context.Background(), "widgets", "request", map[string]any{"path": "/widgets/w42", "method": "GET"})
	if err != nil {
		t.Fatalf("request Call failed: %v", err)
	}
	if reqVal.(apiResponse).Status != 200 {
		t.Fatalf("unexpected request status: %#v", reqVal)
	}

	if _, err := reg.Call(context.Background(), "widgets", "request", map[string]any{"path": "https://evil.example.com/steal"}); err == nil {
		t.Fatalf("expected origin lock to block cross-origin path")
	}

	typo := reg.CallPath(context.Background(), "widgets.getWidgt", map[string]any{})
	if typo.OK || !strings.Contains(typo.Error, "widgets.getWidget") {
		t.Fatalf("expected closest suggestion on typo, got %+v", typo)
	}

	if err := reg.Remove(context.Background(), "widgets"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	list, _ := reg.ListConnectors(context.Background())
	if len(list) != 0 {
		t.Fatalf("expected empty list after remove, got %+v", list)
	}
}

func TestWorkerdConnectorGlobalsAndArrowSyntax(t *testing.T) {
	caller := func(_ context.Context, name string, args json.RawMessage) (string, error) {
		switch name {
		case "codemode.search":
			return `{"results":[{"path":"acme.postMessage","score":6}],"total":1}`, nil
		case "acme.postMessage":
			var in map[string]any
			_ = json.Unmarshal(args, &in)
			out, _ := json.Marshal(map[string]any{"ok": true, "channel": in["channel"]})
			return string(out), nil
		case "integrations.list":
			return `[{"name":"acme","kind":"openapi"}]`, nil
		case "sandbox_read_file":
			return `{"content":"hello"}`, nil
		default:
			return `{}`, nil
		}
	}

	res, err := RunWithGlobals(
		context.Background(),
		`async () => {
			const found = await codemode.search("post acme");
			const posted = await acme.postMessage({ channel: "#general" });
			const ints = await integrations.list();
			const file = await tools.sandbox_read_file({ path: "a.txt" });
			return { first: found.results[0].path, channel: posted.channel, count: ints.length, text: file.content };
		}`,
		[]string{"codemode.*", "acme.*", "integrations.*", "sandbox_*"},
		[]string{"acme"},
		caller,
	)
	if err != nil {
		t.Fatalf("RunWithGlobals failed: %v", err)
	}
	m := res.Value.(map[string]any)
	if m["first"] != "acme.postMessage" || m["channel"] != "#general" || m["count"] != float64(1) || m["text"] != "hello" {
		t.Fatalf("unexpected RunWithGlobals value: %#v", res.Value)
	}
}
