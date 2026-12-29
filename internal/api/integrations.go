package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/internal/mcp"
	"github.com/simonbalfe/flockr/pkg/codemode"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type cachedIntegrationTools struct {
	fetchedAt time.Time
	tools     []mcp.RemoteTool
}

type integrationCache struct {
	mu      sync.Mutex
	entries map[string]cachedIntegrationTools
}

var remoteIntegrationCache = &integrationCache{
	entries: make(map[string]cachedIntegrationTools),
}

func invalidateIntegrationCache() {
	remoteIntegrationCache.mu.Lock()
	remoteIntegrationCache.entries = make(map[string]cachedIntegrationTools)
	remoteIntegrationCache.mu.Unlock()
	codemode.InvalidateSpecCache("")
	codemode.InvalidateGraphQLCache("")
	codemode.InvalidateMCPCache("")
}

func sanitizeToolSegment(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func githubToolSpecs() []llm.ToolSpec {
	return []llm.ToolSpec{
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "github_list_prs",
				Description: "List pull requests in a GitHub repository using Flockr's host credentials.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"owner": map[string]any{"type": "string"},
						"repo":  map[string]any{"type": "string"},
						"state": map[string]any{"type": "string", "enum": []string{"open", "closed", "all"}},
						"head":  map[string]any{"type": "string"},
						"base":  map[string]any{"type": "string"},
					},
					"required": []string{"owner", "repo"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "github_get_pr",
				Description: "Get full details of a GitHub pull request (state, draft, mergeable, mergeable_state, head sha, diff stats).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"owner":  map[string]any{"type": "string"},
						"repo":   map[string]any{"type": "string"},
						"number": map[string]any{"type": "integer"},
					},
					"required": []string{"owner", "repo", "number"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "github_merge_pr",
				Description: "Merge a GitHub pull request directly using Flockr's host credentials. Automatically marks draft PRs ready for review before merging unless mark_ready=false.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"owner":          map[string]any{"type": "string"},
						"repo":           map[string]any{"type": "string"},
						"number":         map[string]any{"type": "integer"},
						"merge_method":   map[string]any{"type": "string", "enum": []string{"squash", "merge", "rebase"}},
						"commit_title":   map[string]any{"type": "string"},
						"commit_message": map[string]any{"type": "string"},
						"mark_ready":     map[string]any{"type": "boolean"},
					},
					"required": []string{"owner", "repo", "number"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "github_comment_pr",
				Description: "Post a comment on a GitHub pull request or issue.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"owner":  map[string]any{"type": "string"},
						"repo":   map[string]any{"type": "string"},
						"number": map[string]any{"type": "integer"},
						"body":   map[string]any{"type": "string"},
					},
					"required": []string{"owner", "repo", "number", "body"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "github_list_workflow_runs",
				Description: "List GitHub Actions workflow runs for a repo (optionally filtered by branch or status).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"owner":  map[string]any{"type": "string"},
						"repo":   map[string]any{"type": "string"},
						"branch": map[string]any{"type": "string"},
						"status": map[string]any{"type": "string"},
					},
					"required": []string{"owner", "repo"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "github_api",
				Description: "Call any GitHub REST API endpoint (e.g. GET /repos/{owner}/{repo}/pulls/{number}/files, POST /repos/{owner}/{repo}/issues, PATCH /repos/{owner}/{repo}/pulls/{number}, DELETE /repos/{owner}/{repo}/git/refs/heads/{branch}) using Flockr's host credentials.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"owner":  map[string]any{"type": "string", "description": "GitHub org/user used to select the connected token."},
						"method": map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}},
						"path":   map[string]any{"type": "string", "description": "REST path starting with /, e.g. /repos/owner/repo/pulls"},
						"body":   map[string]any{"type": "object"},
					},
					"required": []string{"path"},
				},
			},
		},
	}
}

func (s *Server) githubBaseURL() string {
	if s.githubAPIBase != "" {
		return strings.TrimRight(s.githubAPIBase, "/")
	}
	return "https://api.github.com"
}

func (s *Server) resolveSecretValue(name string) string {
	key := strings.TrimSpace(name)
	if key == "" {
		return ""
	}
	if s.Secrets != nil {
		if val, ok := s.Secrets.Resolve(key); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return strings.TrimSpace(os.Getenv(key))
}

func (s *Server) resolveGitHubToken(ctx context.Context, owner string) (string, error) {
	if s.PG != nil && strings.TrimSpace(owner) != "" {
		if org, err := s.PG.GetGitOrg(ctx, strings.TrimSpace(owner)); err == nil && org.SecretName != "" {
			if tok := s.resolveSecretValue(org.SecretName); tok != "" {
				return tok, nil
			}
		}
	}
	for _, envKey := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if tok := s.resolveSecretValue(envKey); tok != "" {
			return tok, nil
		}
	}
	if strings.TrimSpace(owner) != "" {
		return "", fmt.Errorf("no GitHub token found for org %q (connect it in Repos & Orgs or set GITHUB_TOKEN)", owner)
	}
	return "", fmt.Errorf("no GitHub token configured on host")
}

func (s *Server) githubRequest(ctx context.Context, owner, method, apiPath string, payload any) ([]byte, int, error) {
	token, err := s.resolveGitHubToken(ctx, owner)
	if err != nil {
		return nil, 0, err
	}
	if method == "" {
		method = http.MethodGet
	}
	p := strings.TrimSpace(apiPath)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), s.githubBaseURL()+p, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "flockr")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return raw, resp.StatusCode, nil
}

func (s *Server) markGitHubPRReady(ctx context.Context, owner, nodeID string) error {
	if strings.TrimSpace(nodeID) == "" {
		return nil
	}
	gql := map[string]any{
		"query": `mutation($id: ID!) { markPullRequestReadyForReview(input: { pullRequestId: $id }) { pullRequest { id isDraft } } }`,
		"variables": map[string]any{
			"id": nodeID,
		},
	}
	raw, code, err := s.githubRequest(ctx, owner, http.MethodPost, "/graphql", gql)
	if err != nil {
		return err
	}
	if code >= 300 {
		return fmt.Errorf("mark ready failed (%d): %s", code, strings.TrimSpace(string(raw)))
	}
	return nil
}

func inferOwnerFromGitHubPath(apiPath string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(apiPath), "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) >= 2 && (parts[0] == "repos" || parts[0] == "orgs") {
		return parts[1]
	}
	return ""
}

func (s *Server) execGitHubTool(ctx context.Context, name string, args map[string]any) (string, error) {
	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	intArg := func(k string) int {
		if v, ok := args[k].(float64); ok {
			return int(v)
		}
		return 0
	}

	switch name {
	case "github_list_prs":
		owner, repo := strArg("owner"), strArg("repo")
		if owner == "" || repo == "" {
			return "", fmt.Errorf("owner and repo are required")
		}
		q := url.Values{}
		if st := strArg("state"); st != "" {
			q.Set("state", st)
		} else {
			q.Set("state", "open")
		}
		if h := strArg("head"); h != "" {
			q.Set("head", h)
		}
		if b := strArg("base"); b != "" {
			q.Set("base", b)
		}
		q.Set("per_page", "30")
		raw, code, err := s.githubRequest(ctx, owner, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls?%s", owner, repo, q.Encode()), nil)
		if err != nil {
			return "", err
		}
		if code >= 300 {
			return "", fmt.Errorf("github_list_prs failed (%d): %s", code, strings.TrimSpace(string(raw)))
		}
		var prs []struct {
			Number  int    `json:"number"`
			Title   string `json:"title"`
			State   string `json:"state"`
			Draft   bool   `json:"draft"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				Ref string `json:"ref"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		if err := json.Unmarshal(raw, &prs); err != nil {
			return string(raw), nil
		}
		out, _ := json.Marshal(prs)
		return string(out), nil

	case "github_get_pr":
		owner, repo, num := strArg("owner"), strArg("repo"), intArg("number")
		if owner == "" || repo == "" || num <= 0 {
			return "", fmt.Errorf("owner, repo, and number are required")
		}
		raw, code, err := s.githubRequest(ctx, owner, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, num), nil)
		if err != nil {
			return "", err
		}
		if code >= 300 {
			return "", fmt.Errorf("github_get_pr failed (%d): %s", code, strings.TrimSpace(string(raw)))
		}
		return string(raw), nil

	case "github_merge_pr":
		owner, repo, num := strArg("owner"), strArg("repo"), intArg("number")
		if owner == "" || repo == "" || num <= 0 {
			return "", fmt.Errorf("owner, repo, and number are required")
		}
		markReady := true
		if v, ok := args["mark_ready"].(bool); ok {
			markReady = v
		}
		if markReady {
			prRaw, prCode, prErr := s.githubRequest(ctx, owner, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, num), nil)
			if prErr == nil && prCode < 300 {
				var pr struct {
					NodeID string `json:"node_id"`
					Draft  bool   `json:"draft"`
				}
				if json.Unmarshal(prRaw, &pr) == nil && pr.Draft && pr.NodeID != "" {
					if err := s.markGitHubPRReady(ctx, owner, pr.NodeID); err != nil {
						return "", err
					}
				}
			}
		}
		method := strArg("merge_method")
		if method == "" {
			method = "squash"
		}
		payload := map[string]any{"merge_method": method}
		if title := strArg("commit_title"); title != "" {
			payload["commit_title"] = title
		}
		if msg := strArg("commit_message"); msg != "" {
			payload["commit_message"] = msg
		}
		raw, code, err := s.githubRequest(ctx, owner, http.MethodPut, fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", owner, repo, num), payload)
		if err != nil {
			return "", err
		}
		if code >= 300 {
			return "", fmt.Errorf("github_merge_pr failed (%d): %s", code, strings.TrimSpace(string(raw)))
		}
		return string(raw), nil

	case "github_comment_pr":
		owner, repo, num, body := strArg("owner"), strArg("repo"), intArg("number"), strArg("body")
		if owner == "" || repo == "" || num <= 0 || body == "" {
			return "", fmt.Errorf("owner, repo, number, and body are required")
		}
		raw, code, err := s.githubRequest(ctx, owner, http.MethodPost, fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, num), map[string]any{"body": body})
		if err != nil {
			return "", err
		}
		if code >= 300 {
			return "", fmt.Errorf("github_comment_pr failed (%d): %s", code, strings.TrimSpace(string(raw)))
		}
		return string(raw), nil

	case "github_list_workflow_runs":
		owner, repo := strArg("owner"), strArg("repo")
		if owner == "" || repo == "" {
			return "", fmt.Errorf("owner and repo are required")
		}
		q := url.Values{}
		q.Set("per_page", "15")
		if br := strArg("branch"); br != "" {
			q.Set("branch", br)
		}
		if st := strArg("status"); st != "" {
			q.Set("status", st)
		}
		raw, code, err := s.githubRequest(ctx, owner, http.MethodGet, fmt.Sprintf("/repos/%s/%s/actions/runs?%s", owner, repo, q.Encode()), nil)
		if err != nil {
			return "", err
		}
		if code >= 300 {
			return "", fmt.Errorf("github_list_workflow_runs failed (%d): %s", code, strings.TrimSpace(string(raw)))
		}
		var parsed struct {
			WorkflowRuns []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				HeadBranch string `json:"head_branch"`
				HTMLURL    string `json:"html_url"`
			} `json:"workflow_runs"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return string(raw), nil
		}
		out, _ := json.Marshal(parsed.WorkflowRuns)
		return string(out), nil

	case "github_api":
		apiPath := strArg("path")
		if apiPath == "" {
			return "", fmt.Errorf("path is required")
		}
		owner := strArg("owner")
		if owner == "" {
			owner = inferOwnerFromGitHubPath(apiPath)
		}
		method := strArg("method")
		if method == "" {
			method = http.MethodGet
		}
		var body any
		if b, ok := args["body"]; ok && b != nil {
			body = b
		}
		raw, code, err := s.githubRequest(ctx, owner, method, apiPath, body)
		if err != nil {
			return "", err
		}
		if code >= 300 {
			return "", fmt.Errorf("github_api %s %s failed (%d): %s", method, apiPath, code, strings.TrimSpace(string(raw)))
		}
		return string(raw), nil

	default:
		return "", fmt.Errorf("unknown github tool %q", name)
	}
}

func (s *Server) resolveIntegrationAuth(secretSpec string) (string, map[string]string) {
	spec := strings.TrimSpace(secretSpec)
	if spec == "" {
		return "", nil
	}
	if strings.Contains(spec, "=") {
		headers := make(map[string]string)
		for _, pair := range strings.Split(spec, ",") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			k, v, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if val := s.resolveSecretValue(v); val != "" {
				headers[k] = val
			}
		}
		return "", headers
	}
	val := s.resolveSecretValue(spec)
	if val == "" {
		return "", nil
	}
	if strings.HasPrefix(val, "{") {
		var headers map[string]string
		if json.Unmarshal([]byte(val), &headers) == nil && len(headers) > 0 {
			return "", headers
		}
	}
	return val, nil
}

func integrationRowToConfig(it sqlcgen.CoreIntegration) codemode.ConnectorConfig {
	var origins []string
	if len(it.Origins) > 0 {
		_ = json.Unmarshal(it.Origins, &origins)
	}
	baseURL := strings.TrimSpace(it.BaseUrl)
	if baseURL == "" {
		baseURL = strings.TrimSpace(it.Url)
	}
	return codemode.ConnectorConfig{
		Name:        it.Name,
		Kind:        it.Kind,
		URL:         it.Url,
		BaseURL:     baseURL,
		SpecURL:     it.SpecUrl,
		SpecFormat:  it.SpecFormat,
		Auth:        codemode.ParseAuthJSON(it.AuthJson, it.SecretName),
		Origins:     origins,
		Description: it.Description,
		SecretName:  it.SecretName,
		Enabled:     it.Enabled,
		Builtin:     it.Builtin,
	}
}

func (s *Server) integrationView(it sqlcgen.CoreIntegration) IntegrationView {
	cfg := integrationRowToConfig(it)
	req, _ := codemode.RequiredSecrets(cfg)
	missing := codemode.MissingSecrets(cfg, s.resolveSecretValue)
	if req == nil {
		req = []string{}
	}
	if missing == nil {
		missing = []string{}
	}
	origins := cfg.Origins
	if origins == nil {
		origins = []string{}
	}
	return IntegrationView{
		Name:            cfg.Name,
		Kind:            cfg.NormalizedKind(),
		URL:             cfg.EffectiveBaseURL(),
		BaseURL:         cfg.EffectiveBaseURL(),
		SpecURL:         cfg.SpecURL,
		SpecFormat:      cfg.SpecFormat,
		AuthJSON:        cfg.Auth,
		Origins:         origins,
		Description:     cfg.Description,
		SecretName:      cfg.SecretName,
		Enabled:         cfg.Enabled,
		Builtin:         cfg.Builtin,
		Ready:           cfg.Enabled && len(missing) == 0,
		RequiredSecrets: req,
		MissingSecrets:  missing,
		UpdatedAt:       it.UpdatedAt,
	}
}

func connectorConfigToUpsertParams(cfg codemode.ConnectorConfig) sqlcgen.UpsertIntegrationParams {
	authJSON, _ := json.Marshal(codemode.NormalizeAuth(cfg.Auth, cfg.SecretName))
	origins := cfg.Origins
	if origins == nil {
		origins = []string{}
	}
	originsJSON, _ := json.Marshal(origins)
	baseURL := cfg.EffectiveBaseURL()
	urlVal := strings.TrimSpace(cfg.URL)
	if urlVal == "" {
		urlVal = baseURL
	}
	kind := cfg.NormalizedKind()
	return sqlcgen.UpsertIntegrationParams{
		Name:        strings.ToLower(strings.TrimSpace(cfg.Name)),
		Kind:        kind,
		Url:         urlVal,
		BaseUrl:     baseURL,
		SpecUrl:     strings.TrimSpace(cfg.SpecURL),
		SpecFormat:  strings.TrimSpace(cfg.SpecFormat),
		AuthJson:    authJSON,
		Origins:     originsJSON,
		Description: strings.TrimSpace(cfg.Description),
		SecretName:  strings.TrimSpace(cfg.SecretName),
		Enabled:     cfg.Enabled,
		Builtin:     cfg.Builtin,
	}
}

func (s *Server) ConnectorRegistry() *codemode.ConnectorRegistry {
	s.registryMu.Lock()
	defer s.registryMu.Unlock()
	if s.registry != nil {
		return s.registry
	}
	s.registry = &codemode.ConnectorRegistry{
		HTTPClient:    &http.Client{Timeout: 60 * time.Second, Transport: connectorTransport{}},
		ResolveSecret: s.resolveConnectorSecret,
		LoadConfigs: func(ctx context.Context) ([]codemode.ConnectorConfig, error) {
			if s.PG == nil {
				return nil, nil
			}
			s.ensureDefaultIntegrations(ctx)
			rows, err := s.PG.ListIntegrations(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]codemode.ConnectorConfig, 0, len(rows))
			for _, row := range rows {
				out = append(out, integrationRowToConfig(row))
			}
			return out, nil
		},
		SaveConfig: func(ctx context.Context, cfg codemode.ConnectorConfig) error {
			if s.PG == nil {
				return fmt.Errorf("DATABASE_URL is not configured")
			}
			_, err := s.PG.UpsertIntegration(ctx, connectorConfigToUpsertParams(cfg))
			if err == nil {
				invalidateIntegrationCache()
			}
			return err
		},
		DeleteConfig: func(ctx context.Context, name string) error {
			if s.PG == nil {
				return fmt.Errorf("DATABASE_URL is not configured")
			}
			if err := s.PG.DeleteIntegration(ctx, name); err != nil {
				return err
			}
			invalidateIntegrationCache()
			return nil
		},
	}
	return s.registry
}

func (s *Server) ensureDefaultIntegrations(ctx context.Context) {
	s.defaultIntOnce.Do(func() {
		if s.PG == nil {
			return
		}
		existing, err := s.PG.ListIntegrations(ctx)
		if err != nil {
			return
		}
		have := make(map[string]sqlcgen.CoreIntegration, len(existing))
		for _, it := range existing {
			have[strings.ToLower(strings.TrimSpace(it.Name))] = it
		}
		for _, builtin := range codemode.BuiltinConnectors() {
			if _, exists := have[builtin.Name]; exists {
				continue
			}
			builtin.Enabled = len(codemode.MissingSecrets(builtin, s.resolveSecretValue)) == 0
			_, _ = s.PG.UpsertIntegration(ctx, connectorConfigToUpsertParams(builtin))
		}
	})
}

func (s *Server) syncBuiltinIntegrationAvailability(ctx context.Context) {
	if s.PG == nil {
		return
	}
	rows, err := s.PG.ListIntegrations(ctx)
	if err != nil {
		return
	}
	for _, row := range rows {
		if !row.Builtin {
			continue
		}
		cfg := integrationRowToConfig(row)
		ready := len(codemode.MissingSecrets(cfg, s.resolveSecretValue)) == 0
		if ready && !row.Enabled {
			cfg.Enabled = true
			_, _ = s.PG.UpsertIntegration(ctx, connectorConfigToUpsertParams(cfg))
		}
	}
	invalidateIntegrationCache()
}

func integrationsManagementToolSpecs() []llm.ToolSpec {
	return []llm.ToolSpec{
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "integrations_add",
				Description: "Add or update an external API, GraphQL, or MCP connector at runtime. Pass name and url to auto-detect OpenAPI/Swagger/GraphQL/MCP, plus optional auth template using {{SECRET_NAME}}.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":        map[string]any{"type": "string"},
						"url":         map[string]any{"type": "string"},
						"kind":        map[string]any{"type": "string", "enum": []string{"openapi", "graphql", "mcp"}},
						"spec_url":    map[string]any{"type": "string"},
						"spec_format": map[string]any{"type": "string", "enum": []string{"openapi", "swagger", "graphql", "mcp"}},
						"description": map[string]any{"type": "string"},
						"secret_name": map[string]any{"type": "string"},
						"auth":        map[string]any{"type": "object"},
					},
					"required": []string{"name", "url"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "integrations_list",
				Description: "List all configured integrations, their kind, URL, and whether their required Infisical secrets are present.",
				Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "integrations_remove",
				Description: "Remove an integration by name.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name": map[string]any{"type": "string"},
					},
					"required": []string{"name"},
				},
			},
		},
	}
}

func (s *Server) execIntegrationsManagementTool(ctx context.Context, name string, rawArgs string) (string, bool, error) {
	reg := s.ConnectorRegistry()
	switch name {
	case "integrations_add", "integrations.add":
		var in codemode.AddIntegrationInput
		if err := json.Unmarshal([]byte(rawArgs), &in); err != nil {
			return "", true, fmt.Errorf("invalid integrations.add input: %w", err)
		}
		res, err := reg.Add(ctx, in)
		if err != nil {
			return "", true, err
		}
		out, _ := json.Marshal(res)
		return string(out), true, nil
	case "integrations_list", "integrations.list":
		list, err := reg.ListConnectors(ctx)
		if err != nil {
			return "", true, err
		}
		out, _ := json.Marshal(list)
		return string(out), true, nil
	case "integrations_remove", "integrations.remove":
		var in struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal([]byte(rawArgs), &in)
		if err := reg.Remove(ctx, in.Name); err != nil {
			return "", true, err
		}
		out, _ := json.Marshal(map[string]any{"name": strings.ToLower(strings.TrimSpace(in.Name)), "removed": true})
		return string(out), true, nil
	default:
		return "", false, nil
	}
}

func (s *Server) resolveIntegrationRequestAuth(it sqlcgen.CoreIntegration) (map[string]string, map[string]string, error) {
	trimmedAuth := bytes.TrimSpace(it.AuthJson)
	hasExplicitAuth := len(trimmedAuth) > 0 && string(trimmedAuth) != "{}" && string(trimmedAuth) != "null"
	if !hasExplicitAuth && strings.TrimSpace(it.SecretName) != "" {
		bearer, legacyHeaders := s.resolveIntegrationAuth(it.SecretName)
		headers := make(map[string]string, len(legacyHeaders)+1)
		for k, v := range legacyHeaders {
			headers[k] = v
		}
		if bearer != "" {
			headers["Authorization"] = "Bearer " + bearer
		}
		return headers, map[string]string{}, nil
	}
	authCfg := codemode.ParseAuthJSON(it.AuthJson, it.SecretName)
	headers, err := codemode.ResolveAuthHeaders(authCfg, s.resolveSecretValue, nil)
	if err != nil {
		return nil, nil, err
	}
	query, err := codemode.ResolveAuthQuery(authCfg, s.resolveSecretValue)
	if err != nil {
		return nil, nil, err
	}
	return headers, query, nil
}

func appendQueryParams(rawURL string, query map[string]string) (string, error) {
	if len(query) == 0 {
		return rawURL, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range query {
		if q.Get(k) == "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (s *Server) listMCPIntegrationTools(ctx context.Context, it sqlcgen.CoreIntegration) []mcp.RemoteTool {
	cacheKey := it.Name + "|" + it.Url + "|" + it.SecretName + "|" + string(it.AuthJson)
	remoteIntegrationCache.mu.Lock()
	if entry, ok := remoteIntegrationCache.entries[cacheKey]; ok && time.Since(entry.fetchedAt) < 2*time.Minute {
		out := entry.tools
		remoteIntegrationCache.mu.Unlock()
		return out
	}
	remoteIntegrationCache.mu.Unlock()

	headers, query, err := s.resolveIntegrationRequestAuth(it)
	if err != nil {
		return nil
	}
	rawURL := strings.TrimSpace(it.BaseUrl)
	if rawURL == "" {
		rawURL = strings.TrimSpace(it.Url)
	}
	resolvedURL, err := codemode.FillTemplate(rawURL, s.resolveSecretValue)
	if err != nil {
		return nil
	}
	resolvedURL, err = appendQueryParams(resolvedURL, query)
	if err != nil {
		return nil
	}
	client := mcp.NewClient()
	client.HTTP = &http.Client{Timeout: 15 * time.Second}
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tools, err := client.ListTools(listCtx, mcp.ServerConfig{
		Name:    it.Name,
		URL:     resolvedURL,
		Headers: headers,
		Enabled: it.Enabled,
	})
	if err != nil {
		return nil
	}
	remoteIntegrationCache.mu.Lock()
	remoteIntegrationCache.entries[cacheKey] = cachedIntegrationTools{
		fetchedAt: time.Now(),
		tools:     tools,
	}
	remoteIntegrationCache.mu.Unlock()
	return tools
}

func (s *Server) integrationToolSpecs(ctx context.Context, excluded map[string]bool) []llm.ToolSpec {
	if s.PG == nil {
		return nil
	}
	s.ensureDefaultIntegrations(ctx)
	items, err := s.PG.ListIntegrations(ctx)
	if err != nil || len(items) == 0 {
		return nil
	}
	var specs []llm.ToolSpec
	for _, it := range items {
		if !it.Enabled || excluded[strings.ToLower(strings.TrimSpace(it.Name))] {
			continue
		}
		prefix := sanitizeToolSegment(strings.ToLower(it.Name))
		if prefix == "" {
			continue
		}
		switch strings.ToLower(it.Kind) {
		case "mcp":
			for _, rt := range s.listMCPIntegrationTools(ctx, it) {
				toolName := sanitizeToolSegment(rt.Name)
				if toolName == "" {
					continue
				}
				params := rt.InputSchema
				if params == nil {
					params = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				specs = append(specs, llm.ToolSpec{
					Type: "function",
					Function: llm.ToolSpecFunc{
						Name:        prefix + "__" + toolName,
						Description: fmt.Sprintf("[%s MCP] %s", it.Name, rt.Description),
						Parameters:  params,
					},
				})
			}
		case "openapi":
			specs = append(specs, llm.ToolSpec{
				Type: "function",
				Function: llm.ToolSpecFunc{
					Name:        prefix + "__request",
					Description: fmt.Sprintf("[%s API] Send an authenticated HTTP request to %s.", it.Name, it.Url),
					Parameters: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"method": map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}},
							"path":   map[string]any{"type": "string"},
							"body":   map[string]any{"type": "object"},
						},
						"required": []string{"path"},
					},
				},
			})
		}
	}
	return specs
}

func (s *Server) execIntegrationTool(ctx context.Context, fullName string, rawArgs string, excluded map[string]bool) (string, bool, error) {
	prefix, suffix, ok := strings.Cut(fullName, "__")
	if !ok || prefix == "" || suffix == "" || s.PG == nil {
		return "", false, nil
	}
	items, err := s.PG.ListIntegrations(ctx)
	if err != nil {
		return "", false, nil
	}
	for _, it := range items {
		if !it.Enabled || excluded[strings.ToLower(strings.TrimSpace(it.Name))] {
			continue
		}
		if sanitizeToolSegment(strings.ToLower(it.Name)) != prefix {
			continue
		}
		headers, authQuery, authErr := s.resolveIntegrationRequestAuth(it)
		if authErr != nil {
			return "", true, fmt.Errorf("integration %s auth failed: %w", it.Name, authErr)
		}
		rawBaseURL := strings.TrimSpace(it.BaseUrl)
		if rawBaseURL == "" {
			rawBaseURL = strings.TrimSpace(it.Url)
		}
		resolvedBaseURL, urlErr := codemode.FillTemplate(rawBaseURL, s.resolveSecretValue)
		if urlErr != nil {
			return "", true, fmt.Errorf("integration %s url failed: %w", it.Name, urlErr)
		}
		switch strings.ToLower(it.Kind) {
		case "mcp":
			remoteName := suffix
			for _, rt := range s.listMCPIntegrationTools(ctx, it) {
				if sanitizeToolSegment(rt.Name) == suffix {
					remoteName = rt.Name
					break
				}
			}
			mcpURL, qerr := appendQueryParams(resolvedBaseURL, authQuery)
			if qerr != nil {
				return "", true, qerr
			}
			client := mcp.NewClient()
			client.HTTP = &http.Client{Timeout: 60 * time.Second}
			out, callErr := client.CallTool(ctx, mcp.ServerConfig{
				Name:    it.Name,
				URL:     mcpURL,
				Headers: headers,
				Enabled: it.Enabled,
			}, remoteName, json.RawMessage(rawArgs))
			return out, true, callErr
		case "openapi":
			if suffix != "request" {
				return "", true, fmt.Errorf("unknown openapi tool %q", fullName)
			}
			args := unmarshalToolArgs(rawArgs)
			method, _ := args["method"].(string)
			if strings.TrimSpace(method) == "" {
				method = http.MethodGet
			}
			apiPath, _ := args["path"].(string)
			apiPath = strings.TrimSpace(apiPath)
			if apiPath == "" {
				return "", true, fmt.Errorf("path is required")
			}
			if !strings.HasPrefix(apiPath, "/") {
				apiPath = "/" + apiPath
			}
			targetURL, qerr := appendQueryParams(strings.TrimRight(resolvedBaseURL, "/")+apiPath, authQuery)
			if qerr != nil {
				return "", true, qerr
			}
			var bodyReader io.Reader
			if b, hasBody := args["body"]; hasBody && b != nil {
				encoded, err := json.Marshal(b)
				if err != nil {
					return "", true, err
				}
				bodyReader = bytes.NewReader(encoded)
			}
			req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), targetURL, bodyReader)
			if err != nil {
				return "", true, err
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			if bodyReader != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
			if err != nil {
				return "", true, err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 300 {
				return "", true, fmt.Errorf("%s %s failed (%d): %s", method, apiPath, resp.StatusCode, strings.TrimSpace(string(raw)))
			}
			return string(raw), true, nil
		}
	}
	return "", false, nil
}
