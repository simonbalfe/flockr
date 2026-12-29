package codemode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	probeTimeout     = 10 * time.Second
	descriptionLimit = 1000
)

type Detection struct {
	Kind        string `json:"kind"`
	URL         string `json:"url"`
	SpecURL     string `json:"spec_url,omitempty"`
	SpecFormat  string `json:"spec_format"`
	Description string `json:"description"`
}

func truncateDescription(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > descriptionLimit {
		return s[:descriptionLimit]
	}
	return s
}

func hostOfURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

func DetectIntegration(ctx context.Context, client *http.Client, rawURL string) (Detection, error) {
	if client == nil {
		client = &http.Client{Timeout: probeTimeout}
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	mcpDesc, mcpOK, mcpNote := probeMCP(probeCtx, client, rawURL)
	if mcpOK {
		desc := mcpDesc
		if desc == "" {
			desc = hostOfURL(rawURL)
		}
		return Detection{
			Kind:        "mcp",
			URL:         rawURL,
			SpecFormat:  "mcp",
			Description: truncateDescription(desc),
		}, nil
	}

	oaURL, oaFormat, oaDesc, oaOK, oaNote := probeOpenAPI(probeCtx, client, rawURL)
	if oaOK {
		desc := oaDesc
		if desc == "" {
			desc = hostOfURL(oaURL)
		}
		return Detection{
			Kind:        "openapi",
			URL:         oaURL,
			SpecURL:     rawURL,
			SpecFormat:  oaFormat,
			Description: truncateDescription(desc),
		}, nil
	}

	gqlOK, gqlNote := probeGraphQL(probeCtx, client, rawURL)
	if gqlOK {
		return Detection{
			Kind:        "graphql",
			URL:         rawURL,
			SpecFormat:  "graphql",
			Description: hostOfURL(rawURL),
		}, nil
	}

	return Detection{}, fmt.Errorf(
		"could not tell what %s is. Tried MCP initialize (%s), OpenAPI document (%s), GraphQL {__typename} (%s). Pass kind to choose one.",
		rawURL, mcpNote, oaNote, gqlNote,
	)
}

func probeMCP(ctx context.Context, client *http.Client, rawURL string) (string, bool, string) {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "flockr", "version": "1.0.0"},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return "", false, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return "", false, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized && resp.Header.Get("WWW-Authenticate") != "" {
		return "", true, ""
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, fmt.Sprintf("status %d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(resp.Body)
	payload := extractMCPPayload(resp.Header.Get("Content-Type"), raw)
	var reply struct {
		Result *struct {
			ServerInfo *struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	if err := json.Unmarshal(payload, &reply); err != nil || reply.Result == nil {
		return "", false, "no JSON-RPC initialize result"
	}
	if reply.Result.Instructions != "" {
		return reply.Result.Instructions, true, ""
	}
	if reply.Result.ServerInfo != nil {
		return reply.Result.ServerInfo.Name, true, ""
	}
	return "", true, ""
}

func probeOpenAPI(ctx context.Context, client *http.Client, rawURL string) (baseURL, format, desc string, ok bool, note string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", "", false, err.Error()
	}
	req.Header.Set("Accept", "application/json, application/yaml;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", false, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", "", false, fmt.Sprintf("status %d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(resp.Body)
	doc, err := ParseSpecText(raw)
	if err != nil {
		return "", "", "", false, "not a JSON or YAML document with an openapi or swagger key"
	}
	_, hasOpenAPI := doc["openapi"].(string)
	_, hasSwagger := doc["swagger"].(string)
	if !hasOpenAPI && !hasSwagger {
		return "", "", "", false, "not a JSON or YAML document with an openapi or swagger key"
	}
	specFormat := "openapi"
	if !hasOpenAPI {
		specFormat = "swagger"
	}
	var title string
	if info, ok := doc["info"].(map[string]any); ok {
		title, _ = info["title"].(string)
	}
	resolvedURL := resolveSpecServerURL(rawURL, doc, hasOpenAPI)
	return resolvedURL, specFormat, title, true, ""
}

func resolveSpecServerURL(specURL string, doc map[string]any, isOpenAPI bool) string {
	var declared string
	if isOpenAPI {
		declared = serverURLFromList(doc["servers"])
	} else if host, ok := doc["host"].(string); ok && host != "" {
		scheme := "https"
		if schemes, ok := doc["schemes"].([]any); ok && len(schemes) > 0 {
			if s, ok := schemes[0].(string); ok && s != "" {
				scheme = s
			}
		}
		basePath, _ := doc["basePath"].(string)
		declared = fmt.Sprintf("%s://%s%s", scheme, host, basePath)
	}
	specParsed, err := url.Parse(specURL)
	if err != nil {
		return strings.TrimRight(declared, "/")
	}
	if declared == "" {
		return specParsed.Scheme + "://" + specParsed.Host
	}
	rel, err := url.Parse(declared)
	if err != nil {
		return specParsed.Scheme + "://" + specParsed.Host
	}
	return strings.TrimRight(specParsed.ResolveReference(rel).String(), "/")
}

func probeGraphQL(ctx context.Context, client *http.Client, rawURL string) (bool, string) {
	body, _ := json.Marshal(map[string]any{"query": "{__typename}"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return false, "status 401"
	}
	raw, _ := io.ReadAll(resp.Body)
	var reply map[string]any
	if err := json.Unmarshal(raw, &reply); err != nil {
		return false, fmt.Sprintf("status %d, no data or errors", resp.StatusCode)
	}
	if _, hasData := reply["data"]; hasData {
		return true, ""
	}
	if _, hasErrors := reply["errors"]; hasErrors {
		return true, ""
	}
	return false, fmt.Sprintf("status %d, no data or errors", resp.StatusCode)
}
