package codemode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	graphqlSchemaTTL   = time.Hour
	graphqlMaxDepth    = 4
	graphqlMaxErrChars = 2000
)

const graphqlIntrospectionQuery = `query IntrospectionQuery {
  __schema {
    queryType { name }
    mutationType { name }
    types {
      kind name description
      fields(includeDeprecated: false) { name description args { name description defaultValue type { ...TypeRef } } type { ...TypeRef } }
      inputFields { name description defaultValue type { ...TypeRef } }
      enumValues(includeDeprecated: false) { name }
    }
  }
}
fragment TypeRef on __Type { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name } } } } } } } }`

type GraphQLTypeRef struct {
	Kind   string          `json:"kind"`
	Name   string          `json:"name"`
	OfType *GraphQLTypeRef `json:"ofType"`
}

type GraphQLInputValue struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Type         GraphQLTypeRef `json:"type"`
	DefaultValue *string        `json:"defaultValue"`
}

type GraphQLField struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Args        []GraphQLInputValue `json:"args"`
	Type        GraphQLTypeRef      `json:"type"`
}

type GraphQLEnumValue struct {
	Name string `json:"name"`
}

type GraphQLFullType struct {
	Kind        string              `json:"kind"`
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Fields      []GraphQLField      `json:"fields"`
	InputFields []GraphQLInputValue `json:"inputFields"`
	EnumValues  []GraphQLEnumValue  `json:"enumValues"`
}

type GraphQLRootType struct {
	Name string `json:"name"`
}

type GraphQLSchema struct {
	QueryType    *GraphQLRootType  `json:"queryType"`
	MutationType *GraphQLRootType  `json:"mutationType"`
	Types        []GraphQLFullType `json:"types"`
}

type GraphQLResponse struct {
	Data   any `json:"data,omitempty"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors,omitempty"`
}

type GraphQLOperation struct {
	Name  string
	Field GraphQLField
	Root  string
}

type cachedGraphQLSchema struct {
	schema  GraphQLSchema
	expires time.Time
}

var (
	graphqlCacheMu sync.RWMutex
	graphqlCache   = make(map[string]cachedGraphQLSchema)
)

func InvalidateGraphQLCache(prefix string) {
	graphqlCacheMu.Lock()
	defer graphqlCacheMu.Unlock()
	if prefix == "" {
		graphqlCache = make(map[string]cachedGraphQLSchema)
		return
	}
	for k := range graphqlCache {
		if strings.HasPrefix(k, prefix) || strings.Contains(k, prefix) {
			delete(graphqlCache, k)
		}
	}
}

func PostGraphQL(ctx context.Context, client *http.Client, endpoint string, headers map[string]string, query string, variables map[string]any) (GraphQLResponse, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if variables == nil {
		variables = map[string]any{}
	}
	body, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return GraphQLResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return GraphQLResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return GraphQLResponse{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return GraphQLResponse{}, err
	}
	var out GraphQLResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		text := string(raw)
		if len(text) > graphqlMaxErrChars {
			text = text[:graphqlMaxErrChars]
		}
		return GraphQLResponse{}, fmt.Errorf("%d from GraphQL endpoint: %s", resp.StatusCode, text)
	}
	return out, nil
}

func CachedGraphQLSchema(ctx context.Context, cacheKey string, client *http.Client, endpoint string, headers map[string]string) (GraphQLSchema, error) {
	graphqlCacheMu.RLock()
	if entry, ok := graphqlCache[cacheKey]; ok && time.Now().Before(entry.expires) {
		graphqlCacheMu.RUnlock()
		return entry.schema, nil
	}
	graphqlCacheMu.RUnlock()

	resp, err := PostGraphQL(ctx, client, endpoint, headers, graphqlIntrospectionQuery, nil)
	if err != nil {
		return GraphQLSchema{}, err
	}
	dataMap, ok := resp.Data.(map[string]any)
	if !ok || dataMap["__schema"] == nil {
		return GraphQLSchema{}, fmt.Errorf("introspection failed: %s", graphqlErrorMessages(resp))
	}
	rawSchema, err := json.Marshal(dataMap["__schema"])
	if err != nil {
		return GraphQLSchema{}, err
	}
	var schema GraphQLSchema
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		return GraphQLSchema{}, err
	}
	graphqlCacheMu.Lock()
	graphqlCache[cacheKey] = cachedGraphQLSchema{schema: schema, expires: time.Now().Add(graphqlSchemaTTL)}
	graphqlCacheMu.Unlock()
	return schema, nil
}

func graphqlErrorMessages(resp GraphQLResponse) string {
	if len(resp.Errors) == 0 {
		return "the endpoint returned no schema"
	}
	msgs := make([]string, 0, len(resp.Errors))
	for _, e := range resp.Errors {
		if e.Message != "" {
			msgs = append(msgs, e.Message)
		}
	}
	joined := strings.Join(msgs, "; ")
	if len(joined) > graphqlMaxErrChars {
		return joined[:graphqlMaxErrChars]
	}
	return joined
}

func indexGraphQLTypes(schema GraphQLSchema) map[string]GraphQLFullType {
	out := make(map[string]GraphQLFullType, len(schema.Types))
	for _, t := range schema.Types {
		out[t.Name] = t
	}
	return out
}

func gqlNamedType(ref GraphQLTypeRef) string {
	cur := &ref
	for cur.OfType != nil {
		cur = cur.OfType
	}
	return cur.Name
}

func gqlTypeString(ref GraphQLTypeRef) string {
	if ref.Kind == "NON_NULL" && ref.OfType != nil {
		return gqlTypeString(*ref.OfType) + "!"
	}
	if ref.Kind == "LIST" && ref.OfType != nil {
		return "[" + gqlTypeString(*ref.OfType) + "]"
	}
	return ref.Name
}

func gqlIsRequired(v GraphQLInputValue) bool {
	return v.Type.Kind == "NON_NULL" && v.DefaultValue == nil
}

func gqlNamedKind(ref GraphQLTypeRef, types map[string]GraphQLFullType) string {
	if t, ok := types[gqlNamedType(ref)]; ok {
		return t.Kind
	}
	return "SCALAR"
}

func gqlIsComposite(ref GraphQLTypeRef, types map[string]GraphQLFullType) bool {
	k := gqlNamedKind(ref, types)
	return k == "OBJECT" || k == "INTERFACE" || k == "UNION"
}

func gqlTypeRefSchema(ref GraphQLTypeRef, types map[string]GraphQLFullType, depth int) map[string]any {
	if ref.Kind == "NON_NULL" && ref.OfType != nil {
		return gqlTypeRefSchema(*ref.OfType, types, depth)
	}
	if ref.Kind == "LIST" && ref.OfType != nil {
		return map[string]any{"type": "array", "items": gqlTypeRefSchema(*ref.OfType, types, depth)}
	}
	if ref.Kind == "SCALAR" {
		switch ref.Name {
		case "String", "ID":
			return map[string]any{"type": "string"}
		case "Int":
			return map[string]any{"type": "integer"}
		case "Float":
			return map[string]any{"type": "number"}
		case "Boolean":
			return map[string]any{"type": "boolean"}
		default:
			return map[string]any{}
		}
	}
	t, ok := types[ref.Name]
	if !ok {
		return map[string]any{}
	}
	if ref.Kind == "ENUM" {
		vals := make([]string, 0, len(t.EnumValues))
		for _, ev := range t.EnumValues {
			vals = append(vals, ev.Name)
		}
		return map[string]any{"type": "string", "enum": vals}
	}
	if ref.Kind == "INPUT_OBJECT" {
		if depth >= graphqlMaxDepth {
			return map[string]any{"type": "object"}
		}
		props := make(map[string]any, len(t.InputFields))
		var required []string
		for _, f := range t.InputFields {
			s := gqlTypeRefSchema(f.Type, types, depth+1)
			if f.Description != "" {
				s["description"] = f.Description
			}
			props[f.Name] = s
			if gqlIsRequired(f) {
				required = append(required, f.Name)
			}
		}
		out := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			out["required"] = required
		}
		return out
	}
	return map[string]any{}
}

func GraphQLFieldInputSchema(field GraphQLField, types map[string]GraphQLFullType) map[string]any {
	props := make(map[string]any, len(field.Args)+1)
	var required []string
	for _, arg := range field.Args {
		s := gqlTypeRefSchema(arg.Type, types, 0)
		if arg.Description != "" {
			s["description"] = arg.Description
		}
		props[arg.Name] = s
		if gqlIsRequired(arg) {
			required = append(required, arg.Name)
		}
	}
	if gqlIsComposite(field.Type, types) {
		props["select"] = map[string]any{
			"type":        "string",
			"description": `Selection set to return, for example "id title state { name }". Omit for the scalar fields.`,
		}
	}
	out := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func gqlHasRequiredArgs(field GraphQLField) bool {
	for _, a := range field.Args {
		if gqlIsRequired(a) {
			return true
		}
	}
	return false
}

func gqlScalarFieldNames(t GraphQLFullType, types map[string]GraphQLFullType) []string {
	var names []string
	for _, f := range t.Fields {
		if gqlHasRequiredArgs(f) {
			continue
		}
		k := gqlNamedKind(f.Type, types)
		if k == "SCALAR" || k == "ENUM" {
			names = append(names, f.Name)
		}
	}
	return names
}

func gqlFindField(t GraphQLFullType, name string) (GraphQLField, bool) {
	for _, f := range t.Fields {
		if f.Name == name && !gqlHasRequiredArgs(f) {
			return f, true
		}
	}
	return GraphQLField{}, false
}

func GraphQLDefaultSelection(ref GraphQLTypeRef, types map[string]GraphQLFullType) string {
	t, ok := types[gqlNamedType(ref)]
	if !ok || t.Kind == "UNION" {
		return "__typename"
	}
	parts := gqlScalarFieldNames(t, types)
	if nodes, ok := gqlFindField(t, "nodes"); ok {
		if nt, exists := types[gqlNamedType(nodes.Type)]; exists {
			if names := gqlScalarFieldNames(nt, types); len(names) > 0 {
				parts = append(parts, "nodes { "+strings.Join(names, " ")+" }")
			}
		}
	} else if edges, ok := gqlFindField(t, "edges"); ok {
		if et, exists := types[gqlNamedType(edges.Type)]; exists {
			if node, hasNode := gqlFindField(et, "node"); hasNode {
				if nt, exists := types[gqlNamedType(node.Type)]; exists {
					if names := gqlScalarFieldNames(nt, types); len(names) > 0 {
						parts = append(parts, "edges { node { "+strings.Join(names, " ")+" } }")
					}
				}
			}
		}
	}
	if len(parts) == 0 {
		return "__typename"
	}
	return strings.Join(parts, " ")
}

func GraphQLOperations(schema GraphQLSchema) []GraphQLOperation {
	types := indexGraphQLTypes(schema)
	used := map[string]bool{"request": true}
	var ops []GraphQLOperation
	roots := []struct {
		root string
		typ  *GraphQLRootType
	}{
		{root: "query", typ: schema.QueryType},
		{root: "mutation", typ: schema.MutationType},
	}
	for _, r := range roots {
		if r.typ == nil {
			continue
		}
		t, ok := types[r.typ.Name]
		if !ok {
			continue
		}
		for _, f := range t.Fields {
			name := SanitizeToolName(f.Name)
			if used[name] {
				name = SanitizeToolName(r.root + "_" + f.Name)
			}
			if used[name] {
				continue
			}
			used[name] = true
			ops = append(ops, GraphQLOperation{Name: name, Field: f, Root: r.root})
		}
	}
	return ops
}

func GraphQLOperationDescription(op GraphQLOperation) string {
	returns := "Returns " + gqlTypeString(op.Field.Type)
	if op.Field.Description == "" {
		return fmt.Sprintf("%s %s. %s", op.Root, op.Field.Name, returns)
	}
	return fmt.Sprintf("%s (%s %s). %s", op.Field.Description, op.Root, op.Field.Name, returns)
}

func BuildGraphQLDocument(op GraphQLOperation, args map[string]any, types map[string]GraphQLFullType) (string, map[string]any) {
	var decls []string
	var passed []string
	vars := make(map[string]any)
	for _, arg := range op.Field.Args {
		if val, ok := args[arg.Name]; ok && val != nil {
			decls = append(decls, fmt.Sprintf("$%s: %s", arg.Name, gqlTypeString(arg.Type)))
			passed = append(passed, fmt.Sprintf("%s: $%s", arg.Name, arg.Name))
			vars[arg.Name] = val
		}
	}
	selection := ""
	if gqlIsComposite(op.Field.Type, types) {
		sel, _ := args["select"].(string)
		if strings.TrimSpace(sel) == "" {
			sel = GraphQLDefaultSelection(op.Field.Type, types)
		}
		selection = " { " + sel + " }"
	}
	header := op.Root
	if len(decls) > 0 {
		header = fmt.Sprintf("%s (%s)", op.Root, strings.Join(decls, ", "))
	}
	call := op.Field.Name
	if len(passed) > 0 {
		call = fmt.Sprintf("%s(%s)", op.Field.Name, strings.Join(passed, ", "))
	}
	return fmt.Sprintf("%s { %s%s }", header, call, selection), vars
}
