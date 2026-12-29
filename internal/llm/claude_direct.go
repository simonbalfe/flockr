package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	claudeDirectMessagesURL  = "https://api.anthropic.com/v1/messages?beta=true"
	claudeDirectTokenURL     = "https://platform.claude.com/v1/oauth/token"
	claudeDirectClientID     = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeDirectScopes       = "user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
	claudeDirectAPIVersion   = "2023-06-01"
	claudeDirectBetaHeaders  = "oauth-2025-04-20,interleaved-thinking-2025-05-14,context-management-2025-06-27,prompt-caching-scope-2026-01-05,advisor-tool-2026-03-01,advanced-tool-use-2025-11-20,effort-2025-11-24"
	claudeDirectBillingBlock = "x-anthropic-billing-header: cc_version=2.1.280; cc_entrypoint=sdk-cli; cch=33f85;"
	claudeDirectUserAgent    = "flockr-claude-direct"
	claudeDirectMaxTokens    = 8192
	claudeDirectMin429Wait   = time.Second
	claudeDirectMax429Wait   = 15 * time.Second
)

var (
	errClaudeDirectInvalidScope = errors.New("invalid_scope")
	claudeDirectHTTP            = &http.Client{}
)

type claudeDirectCreds struct {
	Access       string
	Refresh      string
	ExpiresAt    int64
	FromAuthFile bool
	Source       string
}

type claudeDirectAuthError struct {
	msg string
}

func (e *claudeDirectAuthError) Error() string { return e.msg }

func claudeDirectIsAuthError(err error) bool {
	var auth *claudeDirectAuthError
	return errors.As(err, &auth)
}

type ClaudeDirectClient struct {
	Claude *ClaudeClient
}

func NewClaudeDirectClient(claude *ClaudeClient) *ClaudeDirectClient {
	return &ClaudeDirectClient{Claude: claude}
}

func (c *ClaudeDirectClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if c.Claude == nil {
		return ChatResponse{}, errors.New("claude direct client is not configured")
	}
	return c.Claude.ChatDirect(ctx, req)
}

type claudeDirectSystemBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type claudeDirectMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type claudeDirectTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema any    `json:"input_schema"`
}

type claudeDirectMetadata struct {
	UserID string `json:"user_id"`
}

type claudeDirectRequestBody struct {
	Model     string                    `json:"model"`
	MaxTokens int                       `json:"max_tokens"`
	System    []claudeDirectSystemBlock `json:"system"`
	Messages  []claudeDirectMessage     `json:"messages"`
	Tools     []claudeDirectTool        `json:"tools,omitempty"`
	Metadata  *claudeDirectMetadata     `json:"metadata,omitempty"`
}

func (c *ClaudeClient) DirectStatus() ClaudeStatus {
	if claudeBlockedByRoot(os.Geteuid()) {
		return ClaudeStatus{Message: errClaudeRoot.Message}
	}
	candidates := c.discoverDirectCredentials()
	if len(candidates) == 0 {
		return ClaudeStatus{Message: claudeSignInHint}
	}
	if candidates[0].FromAuthFile {
		return ClaudeStatus{Connected: true, Message: "Uses your saved Claude subscription token directly"}
	}
	return ClaudeStatus{Connected: true, Message: "Uses the Claude Code login on this machine"}
}

func (c *ClaudeClient) ChatDirect(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	start := time.Now()
	candidates := c.discoverDirectCredentials()
	if len(candidates) == 0 {
		return ChatResponse{}, &ClaudeError{Message: claudeSignedOutMessage}
	}
	var lastErr error
	for _, creds := range candidates {
		log.Printf("claude direct: credentials from %s", creds.Source)
		out, err := c.chatDirectWithCreds(ctx, req, creds)
		if err == nil {
			out.DurationMs = time.Since(start).Milliseconds()
			return out, nil
		}
		lastErr = err
		if !claudeDirectIsAuthError(err) {
			break
		}
	}
	return ChatResponse{}, claudeDirectClassify(lastErr)
}

func claudeDirectClassify(err error) error {
	if err == nil {
		return nil
	}
	var auth *claudeDirectAuthError
	if errors.As(err, &auth) {
		return &ClaudeError{Message: claudeSignedOutMessage + " (" + auth.msg + ")", signedOut: true}
	}
	msg := strings.ToLower(err.Error())
	transient := false
	for _, needle := range []string{"429", "529", "overloaded", "server_error", "eof", "reset by peer", "timeout", "unavailable"} {
		if strings.Contains(msg, needle) {
			transient = true
			break
		}
	}
	return &ClaudeError{Message: "Claude: " + err.Error(), Transient: transient}
}

func (c *ClaudeClient) chatDirectWithCreds(ctx context.Context, req ChatRequest, creds claudeDirectCreds) (ChatResponse, error) {
	body, err := buildClaudeDirectRequest(req)
	if err != nil {
		return ChatResponse{}, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return ChatResponse{}, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := claudeDirectPostMessages(ctx, payload, creds.Access)
		if err != nil {
			return ChatResponse{}, fmt.Errorf("claude direct request failed: %w", err)
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			wait := claudeDirectRetryAfter(resp.Header.Get("Retry-After"))
			_ = resp.Body.Close()
			log.Printf("claude direct: rate limited; retrying once in %s", wait)
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ChatResponse{}, ctx.Err()
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && strings.Contains(string(raw), "expired") && creds.Refresh != "" {
				refreshed, rerr := c.refreshDirectToken(ctx, creds.Refresh)
				if rerr != nil {
					return ChatResponse{}, &claudeDirectAuthError{msg: fmt.Sprintf("oauth access token expired and refresh failed: %v", rerr)}
				}
				creds.Access = refreshed
				if creds.FromAuthFile {
					if stored, lerr := c.load(); lerr == nil {
						stored.Token = refreshed
						stored.SavedAt = time.Now().Unix()
						stored.Invalid = false
						if serr := c.save(stored); serr != nil {
							log.Printf("claude direct: could not persist refreshed token: %v", serr)
						}
					}
				}
				continue
			}
			if resp.StatusCode == http.StatusUnauthorized {
				return ChatResponse{}, &claudeDirectAuthError{msg: fmt.Sprintf("oauth access token rejected (HTTP %d): %s", resp.StatusCode, claudeDirectTruncate(string(raw), 200))}
			}
			return ChatResponse{}, fmt.Errorf("claude messages HTTP %d: %s", resp.StatusCode, claudeDirectTruncate(string(raw), 300))
		}
		out, perr := claudeDirectParseResponse(resp, req.OnDelta)
		_ = resp.Body.Close()
		if perr != nil {
			return ChatResponse{}, perr
		}
		claudeDirectLogRateLimits(resp.Header)
		return out, nil
	}
	return ChatResponse{}, errors.New("claude direct retries exhausted")
}

func claudeDirectPostMessages(ctx context.Context, body []byte, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, claudeDirectMessagesEndpoint(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", claudeDirectAPIVersion)
	req.Header.Set("anthropic-beta", claudeDirectBetaHeaders)
	req.Header.Set("x-client-request-id", uuid.NewString())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", claudeDirectUserAgent)
	req.Header.Set("Content-Type", "application/json")
	return claudeDirectHTTP.Do(req)
}

func claudeDirectMessagesEndpoint() string {
	if u := strings.TrimSpace(os.Getenv("FLOCKR_CLAUDE_DIRECT_MESSAGES_URL")); u != "" {
		return u
	}
	return claudeDirectMessagesURL
}

func claudeDirectTokenEndpoint() string {
	if u := strings.TrimSpace(os.Getenv("FLOCKR_CLAUDE_DIRECT_TOKEN_URL")); u != "" {
		return u
	}
	return claudeDirectTokenURL
}

func buildClaudeDirectRequest(req ChatRequest) (claudeDirectRequestBody, error) {
	model := strings.TrimSpace(req.Model)
	for _, prefix := range []string{"anthropic-direct/", "anthropic/"} {
		model = strings.TrimPrefix(model, prefix)
	}
	if model == "" {
		model = DefaultClaudeModel
	}
	body := claudeDirectRequestBody{
		Model:     model,
		MaxTokens: claudeDirectMaxTokens,
		System:    []claudeDirectSystemBlock{{Type: "text", Text: claudeDirectBillingBlock}},
		Metadata:  claudeDirectBuildMetadata(),
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "assistant":
			var blocks []any
			if text := strings.TrimSpace(m.Content); text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
			for _, tc := range m.ToolCalls {
				args := strings.TrimSpace(tc.Function.Arguments)
				var input any = map[string]any{}
				if args != "" {
					if json.Unmarshal([]byte(args), &input) != nil {
						input = map[string]any{"raw": args}
					}
				}
				id := tc.ID
				if id == "" {
					id = uuid.NewString()
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": id, "name": tc.Function.Name, "input": input})
			}
			if len(blocks) > 0 {
				body.Messages = append(body.Messages, claudeDirectMessage{Role: "assistant", Content: blocks})
			}
		case "user":
			if text := strings.TrimSpace(m.Content); text != "" {
				body.Messages = append(body.Messages, claudeDirectMessage{Role: "user", Content: []any{map[string]any{"type": "text", "text": text}}})
			}
		case "tool":
			body.Messages = append(body.Messages, claudeDirectMessage{Role: "user", Content: []any{map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": m.Content}}})
		}
	}
	if len(body.Messages) == 0 {
		body.Messages = append(body.Messages, claudeDirectMessage{Role: "user", Content: []any{map[string]any{"type": "text", "text": "Hello"}}})
	}
	for _, t := range req.Tools {
		params := t.Function.Parameters
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		body.Tools = append(body.Tools, claudeDirectTool{Name: t.Function.Name, Description: t.Function.Description, InputSchema: params})
	}
	return body, nil
}

func claudeDirectBuildMetadata() *claudeDirectMetadata {
	deviceID, accountUUID := "", ""
	if p := claudeDirectHomePath(".claude.json"); p != "" {
		if data, err := os.ReadFile(p); err == nil {
			var doc map[string]any
			if json.Unmarshal(data, &doc) == nil {
				deviceID, _ = doc["userID"].(string)
				if oa, ok := doc["oauthAccount"].(map[string]any); ok {
					accountUUID, _ = oa["accountUuid"].(string)
				}
			}
		}
	}
	if deviceID == "" {
		deviceID = uuid.NewString()
	}
	if accountUUID == "" {
		accountUUID = "unknown-account"
	}
	inner, err := json.Marshal(map[string]string{"device_id": deviceID, "account_uuid": accountUUID, "session_id": uuid.NewString()})
	if err != nil {
		return nil
	}
	return &claudeDirectMetadata{UserID: string(inner)}
}

func claudeDirectHomePath(rel string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, rel)
}

func (c *ClaudeClient) discoverDirectCredentials() []claudeDirectCreds {
	var out []claudeDirectCreds
	seen := make(map[string]bool)
	add := func(creds claudeDirectCreds) {
		if creds.Access == "" || seen[creds.Access] {
			return
		}
		seen[creds.Access] = true
		out = append(out, creds)
	}
	if saved, err := c.load(); err == nil && saved.Token != "" && !saved.Invalid {
		creds := claudeDirectCreds{Access: saved.Token, FromAuthFile: true, Source: "saved Claude token"}
		if p := claudeDirectHomePath(".claude/.credentials.json"); p != "" {
			if other, ok := claudeDirectCredsFromFile(p); ok {
				creds.Refresh, creds.ExpiresAt = other.Refresh, other.ExpiresAt
			}
		}
		add(creds)
	}
	if p := claudeDirectHomePath(".claude/.credentials.json"); p != "" {
		if creds, ok := claudeDirectCredsFromFile(p); ok {
			creds.Source = "~/.claude/.credentials.json"
			add(creds)
		}
	}
	if os.Getenv("FLOCKR_CLAUDE_DIRECT_DISABLE_KEYCHAIN") == "" && runtime.GOOS == "darwin" {
		if raw, err := exec.Command("security", "find-generic-password", "-s", "Claude Code-credentials", "-w").Output(); err == nil {
			if creds, ok := claudeDirectCredsFromJSON(bytes.TrimSpace(raw)); ok {
				creds.Source = "macOS Keychain (Claude Code-credentials)"
				add(creds)
			} else if token := strings.TrimSpace(string(raw)); token != "" && !strings.ContainsAny(token, " \n{}") {
				add(claudeDirectCreds{Access: token, Source: "macOS Keychain (Claude Code-credentials)"})
			}
		}
	}
	return out
}

func claudeDirectCredsFromFile(path string) (claudeDirectCreds, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return claudeDirectCreds{}, false
	}
	return claudeDirectCredsFromJSON(data)
}

func claudeDirectCredsFromJSON(data []byte) (claudeDirectCreds, bool) {
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return claudeDirectCreds{}, false
	}
	get := func(keys ...string) (string, bool) {
		var cur any = doc
		for _, key := range keys {
			m, ok := cur.(map[string]any)
			if !ok {
				return "", false
			}
			cur, ok = m[key]
			if !ok {
				return "", false
			}
		}
		s, ok := cur.(string)
		return s, ok && s != ""
	}
	access, ok := get("claudeAiOauth", "accessToken")
	if !ok {
		access, ok = get("accessToken")
	}
	if !ok {
		return claudeDirectCreds{}, false
	}
	creds := claudeDirectCreds{Access: access}
	if refresh, ok := get("claudeAiOauth", "refreshToken"); ok {
		creds.Refresh = refresh
	}
	if oa, ok := doc["claudeAiOauth"].(map[string]any); ok {
		if f, ok := oa["expiresAt"].(float64); ok {
			if f > 1e12 {
				creds.ExpiresAt = int64(f) / 1000
			} else {
				creds.ExpiresAt = int64(f)
			}
		}
	}
	return creds, true
}

func (c *ClaudeClient) refreshDirectToken(ctx context.Context, refreshToken string) (string, error) {
	do := func(withScope bool) (string, error) {
		body := map[string]any{"grant_type": "refresh_token", "refresh_token": refreshToken, "client_id": claudeDirectClientID}
		if withScope {
			body["scope"] = claudeDirectScopes
		}
		payload, err := json.Marshal(body)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, claudeDirectTokenEndpoint(), bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", claudeDirectUserAgent)
		resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != http.StatusOK {
			var parsed struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(raw, &parsed)
			if parsed.Error.Code == "invalid_scope" {
				return "", errClaudeDirectInvalidScope
			}
			return "", fmt.Errorf("claude token refresh HTTP %d: %s", resp.StatusCode, claudeDirectTruncate(string(raw), 160))
		}
		var out struct {
			AccessToken string `json:"access_token"`
		}
		if json.Unmarshal(raw, &out) != nil || out.AccessToken == "" {
			return "", errors.New("claude token refresh returned malformed JSON")
		}
		return out.AccessToken, nil
	}
	access, err := do(true)
	if errors.Is(err, errClaudeDirectInvalidScope) {
		access, err = do(false)
	}
	return access, err
}

type claudeDirectToolBlock struct {
	index   int
	id      string
	name    string
	input   map[string]any
	partial strings.Builder
}

type claudeDirectAccumulator struct {
	onDelta      func(string)
	text         strings.Builder
	tools        []claudeDirectToolBlock
	inputTokens  int
	outputTokens int
}

type claudeDirectEvent struct {
	Type         string         `json:"type"`
	Index        int            `json:"index"`
	PartialJSON  string         `json:"partial_json"`
	Delta        map[string]any `json:"delta"`
	ContentBlock map[string]any `json:"content_block"`
	Message      map[string]any `json:"message"`
	Usage        map[string]any `json:"usage"`
}

func (a *claudeDirectAccumulator) toolAt(index int) *claudeDirectToolBlock {
	for i := range a.tools {
		if a.tools[i].index == index {
			return &a.tools[i]
		}
	}
	return nil
}

func (a *claudeDirectAccumulator) handle(ev claudeDirectEvent) {
	switch ev.Type {
	case "message_start":
		if usage, ok := ev.Message["usage"].(map[string]any); ok {
			a.inputTokens = claudeDirectTokenCount(usage["input_tokens"])
			a.outputTokens = claudeDirectTokenCount(usage["output_tokens"])
		}
	case "content_block_start":
		if block := ev.ContentBlock; block != nil && block["type"] == "tool_use" {
			tool := claudeDirectToolBlock{index: ev.Index, id: claudeDirectString(block["id"]), name: claudeDirectString(block["name"])}
			if input, ok := block["input"].(map[string]any); ok {
				tool.input = input
			}
			a.tools = append(a.tools, tool)
		}
	case "content_block_delta":
		if delta := ev.Delta; delta != nil {
			switch delta["type"] {
			case "text_delta":
				if text, ok := delta["text"].(string); ok {
					a.text.WriteString(text)
					if a.onDelta != nil {
						a.onDelta(text)
					}
				}
			case "input_json_delta":
				if partial, ok := delta["partial_json"].(string); ok {
					if tool := a.toolAt(ev.Index); tool != nil {
						tool.partial.WriteString(partial)
					}
				}
			}
		}
	case "input_json_delta":
		if tool := a.toolAt(ev.Index); tool != nil {
			tool.partial.WriteString(ev.PartialJSON)
		}
	case "message_delta":
		if usage := ev.Usage; usage != nil {
			a.outputTokens = claudeDirectTokenCount(usage["output_tokens"])
		}
	}
}

func (a *claudeDirectAccumulator) response() ChatResponse {
	total := a.inputTokens + a.outputTokens
	var toolCalls []ToolCall
	for _, tool := range a.tools {
		toolCalls = append(toolCalls, ToolCall{
			ID:   tool.id,
			Type: "function",
			Function: ToolFunction{
				Name:      tool.name,
				Arguments: claudeDirectArguments(tool),
			},
		})
	}
	return ChatResponse{
		Content:      strings.TrimSpace(a.text.String()),
		ToolCalls:    toolCalls,
		InputTokens:  a.inputTokens,
		OutputTokens: a.outputTokens,
		TotalTokens:  total,
	}
}

func claudeDirectArguments(tool claudeDirectToolBlock) string {
	var input any = tool.input
	if raw := strings.TrimSpace(tool.partial.String()); raw != "" {
		var parsed any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			input = parsed
		}
	}
	if input == nil {
		input = map[string]any{}
	}
	data, err := json.Marshal(input)
	if err != nil {
		return "{}"
	}
	return string(data)
}

func claudeDirectParseResponse(resp *http.Response, onDelta func(string)) (ChatResponse, error) {
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return claudeDirectParseSSE(resp.Body, onDelta)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return ChatResponse{}, err
	}
	if out, err := claudeDirectParseSingleJSON(raw, onDelta); err == nil {
		return out, nil
	}
	return claudeDirectParseNDJSON(raw, onDelta)
}

func claudeDirectParseSSE(r io.Reader, onDelta func(string)) (ChatResponse, error) {
	acc := &claudeDirectAccumulator{onDelta: onDelta}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var event, data string
	flush := func() {
		if data == "" {
			event = ""
			return
		}
		var ev claudeDirectEvent
		if json.Unmarshal([]byte(data), &ev) != nil {
			event, data = "", ""
			return
		}
		if event != "" {
			ev.Type = event
		}
		acc.handle(ev)
		event, data = "", ""
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			flush()
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimSuffix(strings.TrimPrefix(line, "data: "), "\r")
		case line == "":
			flush()
		}
	}
	flush()
	if err := scanner.Err(); err != nil {
		return ChatResponse{}, err
	}
	out := acc.response()
	if out.Content == "" && len(out.ToolCalls) == 0 {
		return ChatResponse{}, errors.New("claude stream ended without content")
	}
	return out, nil
}

func claudeDirectParseSingleJSON(raw []byte, onDelta func(string)) (ChatResponse, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ChatResponse{}, err
	}
	blocks, ok := doc["content"].([]any)
	if !ok {
		return ChatResponse{}, errors.New("claude response has no content")
	}
	acc := &claudeDirectAccumulator{onDelta: onDelta}
	for _, rawBlock := range blocks {
		block, ok := rawBlock.(map[string]any)
		if !ok {
			continue
		}
		switch block["type"] {
		case "text":
			if text, ok := block["text"].(string); ok {
				acc.text.WriteString(text)
				if onDelta != nil {
					onDelta(text)
				}
			}
		case "tool_use":
			tool := claudeDirectToolBlock{id: claudeDirectString(block["id"]), name: claudeDirectString(block["name"])}
			if input, ok := block["input"].(map[string]any); ok {
				tool.input = input
			}
			acc.tools = append(acc.tools, tool)
		}
	}
	if usage, ok := doc["usage"].(map[string]any); ok {
		acc.inputTokens = claudeDirectTokenCount(usage["input_tokens"])
		acc.outputTokens = claudeDirectTokenCount(usage["output_tokens"])
	}
	out := acc.response()
	if out.Content == "" && len(out.ToolCalls) == 0 {
		return ChatResponse{}, errors.New("claude response contained no recognizable content")
	}
	return out, nil
}

func claudeDirectParseNDJSON(raw []byte, onDelta func(string)) (ChatResponse, error) {
	acc := &claudeDirectAccumulator{onDelta: onDelta}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev claudeDirectEvent
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		acc.handle(ev)
	}
	if err := scanner.Err(); err != nil {
		return ChatResponse{}, err
	}
	out := acc.response()
	if out.Content == "" && len(out.ToolCalls) == 0 {
		return ChatResponse{}, errors.New("claude stream ended without content")
	}
	return out, nil
}

func claudeDirectTokenCount(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

func claudeDirectString(v any) string {
	s, _ := v.(string)
	return s
}

func claudeDirectTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func claudeDirectRetryAfter(raw string) time.Duration {
	if secs, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && secs > 0 {
		wait := time.Duration(secs) * time.Second
		if wait > claudeDirectMax429Wait {
			return claudeDirectMax429Wait
		}
		return wait
	}
	return claudeDirectMin429Wait
}

func claudeDirectLogRateLimits(header http.Header) {
	for key := range header {
		if strings.HasPrefix(strings.ToLower(key), "anthropic-ratelimit-unified") {
			log.Printf("claude direct %s: %s", key, header.Get(key))
		}
	}
}
