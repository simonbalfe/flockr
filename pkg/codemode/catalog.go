package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	specCacheTTL        = time.Hour
	openAPISchemaPrefix = "#/components/schemas/"
	openAPIParamPrefix  = "#/components/parameters/"
	swaggerSchemaPrefix = "#/definitions/"
	swaggerParamPrefix  = "#/parameters/"
	summaryFallbackLen  = 120
	maxRefDepth         = 6
)

var validHTTPMethods = map[string]bool{
	"get":    true,
	"post":   true,
	"put":    true,
	"patch":  true,
	"delete": true,
}

type EndpointParameter struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
	Schema      any    `json:"schema,omitempty"`
}

type Endpoint struct {
	OperationID string              `json:"operationId,omitempty"`
	Method      string              `json:"method"`
	Path        string              `json:"path"`
	Origin      string              `json:"origin,omitempty"`
	Summary     string              `json:"summary"`
	Description string              `json:"description"`
	Parameters  []EndpointParameter `json:"parameters"`
	Body        any                 `json:"body,omitempty"`
}

type ApiSpecView struct {
	Endpoints []Endpoint     `json:"endpoints"`
	Schemas   map[string]any `json:"schemas"`
}

type ApiOperation struct {
	Name     string
	Endpoint Endpoint
}

type cachedSpecEntry struct {
	view    ApiSpecView
	expires time.Time
}

var (
	specCacheMu sync.RWMutex
	specCache   = make(map[string]cachedSpecEntry)
)

func InvalidateSpecCache(prefix string) {
	specCacheMu.Lock()
	defer specCacheMu.Unlock()
	if prefix == "" {
		specCache = make(map[string]cachedSpecEntry)
		return
	}
	for k := range specCache {
		if strings.HasPrefix(k, prefix) || strings.Contains(k, prefix) {
			delete(specCache, k)
		}
	}
}

func ParseSpecText(raw []byte) (map[string]any, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err == nil && doc != nil {
		return doc, nil
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse spec as JSON or YAML: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("spec document is empty")
	}
	return normalizeYAMLValue(doc).(map[string]any), nil
}

func normalizeYAMLValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeYAMLValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[fmt.Sprint(k)] = normalizeYAMLValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeYAMLValue(item)
		}
		return out
	default:
		return v
	}
}

func ParseSpecBytes(raw []byte, format string) (ApiSpecView, error) {
	doc, err := ParseSpecText(raw)
	if err != nil {
		return ApiSpecView{}, err
	}
	return ParseSpecDocument(doc, format)
}

func ParseSpecDocument(doc map[string]any, format string) (ApiSpecView, error) {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "swagger" || (f == "" && doc["swagger"] != nil && doc["openapi"] == nil) {
		doc = swaggerToOpenAPI(doc)
	}
	return openAPIView(doc)
}

func FetchSpecDocument(ctx context.Context, client *http.Client, specURL string, headers map[string]string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, specURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, application/yaml;q=0.5")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s returned %d", specURL, resp.StatusCode)
	}
	return raw, nil
}

func CachedSpec(cacheKey, format string, load func() ([]byte, error)) (ApiSpecView, error) {
	specCacheMu.RLock()
	if entry, ok := specCache[cacheKey]; ok && time.Now().Before(entry.expires) {
		specCacheMu.RUnlock()
		return entry.view, nil
	}
	specCacheMu.RUnlock()

	raw, err := load()
	if err != nil {
		return ApiSpecView{}, err
	}
	view, err := ParseSpecBytes(raw, format)
	if err != nil {
		return ApiSpecView{}, err
	}
	specCacheMu.Lock()
	specCache[cacheKey] = cachedSpecEntry{view: view, expires: time.Now().Add(specCacheTTL)}
	specCacheMu.Unlock()
	return view, nil
}

func renameRefs(value any, rename func(string) string) any {
	switch x := value.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = renameRefs(item, rename)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			if k == "$ref" {
				if s, ok := v.(string); ok {
					out[k] = rename(s)
					continue
				}
			}
			out[k] = renameRefs(v, rename)
		}
		return out
	default:
		return value
	}
}

func openAPISchemaName(ref string) string {
	return strings.TrimPrefix(ref, openAPISchemaPrefix)
}

func swaggerRef(ref string) string {
	if strings.HasPrefix(ref, swaggerSchemaPrefix) {
		return openAPISchemaPrefix + strings.TrimPrefix(ref, swaggerSchemaPrefix)
	}
	return ref
}

func serverURLFromList(raw any) string {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return ""
	}
	first, ok := list[0].(map[string]any)
	if !ok {
		return ""
	}
	s, _ := first["url"].(string)
	return strings.TrimSpace(s)
}

func serverBasePath(raw any, fallback string) string {
	rawURL := serverURLFromList(raw)
	if rawURL == "" {
		return fallback
	}
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fallback
	}
	return strings.TrimRight(u.Path, "/")
}

func serverOrigin(raw any, fallback string) string {
	rawURL := serverURLFromList(raw)
	if rawURL == "" {
		return fallback
	}
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return fallback
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return fallback
	}
	return u.Scheme + "://" + u.Host
}

func firstSentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = text[:idx]
	}
	if idx := strings.Index(text, ". "); idx >= 0 {
		text = text[:idx+1]
	}
	if len(text) > summaryFallbackLen {
		return text[:summaryFallbackLen]
	}
	return text
}

func openAPIParameter(raw any, shared map[string]any) (EndpointParameter, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return EndpointParameter{}, false
	}
	if ref, ok := m["$ref"].(string); ok && strings.HasPrefix(ref, openAPIParamPrefix) {
		target, exists := shared[strings.TrimPrefix(ref, openAPIParamPrefix)]
		if !exists {
			return EndpointParameter{}, false
		}
		m, ok = target.(map[string]any)
		if !ok {
			return EndpointParameter{}, false
		}
	}
	name, _ := m["name"].(string)
	loc, _ := m["in"].(string)
	if name == "" || loc == "" {
		return EndpointParameter{}, false
	}
	req, _ := m["required"].(bool)
	desc, _ := m["description"].(string)
	var schema any
	if s, ok := m["schema"]; ok {
		schema = renameRefs(s, openAPISchemaName)
	}
	return EndpointParameter{
		Name:        name,
		In:          loc,
		Required:    req,
		Description: desc,
		Schema:      schema,
	}, true
}

func openAPIBody(op map[string]any) any {
	rb, ok := op["requestBody"].(map[string]any)
	if !ok {
		return nil
	}
	content, ok := rb["content"].(map[string]any)
	if !ok || len(content) == 0 {
		return nil
	}
	var chosen map[string]any
	if appJSON, ok := content["application/json"].(map[string]any); ok {
		chosen = appJSON
	} else {
		keys := make([]string, 0, len(content))
		for k := range content {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if c, ok := content[k].(map[string]any); ok {
				chosen = c
				break
			}
		}
	}
	if chosen == nil {
		return nil
	}
	schema, ok := chosen["schema"]
	if !ok || schema == nil {
		return nil
	}
	return renameRefs(schema, openAPISchemaName)
}

func openAPIView(doc map[string]any) (ApiSpecView, error) {
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		return ApiSpecView{}, fmt.Errorf("openapi document missing paths")
	}
	docBasePath := serverBasePath(doc["servers"], "")
	docOrigin := serverOrigin(doc["servers"], "")
	var sharedParams map[string]any
	var rawSchemas map[string]any
	if comp, ok := doc["components"].(map[string]any); ok {
		sharedParams, _ = comp["parameters"].(map[string]any)
		rawSchemas, _ = comp["schemas"].(map[string]any)
	}
	if sharedParams == nil {
		sharedParams = map[string]any{}
	}

	pathKeys := make([]string, 0, len(paths))
	for p := range paths {
		pathKeys = append(pathKeys, p)
	}
	sort.Strings(pathKeys)

	var endpoints []Endpoint
	for _, p := range pathKeys {
		item, ok := paths[p].(map[string]any)
		if !ok {
			continue
		}
		pathParams, _ := item["parameters"].([]any)
		pathBasePath := serverBasePath(item["servers"], docBasePath)
		pathOrigin := serverOrigin(item["servers"], docOrigin)

		methodKeys := make([]string, 0, len(item))
		for m := range item {
			if validHTTPMethods[strings.ToLower(m)] {
				methodKeys = append(methodKeys, m)
			}
		}
		sort.Strings(methodKeys)

		for _, m := range methodKeys {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			var params []EndpointParameter
			for _, pp := range pathParams {
				if ep, ok := openAPIParameter(pp, sharedParams); ok {
					params = append(params, ep)
				}
			}
			if opParams, ok := op["parameters"].([]any); ok {
				for _, opp := range opParams {
					if ep, ok := openAPIParameter(opp, sharedParams); ok {
						params = append(params, ep)
					}
				}
			}
			opID, _ := op["operationId"].(string)
			summary, _ := op["summary"].(string)
			desc, _ := op["description"].(string)
			if summary == "" {
				if opID != "" {
					summary = opID
				} else {
					summary = firstSentence(desc)
				}
			}
			opOrigin := serverOrigin(op["servers"], pathOrigin)
			if opOrigin == docOrigin {
				opOrigin = ""
			}
			fullPath := serverBasePath(op["servers"], pathBasePath) + p
			endpoints = append(endpoints, Endpoint{
				OperationID: opID,
				Method:      strings.ToUpper(m),
				Path:        fullPath,
				Origin:      opOrigin,
				Summary:     summary,
				Description: desc,
				Parameters:  params,
				Body:        openAPIBody(op),
			})
		}
	}

	schemas := map[string]any{}
	if rawSchemas != nil {
		if renamed, ok := renameRefs(rawSchemas, openAPISchemaName).(map[string]any); ok {
			schemas = renamed
		}
	}
	return ApiSpecView{Endpoints: endpoints, Schemas: schemas}, nil
}

func swaggerToOpenAPI(doc map[string]any) map[string]any {
	shared, _ := doc["parameters"].(map[string]any)
	if shared == nil {
		shared = map[string]any{}
	}
	scheme := "https"
	if schemes, ok := doc["schemes"].([]any); ok && len(schemes) > 0 {
		if s, ok := schemes[0].(string); ok && s != "" {
			scheme = s
		}
	}
	var servers []any
	if host, ok := doc["host"].(string); ok && host != "" {
		basePath, _ := doc["basePath"].(string)
		servers = []any{map[string]any{"url": fmt.Sprintf("%s://%s%s", scheme, host, basePath)}}
	}
	rawPaths, _ := doc["paths"].(map[string]any)
	paths := make(map[string]any, len(rawPaths))
	for p, itemRaw := range rawPaths {
		item, ok := itemRaw.(map[string]any)
		if !ok {
			continue
		}
		newItem := make(map[string]any, len(item))
		for k, v := range item {
			if k == "parameters" {
				if arr, ok := v.([]any); ok {
					converted, _ := convertSwaggerParams(arr, shared)
					newItem[k] = converted
					continue
				}
			}
			if validHTTPMethods[strings.ToLower(k)] {
				if op, ok := v.(map[string]any); ok {
					newOp := make(map[string]any, len(op))
					for okk, ov := range op {
						newOp[okk] = ov
					}
					if arr, ok := op["parameters"].([]any); ok {
						converted, bodySchema := convertSwaggerParams(arr, shared)
						newOp["parameters"] = converted
						if bodySchema != nil {
							newOp["requestBody"] = map[string]any{
								"content": map[string]any{
									"application/json": map[string]any{"schema": bodySchema},
								},
							}
						}
					}
					newItem[k] = newOp
					continue
				}
			}
			newItem[k] = v
		}
		paths[p] = newItem
	}
	defs, _ := doc["definitions"].(map[string]any)
	if defs == nil {
		defs = map[string]any{}
	}
	converted := map[string]any{
		"servers": servers,
		"paths":   paths,
		"components": map[string]any{
			"schemas": defs,
		},
	}
	return renameRefs(converted, swaggerRef).(map[string]any)
}

func convertSwaggerParams(raw []any, shared map[string]any) ([]any, any) {
	var out []any
	var bodySchema any
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if ref, ok := m["$ref"].(string); ok && strings.HasPrefix(ref, swaggerParamPrefix) {
			if target, ok := shared[strings.TrimPrefix(ref, swaggerParamPrefix)].(map[string]any); ok {
				m = target
			}
		}
		loc, _ := m["in"].(string)
		if loc == "body" {
			bodySchema = m["schema"]
			continue
		}
		schema := m["schema"]
		if schema == nil {
			s := map[string]any{}
			for _, field := range []string{"type", "format", "items", "enum"} {
				if val, exists := m[field]; exists && val != nil {
					s[field] = val
				}
			}
			schema = s
		}
		out = append(out, map[string]any{
			"name":        m["name"],
			"in":          loc,
			"required":    m["required"],
			"description": m["description"],
			"schema":      schema,
		})
	}
	return out, bodySchema
}

func SanitizeToolName(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	for strings.Contains(out, "__") {
		out = strings.ReplaceAll(out, "__", "_")
	}
	if out == "" {
		return "op"
	}
	if out[0] >= '0' && out[0] <= '9' {
		return "_" + out
	}
	return out
}

func derivedEndpointName(ep Endpoint) string {
	cleaned := strings.NewReplacer("{", "", "}", "").Replace(ep.Path)
	return SanitizeToolName(strings.ToLower(ep.Method) + "_" + cleaned)
}

func ApiOperations(view ApiSpecView) []ApiOperation {
	used := map[string]bool{"request": true}
	ops := make([]ApiOperation, 0, len(view.Endpoints))
	for _, ep := range view.Endpoints {
		preferred := derivedEndpointName(ep)
		if ep.OperationID != "" {
			preferred = SanitizeToolName(ep.OperationID)
		}
		name := preferred
		if used[name] {
			name = derivedEndpointName(ep)
		}
		if used[name] {
			continue
		}
		used[name] = true
		ops = append(ops, ApiOperation{Name: name, Endpoint: ep})
	}
	return ops
}

func OperationDescription(ep Endpoint) string {
	summary := ep.Summary
	if summary == "" {
		summary = ep.Description
	}
	route := fmt.Sprintf("%s %s%s", ep.Method, ep.Origin, ep.Path)
	if summary == "" {
		return route
	}
	return fmt.Sprintf("%s (%s)", summary, route)
}

func OperationInputSchema(ep Endpoint) map[string]any {
	props := make(map[string]any)
	var required []string
	for _, p := range ep.Parameters {
		if p.In != "path" && p.In != "query" {
			continue
		}
		prop := map[string]any{}
		if m, ok := p.Schema.(map[string]any); ok {
			for k, v := range m {
				prop[k] = v
			}
		}
		if p.Description != "" {
			prop["description"] = p.Description
		}
		props[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}
	if ep.Body != nil {
		props["body"] = ep.Body
	}
	out := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func InlineRefs(schema any, schemas map[string]any, depth int) any {
	switch x := schema.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = InlineRefs(item, schemas, depth)
		}
		return out
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			key := strings.TrimPrefix(ref, openAPISchemaPrefix)
			target, exists := schemas[key]
			if !exists || depth >= maxRefDepth {
				return map[string]any{"type": "object", "description": ref}
			}
			return InlineRefs(target, schemas, depth+1)
		}
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = InlineRefs(v, schemas, depth)
		}
		return out
	default:
		return schema
	}
}
