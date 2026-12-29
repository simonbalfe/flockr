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

const mcpToolsCacheTTL = time.Hour

type MCPToolDescriptor struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type cachedMCPTools struct {
	tools   []MCPToolDescriptor
	expires time.Time
}

var (
	mcpToolsCacheMu sync.RWMutex
	mcpToolsCache   = make(map[string]cachedMCPTools)
)

func InvalidateMCPCache(prefix string) {
	mcpToolsCacheMu.Lock()
	defer mcpToolsCacheMu.Unlock()
	if prefix == "" {
		mcpToolsCache = make(map[string]cachedMCPTools)
		return
	}
	for k := range mcpToolsCache {
		if strings.HasPrefix(k, prefix) || strings.Contains(k, prefix) {
			delete(mcpToolsCache, k)
		}
	}
}

func CachedMCPTools(ctx context.Context, cacheKey string, client *http.Client, endpoint string, headers map[string]string) ([]MCPToolDescriptor, error) {
	mcpToolsCacheMu.RLock()
	if entry, ok := mcpToolsCache[cacheKey]; ok && time.Now().Before(entry.expires) {
		mcpToolsCacheMu.RUnlock()
		return entry.tools, nil
	}
	mcpToolsCacheMu.RUnlock()

	tools, err := ListMCPTools(ctx, client, endpoint, headers)
	if err != nil {
		return nil, err
	}
	mcpToolsCacheMu.Lock()
	mcpToolsCache[cacheKey] = cachedMCPTools{tools: tools, expires: time.Now().Add(mcpToolsCacheTTL)}
	mcpToolsCacheMu.Unlock()
	return tools, nil
}

func ListMCPTools(ctx context.Context, client *http.Client, endpoint string, headers map[string]string) ([]MCPToolDescriptor, error) {
	var all []MCPToolDescriptor
	cursor := ""
	sessionID := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, sid, err := mcpRPC(ctx, client, endpoint, headers, "tools/list", params, sessionID)
		if err != nil {
			return nil, err
		}
		if sid != "" {
			sessionID = sid
		}
		var page struct {
			Tools      []MCPToolDescriptor `json:"tools"`
			NextCursor string              `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return all, nil
}

func CallMCPTool(ctx context.Context, client *http.Client, endpoint string, headers map[string]string, name string, args map[string]any) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, _, err := mcpRPC(ctx, client, endpoint, headers, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	}, "")
	if err != nil {
		return nil, err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent any  `json:"structuredContent"`
		IsError           bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		var generic any
		if json.Unmarshal(raw, &generic) == nil {
			return generic, nil
		}
		return string(raw), nil
	}
	var parts []string
	allText := true
	for _, c := range res.Content {
		if c.Type != "text" {
			allText = false
		}
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	joined := strings.Join(parts, "\n")
	if res.IsError {
		if joined == "" {
			joined = "MCP tool call failed"
		}
		return nil, fmt.Errorf("%s", joined)
	}
	if res.StructuredContent != nil {
		return res.StructuredContent, nil
	}
	if len(res.Content) == 0 || !allText {
		var generic any
		if json.Unmarshal(raw, &generic) == nil {
			return generic, nil
		}
		return string(raw), nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(joined), &parsed); err == nil {
		return parsed, nil
	}
	return joined, nil
}

func mcpRPC(ctx context.Context, client *http.Client, endpoint string, headers map[string]string, method string, params any, sessionID string) (json.RawMessage, string, error) {
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, sessionID, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, sessionID, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		if strings.TrimSpace(k) != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, sessionID, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, sessionID, err
	}
	if resp.StatusCode == http.StatusBadRequest && sessionID == "" && method != "initialize" && strings.Contains(strings.ToLower(string(raw)), "session") {
		if sid, initErr := mcpInitSession(ctx, client, endpoint, headers); initErr == nil && sid != "" {
			return mcpRPC(ctx, client, endpoint, headers, method, params, sid)
		}
	}
	if resp.StatusCode >= 300 {
		return nil, sessionID, fmt.Errorf("mcp %s status %d: %s", method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	newSID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id"))
	if newSID == "" {
		newSID = sessionID
	}
	payload := extractMCPPayload(resp.Header.Get("Content-Type"), raw)
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, newSID, fmt.Errorf("decode mcp %s response: %w", method, err)
	}
	if envelope.Error != nil {
		return nil, newSID, fmt.Errorf("mcp %s error %d: %s", method, envelope.Error.Code, envelope.Error.Message)
	}
	return envelope.Result, newSID, nil
}

func mcpInitSession(ctx context.Context, client *http.Client, endpoint string, headers map[string]string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "flockr", "version": "1.0.0"},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		if strings.TrimSpace(k) != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("mcp initialize status %d", resp.StatusCode)
	}
	return strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")), nil
}

func extractMCPPayload(contentType string, raw []byte) []byte {
	s := strings.TrimSpace(string(raw))
	if !strings.Contains(contentType, "text/event-stream") && strings.HasPrefix(s, "{") {
		return []byte(s)
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			candidate := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if strings.HasPrefix(candidate, "{") {
				return []byte(candidate)
			}
		}
	}
	return raw
}
