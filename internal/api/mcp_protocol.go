package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const (
	mcpModernVersion       = "2026-07-28"
	mcpLegacyVersion       = "2025-06-18"
	mcpServerName          = "flockr-codemode"
	mcpServerVersion       = "1.1.0"
	mcpCodeInvalidParams   = -32602
	mcpCodeInternal        = -32603
	mcpCodeHeaderMismatch  = -32020
	mcpCodeUnsupportedVers = -32022
)

type mcpError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

func (e *mcpError) Error() string { return e.Message }

func mcpInvalidParams(message string) error {
	return &mcpError{Code: mcpCodeInvalidParams, Message: message}
}

func asMCPError(err error) *mcpError {
	var known *mcpError
	if errors.As(err, &known) {
		return known
	}
	return &mcpError{Code: mcpCodeInternal, Message: err.Error()}
}

func mcpOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func mcpRequestEra(r *http.Request, method string, params json.RawMessage) (bool, *mcpError) {
	var in struct {
		Name string                     `json:"name"`
		URI  string                     `json:"uri"`
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(params, &in)
	var version string
	_ = json.Unmarshal(in.Meta["io.modelcontextprotocol/protocolVersion"], &version)
	header := r.Header.Get("MCP-Protocol-Version")
	if version == "" {
		if header == mcpModernVersion {
			return true, &mcpError{Code: mcpCodeInvalidParams, Message: "_meta is missing io.modelcontextprotocol/protocolVersion"}
		}
		return false, nil
	}
	if version != mcpModernVersion {
		return true, &mcpError{Code: mcpCodeUnsupportedVers, Message: "Unsupported protocol version", Data: map[string]any{
			"supported": []string{mcpModernVersion, mcpLegacyVersion},
			"requested": version,
		}}
	}
	if len(in.Meta["io.modelcontextprotocol/clientCapabilities"]) == 0 {
		return true, &mcpError{Code: mcpCodeInvalidParams, Message: "_meta is missing io.modelcontextprotocol/clientCapabilities"}
	}
	want := map[string]string{"MCP-Protocol-Version": version, "Mcp-Method": method}
	switch method {
	case "tools/call", "prompts/get", "events/poll", "events/stream":
		want["Mcp-Name"] = in.Name
	case "resources/read":
		want["Mcp-Name"] = in.URI
	}
	for name, value := range want {
		if got := decodeMCPHeader(r.Header.Get(name)); got != value {
			return true, &mcpError{Code: mcpCodeHeaderMismatch, Message: "Header mismatch: " + name + " does not match the request body"}
		}
	}
	return true, nil
}

func decodeMCPHeader(value string) string {
	encoded, ok := strings.CutPrefix(value, "=?base64?")
	if !ok {
		return value
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(encoded, "?="))
	if err != nil {
		return value
	}
	return string(raw)
}

func finishMCPResult(result map[string]any, method string) map[string]any {
	result["resultType"] = "complete"
	result["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": mcpServerInfo()}
	switch {
	case method == "server/discover", method == "tools/list", isMCPSkillMethod(method) && method != "prompts/get":
		result["ttlMs"] = mcpSkillsTTLMs
		result["cacheScope"] = "private"
	}
	return result
}

func mcpServerInfo() map[string]any {
	return map[string]any{"name": mcpServerName, "version": mcpServerVersion}
}

func mcpDiscoverResult(instructions string) map[string]any {
	return map[string]any{
		"supportedVersions": []string{mcpModernVersion},
		"capabilities": map[string]any{
			"tools":      map[string]any{},
			"prompts":    map[string]any{"listChanged": true},
			"resources":  map[string]any{"listChanged": true, "subscribe": true},
			"extensions": map[string]any{mcpSkillsExtension: map[string]any{}, mcpEventsExtension: map[string]any{}},
		},
		"instructions": instructions,
	}
}
