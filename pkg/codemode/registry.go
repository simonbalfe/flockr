package codemode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	defaultSearchLimit  = 20
	maxSearchLimit      = 100
	searchDescMaxChars  = 200
	describeMethodLimit = 300
	closestNamesLimit   = 3
	errorBodyMaxChars   = 2000
	wordMatchScore      = 3.0
	nameMatchScore      = 1.0
	textMatchScore      = 1.0
	unmatchedPenalty    = 0.5
)

var (
	integrationNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)
	camelSplitRe      = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	nonAlnumRe        = regexp.MustCompile(`[^a-z0-9]+`)
	reservedNames     = map[string]bool{
		"codemode":     true,
		"integrations": true,
		"tools":        true,
		"admin":        true,
	}
)

type ConnectorConfig struct {
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	URL         string     `json:"url"`
	BaseURL     string     `json:"base_url"`
	SpecURL     string     `json:"spec_url"`
	SpecFormat  string     `json:"spec_format"`
	Auth        AuthConfig `json:"auth"`
	Origins     []string   `json:"origins,omitempty"`
	Description string     `json:"description"`
	SecretName  string     `json:"secret_name,omitempty"`
	Enabled     bool       `json:"enabled"`
	Builtin     bool       `json:"builtin"`
}

func (c ConnectorConfig) EffectiveBaseURL() string {
	if strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimSpace(c.BaseURL)
	}
	return strings.TrimSpace(c.URL)
}

func (c ConnectorConfig) NormalizedKind() string {
	k := strings.ToLower(strings.TrimSpace(c.Kind))
	if k == "api" || k == "" {
		return "openapi"
	}
	return k
}

type ConnectorSummary struct {
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Description     string   `json:"description"`
	URL             string   `json:"url"`
	SpecURL         string   `json:"spec_url,omitempty"`
	Builtin         bool     `json:"builtin"`
	Enabled         bool     `json:"enabled"`
	Ready           bool     `json:"ready"`
	RequiredSecrets []string `json:"required_secrets"`
	MissingSecrets  []string `json:"missing_secrets"`
}

type SearchHit struct {
	Path        string  `json:"path"`
	Connector   string  `json:"connector"`
	Method      string  `json:"method"`
	Description string  `json:"description"`
	Score       float64 `json:"score"`
}

type SearchError struct {
	Connector string `json:"connector"`
	Error     string `json:"error"`
}

type SearchResult struct {
	Results   []SearchHit   `json:"results"`
	Total     int           `json:"total"`
	Truncated bool          `json:"truncated"`
	Errors    []SearchError `json:"errors"`
}

type DescribeResult struct {
	Path        string         `json:"path"`
	Kind        string         `json:"kind"`
	Description string         `json:"description"`
	MethodCount int            `json:"methodCount,omitempty"`
	Methods     []string       `json:"methods,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	Types       string         `json:"types,omitempty"`
}

type CallOutcome struct {
	Path  string `json:"path"`
	OK    bool   `json:"ok"`
	Value any    `json:"value,omitempty"`
	Error string `json:"error,omitempty"`
}

type AddIntegrationInput struct {
	Name        string      `json:"name"`
	URL         string      `json:"url"`
	Kind        string      `json:"kind,omitempty"`
	SpecURL     string      `json:"spec_url,omitempty"`
	SpecFormat  string      `json:"spec_format,omitempty"`
	Description string      `json:"description,omitempty"`
	Origins     []string    `json:"origins,omitempty"`
	Auth        *AuthConfig `json:"auth,omitempty"`
	SecretName  string      `json:"secret_name,omitempty"`
}

type AddIntegrationResult struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	URL         string `json:"url"`
	SpecURL     string `json:"spec_url,omitempty"`
	Description string `json:"description"`
	Methods     int    `json:"methods"`
	Status      string `json:"status"`
}

type methodDescriptor struct {
	Name        string
	Description string
	InputSchema map[string]any
}

type ConnectorRegistry struct {
	HTTPClient    *http.Client
	ResolveSecret SecretResolver
	LoadConfigs   func(ctx context.Context) ([]ConnectorConfig, error)
	SaveConfig    func(ctx context.Context, cfg ConnectorConfig) error
	DeleteConfig  func(ctx context.Context, name string) error
}

func (r *ConnectorRegistry) httpClient() *http.Client {
	if r.HTTPClient != nil {
		return r.HTTPClient
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (r *ConnectorRegistry) InvalidateCache(name string) {
	InvalidateSpecCache(name)
	InvalidateGraphQLCache(name)
	InvalidateMCPCache(name)
}

func (r *ConnectorRegistry) configs(ctx context.Context) ([]ConnectorConfig, error) {
	if r.LoadConfigs == nil {
		return nil, nil
	}
	return r.LoadConfigs(ctx)
}

func (r *ConnectorRegistry) ListConnectors(ctx context.Context) ([]ConnectorSummary, error) {
	cfgs, err := r.configs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ConnectorSummary, 0, len(cfgs))
	for _, cfg := range cfgs {
		req, _ := RequiredSecrets(cfg)
		missing := MissingSecrets(cfg, r.ResolveSecret)
		if req == nil {
			req = []string{}
		}
		if missing == nil {
			missing = []string{}
		}
		out = append(out, ConnectorSummary{
			Name:            cfg.Name,
			Kind:            cfg.NormalizedKind(),
			Description:     cfg.Description,
			URL:             cfg.EffectiveBaseURL(),
			SpecURL:         cfg.SpecURL,
			Builtin:         cfg.Builtin,
			Enabled:         cfg.Enabled,
			Ready:           cfg.Enabled && len(missing) == 0,
			RequiredSecrets: req,
			MissingSecrets:  missing,
		})
	}
	return out, nil
}

func (r *ConnectorRegistry) ActiveConnectors(ctx context.Context) ([]ConnectorConfig, error) {
	cfgs, err := r.configs(ctx)
	if err != nil {
		return nil, err
	}
	var out []ConnectorConfig
	for _, cfg := range cfgs {
		if !cfg.Enabled {
			continue
		}
		if len(MissingSecrets(cfg, r.ResolveSecret)) > 0 {
			continue
		}
		out = append(out, cfg)
	}
	return out, nil
}

func (r *ConnectorRegistry) findConfig(ctx context.Context, name string) (ConnectorConfig, error) {
	cfgs, err := r.configs(ctx)
	if err != nil {
		return ConnectorConfig{}, err
	}
	names := make([]string, 0, len(cfgs))
	for _, cfg := range cfgs {
		names = append(names, cfg.Name)
		if strings.EqualFold(cfg.Name, name) {
			return cfg, nil
		}
	}
	closest := closestNames(name, names)
	if len(closest) == 0 {
		return ConnectorConfig{}, fmt.Errorf("no connector named %s", name)
	}
	return ConnectorConfig{}, fmt.Errorf("no connector named %s. Closest: %s", name, strings.Join(closest, ", "))
}

func (r *ConnectorRegistry) connectorMethods(ctx context.Context, cfg ConnectorConfig) ([]methodDescriptor, map[string]any, error) {
	switch cfg.NormalizedKind() {
	case "mcp":
		access, err := r.resolveAccess(cfg)
		if err != nil {
			return nil, nil, err
		}
		endpoint := appendQuery(access.baseURL, access.authQuery)
		headers, err := access.headers(nil)
		if err != nil {
			return nil, nil, err
		}
		tools, err := CachedMCPTools(ctx, "mcp:"+cfg.Name+":"+endpoint, r.httpClient(), endpoint, headers)
		if err != nil {
			return nil, nil, err
		}
		out := make([]methodDescriptor, 0, len(tools))
		for _, t := range tools {
			schema := t.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			out = append(out, methodDescriptor{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: schema,
			})
		}
		return out, nil, nil

	case "graphql":
		access, err := r.resolveAccess(cfg)
		if err != nil {
			return nil, nil, err
		}
		endpoint := appendQuery(access.baseURL, access.authQuery)
		headers, err := access.headers(nil)
		if err != nil {
			return nil, nil, err
		}
		schema, err := CachedGraphQLSchema(ctx, "gql:"+cfg.Name+":"+endpoint, r.httpClient(), endpoint, headers)
		if err != nil {
			return nil, nil, err
		}
		types := indexGraphQLTypes(schema)
		ops := GraphQLOperations(schema)
		out := make([]methodDescriptor, 0, len(ops)+1)
		out = append(out, methodDescriptor{
			Name:        "request",
			Description: "Send any GraphQL query or mutation to this endpoint with the gateway's credentials. Returns { data, errors }.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":     map[string]any{"type": "string"},
					"variables": map[string]any{"type": "object"},
				},
				"required": []string{"query"},
			},
		})
		for _, op := range ops {
			out = append(out, methodDescriptor{
				Name:        op.Name,
				Description: GraphQLOperationDescription(op),
				InputSchema: GraphQLFieldInputSchema(op.Field, types),
			})
		}
		return out, nil, nil

	default:
		view, err := r.loadSpec(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		ops := ApiOperations(view)
		out := make([]methodDescriptor, 0, len(ops)+1)
		out = append(out, methodDescriptor{
			Name:        "request",
			Description: "Call any path on this API with the gateway's credentials. Returns { status, body } and never throws on HTTP error.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":   map[string]any{"type": "string"},
					"method": map[string]any{"type": "string", "enum": []string{"GET", "POST", "PUT", "PATCH", "DELETE"}},
					"query":  map[string]any{"type": "object"},
					"body":   map[string]any{},
					"origin": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			},
		})
		for _, op := range ops {
			out = append(out, methodDescriptor{
				Name:        op.Name,
				Description: OperationDescription(op.Endpoint),
				InputSchema: OperationInputSchema(op.Endpoint),
			})
		}
		return out, view.Schemas, nil
	}
}

func (r *ConnectorRegistry) loadSpec(ctx context.Context, cfg ConnectorConfig) (ApiSpecView, error) {
	specURL := strings.TrimSpace(cfg.SpecURL)
	if specURL == "" {
		return ApiSpecView{Schemas: map[string]any{}}, nil
	}
	format := cfg.SpecFormat
	if strings.HasPrefix(specURL, BundledSpecPrefix) {
		name := strings.TrimPrefix(specURL, BundledSpecPrefix)
		return CachedSpec(specURL, format, func() ([]byte, error) {
			return BundledSpec(name)
		})
	}
	filledSpecURL, err := FillTemplate(specURL, r.ResolveSecret)
	if err != nil {
		return ApiSpecView{}, err
	}
	var headers map[string]string
	access, accessErr := r.resolveAccess(cfg)
	if accessErr == nil {
		specParsed, err1 := url.Parse(filledSpecURL)
		baseParsed, err2 := url.Parse(access.baseURL)
		if err1 == nil && err2 == nil && specParsed.Scheme+"://"+specParsed.Host == baseParsed.Scheme+"://"+baseParsed.Host {
			headers, _ = access.headers(nil)
		}
	}
	cacheKey := fmt.Sprintf("spec:%s:%s:%s", cfg.Name, format, filledSpecURL)
	return CachedSpec(cacheKey, format, func() ([]byte, error) {
		return FetchSpecDocument(ctx, r.httpClient(), filledSpecURL, headers)
	})
}

func (r *ConnectorRegistry) Search(ctx context.Context, query string, connectorFilter string, limit int) (SearchResult, error) {
	if strings.TrimSpace(query) == "" {
		return SearchResult{}, fmt.Errorf("search needs a query string")
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	var targets []ConnectorConfig
	if strings.TrimSpace(connectorFilter) != "" {
		cfg, err := r.findConfig(ctx, strings.TrimSpace(connectorFilter))
		if err != nil {
			return SearchResult{}, err
		}
		targets = []ConnectorConfig{cfg}
	} else {
		var err error
		targets, err = r.ActiveConnectors(ctx)
		if err != nil {
			return SearchResult{}, err
		}
	}

	terms := searchTerms(query)
	var hits []SearchHit
	var errs []SearchError
	for _, cfg := range targets {
		methods, _, err := r.connectorMethods(ctx, cfg)
		if err != nil {
			errs = append(errs, SearchError{Connector: cfg.Name, Error: err.Error()})
			continue
		}
		for _, m := range methods {
			words := methodWords(m.Name)
			allWords := append([]string{cfg.Name}, words...)
			matched := matchScore(terms, allWords, strings.ToLower(m.Description))
			if matched == 0 {
				continue
			}
			unmatched := 0
			for _, w := range words {
				found := false
				for _, t := range terms {
					if sameWord(t, w) {
						found = true
						break
					}
				}
				if !found {
					unmatched++
				}
			}
			score := matched - float64(unmatched)*unmatchedPenalty
			desc := m.Description
			if len(desc) > searchDescMaxChars {
				desc = desc[:searchDescMaxChars]
			}
			hits = append(hits, SearchHit{
				Path:        cfg.Name + "." + m.Name,
				Connector:   cfg.Name,
				Method:      m.Name,
				Description: desc,
				Score:       score,
			})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if len(hits[i].Path) != len(hits[j].Path) {
			return len(hits[i].Path) < len(hits[j].Path)
		}
		return hits[i].Path < hits[j].Path
	})
	total := len(hits)
	truncated := total > limit
	if truncated {
		hits = hits[:limit]
	}
	if hits == nil {
		hits = []SearchHit{}
	}
	if errs == nil {
		errs = []SearchError{}
	}
	return SearchResult{
		Results:   hits,
		Total:     total,
		Truncated: truncated,
		Errors:    errs,
	}, nil
}

func (r *ConnectorRegistry) Describe(ctx context.Context, path string) (DescribeResult, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return DescribeResult{}, fmt.Errorf("describe needs a path such as neon or neon.listProjects")
	}
	connName, methodName, hasMethod := strings.Cut(path, ".")
	cfg, err := r.findConfig(ctx, connName)
	if err != nil {
		return DescribeResult{}, err
	}
	methods, schemas, err := r.connectorMethods(ctx, cfg)
	if err != nil {
		return DescribeResult{}, err
	}
	if !hasMethod || methodName == "" {
		names := make([]string, 0, len(methods))
		for _, m := range methods {
			names = append(names, m.Name)
		}
		truncated := names
		if len(truncated) > describeMethodLimit {
			truncated = truncated[:describeMethodLimit]
		}
		return DescribeResult{
			Path:        cfg.Name,
			Kind:        "connector",
			Description: cfg.Description,
			MethodCount: len(names),
			Methods:     truncated,
		}, nil
	}
	methodNames := make([]string, 0, len(methods))
	for _, m := range methods {
		methodNames = append(methodNames, cfg.Name+"."+m.Name)
		if m.Name == methodName {
			resolved := m.InputSchema
			if schemas != nil {
				if inlined, ok := InlineRefs(m.InputSchema, schemas, 0).(map[string]any); ok {
					resolved = inlined
				}
			}
			return DescribeResult{
				Path:        cfg.Name + "." + m.Name,
				Kind:        "method",
				Description: m.Description,
				InputSchema: resolved,
				Types:       renderTypeSignature(cfg.Name, m.Name, resolved),
			}, nil
		}
	}
	closest := closestNames(cfg.Name+"."+methodName, methodNames)
	if len(closest) == 0 {
		return DescribeResult{}, fmt.Errorf("%s has no method named %s", cfg.Name, methodName)
	}
	return DescribeResult{}, fmt.Errorf("%s has no method named %s. Closest: %s", cfg.Name, methodName, strings.Join(closest, ", "))
}

type resolvedAccess struct {
	baseURL   string
	origins   []string
	auth      AuthConfig
	authQuery map[string]string
	resolve   SecretResolver
}

func (a resolvedAccess) headers(query map[string]string) (map[string]string, error) {
	return ResolveAuthHeaders(a.auth, a.resolve, query)
}

func (r *ConnectorRegistry) resolveAccess(cfg ConnectorConfig) (resolvedAccess, error) {
	baseURL, err := FillTemplate(cfg.EffectiveBaseURL(), r.ResolveSecret)
	if err != nil {
		return resolvedAccess{}, err
	}
	origins := []string{baseURL}
	for _, o := range cfg.Origins {
		filled, err := FillTemplate(o, r.ResolveSecret)
		if err != nil {
			return resolvedAccess{}, err
		}
		origins = append(origins, filled)
	}
	auth := NormalizeAuth(cfg.Auth, cfg.SecretName)
	q, err := ResolveAuthQuery(auth, r.ResolveSecret)
	if err != nil {
		return resolvedAccess{}, err
	}
	return resolvedAccess{
		baseURL:   baseURL,
		origins:   origins,
		auth:      auth,
		authQuery: q,
		resolve:   r.ResolveSecret,
	}, nil
}

func (r *ConnectorRegistry) Call(ctx context.Context, connectorName, methodName string, args map[string]any) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	cfg, err := r.findConfig(ctx, connectorName)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, fmt.Errorf("connector %s is disabled", cfg.Name)
	}
	if missing := MissingSecrets(cfg, r.ResolveSecret); len(missing) > 0 {
		return nil, fmt.Errorf("connector %s is missing secret(s): %s", cfg.Name, strings.Join(missing, ", "))
	}
	access, err := r.resolveAccess(cfg)
	if err != nil {
		return nil, err
	}

	switch cfg.NormalizedKind() {
	case "mcp":
		endpoint := appendQuery(access.baseURL, access.authQuery)
		headers, err := access.headers(nil)
		if err != nil {
			return nil, err
		}
		return CallMCPTool(ctx, r.httpClient(), endpoint, headers, methodName, args)

	case "graphql":
		endpoint := appendQuery(access.baseURL, access.authQuery)
		headers, err := access.headers(nil)
		if err != nil {
			return nil, err
		}
		if methodName == "request" {
			q, _ := args["query"].(string)
			if strings.TrimSpace(q) == "" {
				return nil, fmt.Errorf("query is required")
			}
			vars, _ := args["variables"].(map[string]any)
			return PostGraphQL(ctx, r.httpClient(), endpoint, headers, q, vars)
		}
		schema, err := CachedGraphQLSchema(ctx, "gql:"+cfg.Name+":"+endpoint, r.httpClient(), endpoint, headers)
		if err != nil {
			return nil, err
		}
		types := indexGraphQLTypes(schema)
		ops := GraphQLOperations(schema)
		for _, op := range ops {
			if op.Name == methodName {
				doc, vars := BuildGraphQLDocument(op, args, types)
				resp, err := PostGraphQL(ctx, r.httpClient(), endpoint, headers, doc, vars)
				if err != nil {
					return nil, err
				}
				if resp.Data == nil {
					return nil, fmt.Errorf("%s", graphqlErrorMessages(resp))
				}
				if dataMap, ok := resp.Data.(map[string]any); ok {
					return dataMap[op.Field.Name], nil
				}
				return resp.Data, nil
			}
		}
		return nil, fmt.Errorf("%s has no GraphQL operation named %s", cfg.Name, methodName)

	default:
		if methodName == "request" {
			reqPath, _ := args["path"].(string)
			if strings.TrimSpace(reqPath) == "" {
				return nil, fmt.Errorf("path is required")
			}
			method, _ := args["method"].(string)
			if strings.TrimSpace(method) == "" {
				method = http.MethodGet
			}
			origin, _ := args["origin"].(string)
			q := toStringMap(args["query"])
			return r.sendAPIRequest(ctx, cfg.Name, access, strings.ToUpper(method), underBasePath(access.baseURL, reqPath), q, args["body"], origin)
		}
		view, err := r.loadSpec(ctx, cfg)
		if err != nil {
			return nil, err
		}
		ops := ApiOperations(view)
		var methodNames []string
		for _, op := range ops {
			methodNames = append(methodNames, cfg.Name+"."+op.Name)
			if op.Name == methodName {
				reqPath := op.Endpoint.Path
				query := map[string]string{}
				for _, p := range op.Endpoint.Parameters {
					val, exists := args[p.Name]
					if !exists || val == nil {
						continue
					}
					text := stringifyArg(val)
					switch p.In {
					case "path":
						reqPath = strings.ReplaceAll(reqPath, "{"+p.Name+"}", url.PathEscape(text))
					case "query":
						query[p.Name] = text
					}
				}
				resp, err := r.sendAPIRequest(ctx, cfg.Name, access, op.Endpoint.Method, underBasePath(access.baseURL, reqPath), query, args["body"], op.Endpoint.Origin)
				if err != nil {
					return nil, err
				}
				if resp.Status >= 400 {
					return nil, fmt.Errorf("%d from %s %s: %s", resp.Status, op.Endpoint.Method, op.Endpoint.Path, truncateErrorBody(resp.Body))
				}
				return resp.Body, nil
			}
		}
		closest := closestNames(cfg.Name+"."+methodName, methodNames)
		if len(closest) == 0 {
			return nil, fmt.Errorf("%s has no method named %s", cfg.Name, methodName)
		}
		return nil, fmt.Errorf("%s has no method named %s. Closest: %s", cfg.Name, methodName, strings.Join(closest, ", "))
	}
}

func (r *ConnectorRegistry) CallPath(ctx context.Context, path string, input map[string]any) CallOutcome {
	connName, methodName, ok := strings.Cut(strings.TrimSpace(path), ".")
	if !ok || connName == "" || methodName == "" {
		return CallOutcome{
			Path:  path,
			OK:    false,
			Error: fmt.Sprintf("%s is not a method path such as neon.listProjects", path),
		}
	}
	val, err := r.Call(ctx, connName, methodName, input)
	if err != nil {
		return CallOutcome{Path: path, OK: false, Error: err.Error()}
	}
	return CallOutcome{Path: path, OK: true, Value: val}
}

type apiResponse struct {
	Status int `json:"status"`
	Body   any `json:"body"`
}

func (r *ConnectorRegistry) sendAPIRequest(ctx context.Context, apiName string, access resolvedAccess, method, reqPath string, query map[string]string, body any, origin string) (apiResponse, error) {
	allowedOrigins := make([]string, 0, len(access.origins))
	for _, o := range access.origins {
		if u, err := url.Parse(o); err == nil && u.Scheme != "" && u.Host != "" {
			allowedOrigins = append(allowedOrigins, u.Scheme+"://"+u.Host)
		}
	}
	chosenOrigin := strings.TrimSpace(origin)
	if chosenOrigin == "" && len(allowedOrigins) > 0 {
		chosenOrigin = allowedOrigins[0]
	}
	originAllowed := false
	for _, o := range allowedOrigins {
		if o == chosenOrigin {
			originAllowed = true
			break
		}
	}
	if !originAllowed {
		return apiResponse{}, fmt.Errorf("%s cannot reach %s", apiName, chosenOrigin)
	}
	baseParsed, err := url.Parse(chosenOrigin)
	if err != nil {
		return apiResponse{}, err
	}
	relParsed, err := url.Parse(reqPath)
	if err != nil {
		return apiResponse{}, err
	}
	target := baseParsed.ResolveReference(relParsed)
	if target.Scheme+"://"+target.Host != chosenOrigin {
		return apiResponse{}, fmt.Errorf("%s leaves %s", reqPath, chosenOrigin)
	}
	q := target.Query()
	for k, v := range query {
		q.Set(k, v)
	}
	for k, v := range access.authQuery {
		q.Set(k, v)
	}
	target.RawQuery = q.Encode()

	headers, err := access.headers(query)
	if err != nil {
		return apiResponse{}, err
	}

	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return apiResponse{}, err
		}
		bodyReader = bytes.NewReader(raw)
		headers["Content-Type"] = "application/json"
	}

	req, err := http.NewRequestWithContext(ctx, method, target.String(), bodyReader)
	if err != nil {
		return apiResponse{}, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return apiResponse{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return apiResponse{}, err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		parsed = string(raw)
	}
	return apiResponse{Status: resp.StatusCode, Body: parsed}, nil
}

func (r *ConnectorRegistry) Add(ctx context.Context, in AddIntegrationInput) (AddIntegrationResult, error) {
	name := strings.ToLower(strings.TrimSpace(in.Name))
	if !integrationNameRe.MatchString(name) {
		return AddIntegrationResult{}, fmt.Errorf("name must be lowercase letters, digits and underscores, 2 to 32 long, starting with a letter")
	}
	if reservedNames[name] {
		return AddIntegrationResult{}, fmt.Errorf("%s is a reserved connector name", name)
	}
	rawURL := strings.TrimSpace(in.URL)
	if !IsTemplatedHTTPURL(rawURL) {
		return AddIntegrationResult{}, fmt.Errorf("url must be an http(s) URL, optionally with {{SECRET_NAME}} placeholders")
	}
	if r.SaveConfig == nil {
		return AddIntegrationResult{}, fmt.Errorf("integration store is not configured")
	}

	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "api" {
		kind = "openapi"
	}
	specURL := strings.TrimSpace(in.SpecURL)
	specFormat := strings.ToLower(strings.TrimSpace(in.SpecFormat))
	desc := strings.TrimSpace(in.Description)
	baseURL := rawURL

	if kind == "" && specURL != "" {
		kind = "openapi"
	}
	if kind == "" && !IsTemplated(rawURL) {
		detected, err := DetectIntegration(ctx, r.httpClient(), rawURL)
		if err != nil {
			return AddIntegrationResult{}, err
		}
		kind = detected.Kind
		baseURL = detected.URL
		if specURL == "" {
			specURL = detected.SpecURL
		}
		if specFormat == "" {
			specFormat = detected.SpecFormat
		}
		if desc == "" {
			desc = detected.Description
		}
	}
	if kind == "" {
		return AddIntegrationResult{}, fmt.Errorf("kind is required when url contains placeholders")
	}
	if specFormat == "" {
		switch kind {
		case "mcp":
			specFormat = "mcp"
		case "graphql":
			specFormat = "graphql"
		default:
			specFormat = "openapi"
		}
	}
	if desc == "" {
		desc = hostOfURL(baseURL)
	}

	var auth AuthConfig
	if in.Auth != nil {
		auth = NormalizeAuth(*in.Auth, in.SecretName)
	} else {
		auth = NormalizeAuth(AuthConfig{}, in.SecretName)
	}

	cfg := ConnectorConfig{
		Name:        name,
		Kind:        kind,
		URL:         baseURL,
		BaseURL:     baseURL,
		SpecURL:     specURL,
		SpecFormat:  specFormat,
		Auth:        auth,
		Origins:     in.Origins,
		Description: desc,
		SecretName:  strings.TrimSpace(in.SecretName),
		Enabled:     true,
		Builtin:     false,
	}

	methodCount := 0
	status := "ready"
	if missing := MissingSecrets(cfg, r.ResolveSecret); len(missing) > 0 {
		status = "missing_secrets"
	} else {
		if methods, _, err := r.connectorMethods(ctx, cfg); err == nil {
			methodCount = len(methods)
		}
	}

	if err := r.SaveConfig(ctx, cfg); err != nil {
		return AddIntegrationResult{}, err
	}
	r.InvalidateCache(name)
	return AddIntegrationResult{
		Name:        cfg.Name,
		Kind:        cfg.Kind,
		URL:         cfg.EffectiveBaseURL(),
		SpecURL:     cfg.SpecURL,
		Description: cfg.Description,
		Methods:     methodCount,
		Status:      status,
	}, nil
}

func (r *ConnectorRegistry) Remove(ctx context.Context, name string) error {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return fmt.Errorf("name is required")
	}
	if r.DeleteConfig == nil {
		return fmt.Errorf("integration store is not configured")
	}
	if err := r.DeleteConfig(ctx, name); err != nil {
		return err
	}
	r.InvalidateCache(name)
	return nil
}

func appendQuery(rawURL string, query map[string]string) string {
	if len(query) == 0 {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	for k, v := range query {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func underBasePath(baseURL, reqPath string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return reqPath
	}
	basePath := strings.TrimRight(u.Path, "/")
	if basePath == "" || reqPath == basePath || strings.HasPrefix(reqPath, basePath+"/") {
		return reqPath
	}
	if strings.HasPrefix(reqPath, "/") {
		return basePath + reqPath
	}
	return basePath + "/" + reqPath
}

func toStringMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return map[string]string{}
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		if val != nil {
			out[k] = stringifyArg(val)
		}
	}
	return out
}

func stringifyArg(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(raw)
}

func truncateErrorBody(body any) string {
	text := stringifyArg(body)
	if len(text) > errorBodyMaxChars {
		return text[:errorBodyMaxChars]
	}
	return text
}

func searchTerms(query string) []string {
	parts := nonAlnumRe.Split(strings.ToLower(query), -1)
	var out []string
	for _, p := range parts {
		if len(p) > 1 {
			out = append(out, p)
		}
	}
	return out
}

func sameWord(term, word string) bool {
	return term == word || term == word+"s" || word == term+"s" || word == term+"es"
}

func methodWords(name string) []string {
	spaced := camelSplitRe.ReplaceAllString(name, "$1 $2")
	parts := nonAlnumRe.Split(strings.ToLower(spaced), -1)
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func matchScore(terms, words []string, text string) float64 {
	joined := strings.Join(words, " ")
	var score float64
	for _, term := range terms {
		matchedWord := false
		for _, w := range words {
			if sameWord(term, w) {
				matchedWord = true
				break
			}
		}
		switch {
		case matchedWord:
			score += wordMatchScore
		case strings.Contains(joined, term):
			score += nameMatchScore
		case strings.Contains(text, term):
			score += textMatchScore
		}
	}
	return score
}

func editDistance(left, right string) int {
	l := []rune(left)
	r := []rune(right)
	prev := make([]int, len(r)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(l); i++ {
		cur := make([]int, len(r)+1)
		cur[0] = i
		for j := 1; j <= len(r); j++ {
			sub := prev[j-1]
			if l[i-1] != r[j-1] {
				sub++
			}
			m := prev[j] + 1
			if cur[j-1]+1 < m {
				m = cur[j-1] + 1
			}
			if sub < m {
				m = sub
			}
			cur[j] = m
		}
		prev = cur
	}
	return prev[len(r)]
}

func closestNames(target string, candidates []string) []string {
	if len(candidates) == 0 {
		return nil
	}
	t := strings.ToLower(target)
	type scored struct {
		name string
		dist int
	}
	list := make([]scored, 0, len(candidates))
	for _, c := range candidates {
		list = append(list, scored{name: c, dist: editDistance(t, strings.ToLower(c))})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].dist != list[j].dist {
			return list[i].dist < list[j].dist
		}
		return list[i].name < list[j].name
	})
	limit := closestNamesLimit
	if len(list) < limit {
		limit = len(list)
	}
	out := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, list[i].name)
	}
	return out
}

func renderTypeSignature(connectorName, methodName string, schema map[string]any) string {
	raw, _ := json.MarshalIndent(schema, "", "  ")
	return fmt.Sprintf("declare const %s: {\n  %s: (input: %s) => Promise<unknown>;\n};", connectorName, methodName, string(raw))
}
