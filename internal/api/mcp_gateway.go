package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/simonbalfe/flockr/pkg/codemode"
	"github.com/simonbalfe/flockr/pkg/docs"
)

const maxMCPBatchCalls = 25

func (s *Server) execCodemodeGlobalCall(ctx context.Context, name string, rawArgs json.RawMessage, allowed, excluded map[string]bool) (string, bool, error) {
	connName, methodName, ok := strings.Cut(name, ".")
	if !ok || connName == "" || methodName == "" {
		return "", false, nil
	}
	reg := s.ConnectorRegistry()
	switch connName {
	case "codemode":
		var in map[string]any
		_ = json.Unmarshal(rawArgs, &in)
		if in == nil {
			in = map[string]any{}
		}
		switch methodName {
		case "search":
			q, _ := in["query"].(string)
			connFilter, _ := in["connector"].(string)
			limit := 20
			if v, ok := in["limit"].(float64); ok && v > 0 {
				limit = int(v)
			}
			res, err := reg.Search(ctx, q, connFilter, limit)
			if err != nil {
				return "", true, err
			}
			out, _ := json.Marshal(res)
			return string(out), true, nil
		case "describe":
			p, _ := in["path"].(string)
			res, err := reg.Describe(ctx, p)
			if err != nil {
				return "", true, err
			}
			out, _ := json.Marshal(res)
			return string(out), true, nil
		case "connectors":
			list, err := reg.ListConnectors(ctx)
			if err != nil {
				return "", true, err
			}
			out, _ := json.Marshal(list)
			return string(out), true, nil
		default:
			return "", true, fmt.Errorf("unknown codemode method %q", methodName)
		}

	case "integrations":
		return s.execIntegrationsManagementTool(ctx, name, string(rawArgs))

	case "github":
		if allowed != nil && !allowed["github"] {
			return "", true, fmt.Errorf("github integration is disabled for this agent")
		}
		var args map[string]any
		_ = json.Unmarshal(rawArgs, &args)
		if args == nil {
			args = map[string]any{}
		}
		toolName := methodName
		if !strings.HasPrefix(toolName, "github_") {
			toolName = "github_" + toolName
		}
		out, err := s.execGitHubTool(ctx, toolName, args)
		return out, true, err

	default:
		lc := strings.ToLower(connName)
		if excluded != nil && excluded[lc] {
			return "", true, fmt.Errorf("connector %q is excluded for this agent", connName)
		}
		var args map[string]any
		_ = json.Unmarshal(rawArgs, &args)
		if args == nil {
			args = map[string]any{}
		}
		val, err := reg.Call(ctx, connName, methodName, args)
		if err != nil {
			return "", true, err
		}
		out, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprint(val), true, nil
		}
		return string(out), true, nil
	}
}

func (s *Server) handleMCPGateway(w http.ResponseWriter, r *http.Request) {
	if !mcpOriginAllowed(r) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("origin not allowed"))
		return
	}
	if token := s.resolveSecretValue("FLOCKR_MCP_TOKEN"); token != "" {
		authz := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(authz), []byte(token)) != 1 {
			writeErr(w, http.StatusUnauthorized, fmt.Errorf("invalid mcp bearer token"))
			return
		}
	}

	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   map[string]any{"code": -32700, "message": err.Error()},
		})
		return
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	modern, eraErr := mcpRequestEra(r, req.Method, req.Params)
	stream := newMCPToolStream(w, req.Params)
	reply := func(result map[string]any) {
		if modern {
			result = finishMCPResult(result, req.Method)
		}
		stream.finish(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
	}
	failWith := func(status int, e *mcpError) {
		writeJSON(w, status, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": e})
	}
	fail := func(code int, msg string) {
		failWith(http.StatusOK, &mcpError{Code: code, Message: msg})
	}
	if eraErr != nil {
		failWith(http.StatusBadRequest, eraErr)
		return
	}
	if isMCPSkillMethod(req.Method) {
		result, err := s.mcpSkillMethod(r, req.Method, req.Params)
		if err != nil {
			failWith(http.StatusOK, asMCPError(err))
			return
		}
		reply(result)
		return
	}
	if modern {
		switch req.Method {
		case "server/discover":
			reply(mcpDiscoverResult(s.mcpInstructionsFor(r.Context(), r.URL.Query())))
			return
		case "subscriptions/listen":
			s.serveMCPSubscription(w, r, req.ID, req.Params)
			return
		case "events/list", "events/poll", "events/stream":
			result, err := s.serveMCPEvents(w, r, req.Method, req.ID, req.Params)
			if err != nil {
				failWith(http.StatusOK, asMCPError(err))
			} else if result != nil {
				reply(result)
			}
			return
		case "tools/list", "tools/call":
		default:
			failWith(http.StatusNotFound, &mcpError{Code: -32601, Message: "method not found: " + req.Method})
			return
		}
	}

	switch req.Method {
	case "initialize":
		reply(map[string]any{
			"protocolVersion": mcpLegacyVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}, "prompts": map[string]any{}, "resources": map[string]any{}},
			"serverInfo":      mcpServerInfo(),
			"instructions":    s.mcpInstructionsFor(r.Context(), r.URL.Query()),
		})
	case "ping":
		reply(map[string]any{})
	case "tools/list":
		reply(map[string]any{"tools": s.mcpGatewayToolDefs(r.Context())})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			fail(-32602, err.Error())
			return
		}
		if len(params.Arguments) == 0 {
			params.Arguments = json.RawMessage(`{}`)
		}
		text, err := s.execMCPGatewayTool(r.Context(), parseMCPSkillFilter(r.URL.Query()), params.Name, params.Arguments, stream)
		if r.Context().Err() != nil {
			return
		}
		if err != nil {
			reply(map[string]any{
				"content": []map[string]any{{"type": "text", "text": "Error: " + err.Error()}},
				"isError": true,
			})
			return
		}
		reply(map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		})
	default:
		fail(-32601, "method not found: "+req.Method)
	}
}

func (s *Server) mcpGatewayConnectorList(ctx context.Context) string {
	active, err := s.ConnectorRegistry().ActiveConnectors(ctx)
	if err != nil || len(active) == 0 {
		return ""
	}
	lines := make([]string, 0, len(active))
	for _, c := range active {
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", c.Name, c.NormalizedKind(), c.Description))
	}
	return "\n\nConnectors:\n" + strings.Join(lines, "\n")
}

func (s *Server) mcpGatewayToolDefs(ctx context.Context) []map[string]any {
	connList := s.mcpGatewayConnectorList(ctx)
	return append([]map[string]any{
		{
			"name":        "search",
			"description": "Find connector methods with JavaScript or a keyword query. Pass code (async arrow function using codemode.search, codemode.describe, codemode.connectors) or query." + connList,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":      map[string]any{"type": "string", "description": "JavaScript async arrow function to execute against codemode.*"},
					"query":     map[string]any{"type": "string", "description": "Keyword search query (alternative to code)"},
					"connector": map[string]any{"type": "string", "description": "Optional connector name filter"},
					"limit":     map[string]any{"type": "integer", "description": "Optional max results"},
				},
			},
		},
		{
			"name":        "execute",
			"description": "Run JavaScript inside Flockr's Cloudflare workerd V8 isolate with all active connectors as globals (connector.method(input)), plus codemode.*, integrations.*, and github.*." + connList,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code": map[string]any{"type": "string", "description": "JavaScript async arrow function or body to execute"},
				},
				"required": []string{"code"},
			},
		},
		{
			"name":        "call",
			"description": "Call one or more connector methods concurrently without writing JS. Pass calls as { path, input } or [{ path, input }, ...] (max 25)." + connList,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"calls": map[string]any{
						"description": "One { path, input } object or an array of { path, input } objects",
					},
				},
				"required": []string{"calls"},
			},
		},
		{
			"name":        "docs",
			"description": "Find and read the skills and docs stored in Flockr. Pass query with the task in plain words to get the best matching skills, path to read a doc or skill:// address, or name to read a skill by its name.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "The task in plain words, or keywords"},
					"path":  map[string]any{"type": "string", "description": "Exact doc path to read"},
					"name":  map[string]any{"type": "string", "description": "Skill name, such as the last folder of its address, or doc name to read"},
					"limit": map[string]any{"type": "integer", "description": "Max search results (skills: 5, docs: 10)"},
				},
			},
		},
	}, decisionToolDefs()...)
}

func (s *Server) execMCPGatewayTool(ctx context.Context, filter mcpSkillFilter, name string, rawArgs json.RawMessage, stream *mcpToolStream) (string, error) {
	switch name {
	case "decision_ask":
		return s.execDecisionAsk(ctx, rawArgs)

	case "decision_answer":
		return s.execDecisionAnswer(ctx, rawArgs, stream)

	case "search":
		var in struct {
			Code      string `json:"code"`
			Query     string `json:"query"`
			Connector string `json:"connector"`
			Limit     int    `json:"limit"`
		}
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return "", err
		}
		if strings.TrimSpace(in.Code) != "" {
			res, err := codemode.RunWithGlobals(ctx, in.Code, []string{"codemode.*"}, nil, func(callCtx context.Context, toolName string, callArgs json.RawMessage) (string, error) {
				out, handled, cerr := s.execCodemodeGlobalCall(callCtx, toolName, callArgs, nil, nil)
				if handled {
					return out, cerr
				}
				return "", fmt.Errorf("tool %q is not available in search", toolName)
			})
			if err != nil {
				return "", err
			}
			return formatMCPValue(res.Value), nil
		}
		if strings.TrimSpace(in.Query) == "" {
			return "", fmt.Errorf("search requires code or query")
		}
		res, err := s.ConnectorRegistry().Search(ctx, in.Query, in.Connector, in.Limit)
		if err != nil {
			return "", err
		}
		raw, _ := json.Marshal(res)
		return string(raw), nil

	case "execute":
		var in struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return "", err
		}
		if strings.TrimSpace(in.Code) == "" {
			return "", fmt.Errorf("code is required")
		}
		allowlist := []string{"codemode.*", "integrations.*", "github.*"}
		globals := []string{"github"}
		if active, err := s.ConnectorRegistry().ActiveConnectors(ctx); err == nil {
			for _, c := range active {
				lc := strings.ToLower(strings.TrimSpace(c.Name))
				if lc != "" {
					allowlist = append(allowlist, lc+".*")
					globals = append(globals, lc)
				}
			}
		}
		res, err := codemode.RunWithGlobals(ctx, in.Code, allowlist, globals, func(callCtx context.Context, toolName string, callArgs json.RawMessage) (string, error) {
			out, handled, cerr := s.execCodemodeGlobalCall(callCtx, toolName, callArgs, nil, nil)
			if handled {
				return out, cerr
			}
			return "", fmt.Errorf("unknown tool %q", toolName)
		})
		if err != nil {
			return "", err
		}
		return formatMCPValue(res.Value), nil

	case "call":
		var in struct {
			Calls json.RawMessage `json:"calls"`
		}
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return "", err
		}
		type methodCall struct {
			Path  string         `json:"path"`
			Input map[string]any `json:"input"`
		}
		var calls []methodCall
		trimmed := strings.TrimSpace(string(in.Calls))
		if strings.HasPrefix(trimmed, "[") {
			if err := json.Unmarshal(in.Calls, &calls); err != nil {
				return "", fmt.Errorf("invalid calls array: %w", err)
			}
		} else if strings.HasPrefix(trimmed, "{") {
			var single methodCall
			if err := json.Unmarshal(in.Calls, &single); err != nil {
				return "", fmt.Errorf("invalid calls object: %w", err)
			}
			calls = []methodCall{single}
		} else {
			return "", fmt.Errorf("calls must be an object or array")
		}
		if len(calls) == 0 {
			return "", fmt.Errorf("calls must not be empty")
		}
		if len(calls) > maxMCPBatchCalls {
			return "", fmt.Errorf("too many calls (max %d)", maxMCPBatchCalls)
		}
		outcomes := make([]codemode.CallOutcome, len(calls))
		var wg sync.WaitGroup
		for i, c := range calls {
			wg.Add(1)
			go func(idx int, mc methodCall) {
				defer wg.Done()
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mc.Path)), "github.") {
					method := strings.TrimPrefix(strings.TrimSpace(mc.Path), "github.")
					toolName := method
					if !strings.HasPrefix(toolName, "github_") {
						toolName = "github_" + toolName
					}
					out, err := s.execGitHubTool(ctx, toolName, mc.Input)
					if err != nil {
						outcomes[idx] = codemode.CallOutcome{Path: mc.Path, OK: false, Error: err.Error()}
						return
					}
					var val any
					if json.Unmarshal([]byte(out), &val) != nil {
						val = out
					}
					outcomes[idx] = codemode.CallOutcome{Path: mc.Path, OK: true, Value: val}
					return
				}
				outcomes[idx] = s.ConnectorRegistry().CallPath(ctx, mc.Path, mc.Input)
			}(i, c)
		}
		wg.Wait()
		raw, _ := json.Marshal(outcomes)
		return string(raw), nil

	case "docs":
		return s.execMCPGatewayDocs(ctx, filter, rawArgs)

	default:
		return "", fmt.Errorf("unknown tool %q", name)
	}
}

func (s *Server) execMCPGatewayDocs(ctx context.Context, filter mcpSkillFilter, rawArgs json.RawMessage) (string, error) {
	var in struct {
		Query string `json:"query"`
		Path  string `json:"path"`
		Name  string `json:"name"`
		Limit int    `json:"limit"`
	}
	_ = json.Unmarshal(rawArgs, &in)
	if s.PG == nil {
		return `{"docs":[]}`, nil
	}
	target := strings.TrimSpace(in.Path)
	if target == "" {
		target = strings.TrimSpace(in.Name)
	}
	if target == mcpSkillIndexName {
		target = mcpSkillIndexURI
	}
	if strings.HasPrefix(target, "skill://") {
		cat, err := s.mcpSkillCatalog(ctx, mcpSkillFilter{project: filter.project, exclude: filter.exclude})
		if err != nil {
			return "", err
		}
		body, ok := cat.files[target]
		if !ok {
			return "", fmt.Errorf("skill %q not found", target)
		}
		raw, _ := json.Marshal(map[string]any{"path": target, "body": body})
		return string(raw), nil
	}
	excluded := func(docPath string) bool {
		if docs.IsSuggestionPath(docPath) {
			return true
		}
		parts := strings.Split(docPath, "/")
		return len(parts) >= 4 && parts[0] == "skills" && filter.exclude[strings.ToLower(parts[2])]
	}
	if target != "" {
		if doc, err := s.PG.GetDoc(ctx, target); err == nil {
			raw, _ := json.Marshal(map[string]any{
				"path":     doc.Path,
				"group_id": doc.GroupID,
				"version":  doc.Version,
				"body":     doc.Body,
			})
			return string(raw), nil
		}
		stored, err := s.PG.ListDocs(ctx)
		if err != nil {
			return "", err
		}
		byName := func() (string, bool, error) {
			cat, err := s.mcpSkillCatalog(ctx, mcpSkillFilter{project: filter.project})
			if err != nil {
				return "", false, err
			}
			sk, ok := cat.named(target)
			if !ok || filter.exclude[strings.ToLower(sk.name)] {
				return "", false, nil
			}
			for _, d := range stored {
				if mcpSkillURI(d.Path) == sk.URI {
					raw, _ := json.Marshal(map[string]any{
						"path":     d.Path,
						"uri":      sk.URI,
						"group_id": d.GroupID,
						"version":  d.Version,
						"body":     d.Body,
					})
					return string(raw), true, nil
				}
			}
			return "", false, nil
		}
		if in.Path == "" {
			if out, ok, err := byName(); ok || err != nil {
				return out, err
			}
		}
		lower := strings.ToLower(target)
		for _, d := range stored {
			if excluded(d.Path) {
				continue
			}
			if strings.EqualFold(d.Path, target) || strings.HasSuffix(strings.ToLower(d.Path), "/"+lower) || strings.HasSuffix(strings.ToLower(d.Path), "/"+lower+".md") || strings.EqualFold(strings.TrimSuffix(d.Path, ".md"), target) {
				raw, _ := json.Marshal(map[string]any{
					"path":     d.Path,
					"group_id": d.GroupID,
					"version":  d.Version,
					"body":     d.Body,
				})
				return string(raw), nil
			}
		}
		if in.Path != "" {
			if out, ok, err := byName(); ok || err != nil {
				return out, err
			}
		}
		return "", fmt.Errorf("doc %q not found", target)
	}

	stored, err := s.PG.ListDocs(ctx)
	if err != nil {
		return "", err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 10
	}
	q := strings.ToLower(strings.TrimSpace(in.Query))
	type docMatch struct {
		Path    string `json:"path"`
		GroupID string `json:"group_id"`
		Version int32  `json:"version"`
		Snippet string `json:"snippet"`
	}
	matches := make([]docMatch, 0, limit)
	for _, d := range stored {
		if excluded(d.Path) {
			continue
		}
		if q != "" && (strings.HasPrefix(d.Path, "skills/") || !strings.Contains(strings.ToLower(d.Path), q) && !strings.Contains(strings.ToLower(d.Body), q)) {
			continue
		}
		snippet := strings.TrimSpace(d.Body)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		matches = append(matches, docMatch{
			Path:    d.Path,
			GroupID: d.GroupID,
			Version: d.Version,
			Snippet: snippet,
		})
		if len(matches) >= limit {
			break
		}
	}
	result := map[string]any{"docs": matches}
	if q != "" {
		cat, err := s.mcpSkillCatalog(ctx, mcpSkillFilter{project: filter.project})
		if err != nil {
			return "", err
		}
		if result["skills"], err = s.mcpSearchSkills(ctx, cat, filter, q, in.Limit); err != nil {
			return "", err
		}
	}
	raw, _ := json.Marshal(result)
	return string(raw), nil
}

func formatMCPValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(raw)
}
