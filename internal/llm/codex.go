package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	chatGPTDefaultAPIBase    = "https://api.openai.com/v1"
	chatGPTUsageURL          = "https://chatgpt.com/settings/usage"
	codexDefaultModel        = "gpt-6.3-astra"
	DefaultModel             = "openai-codex/" + codexDefaultModel
	codexDefaultInstructions = "You are a concise, helpful coding agent."
	codexToolNamespace       = "flockr"
)

type CodexClient struct {
	AuthPath    string
	Issuer      string
	APIBase     string
	HTTP        *http.Client
	Now         func() time.Time
	RetryDelay  time.Duration
	CallTimeout time.Duration

	mu        sync.Mutex
	pendingMu sync.Mutex
	pending   *chatGPTPending
}

type ChatGPTError struct {
	Status    int
	Code      string
	Message   string
	RequestID string
}

func (e *ChatGPTError) Error() string {
	var b strings.Builder
	switch e.Code {
	case "subscription_sharing_usage_limit_exceeded":
		b.WriteString("ChatGPT plan usage limit reached; manage usage at " + chatGPTUsageURL)
	default:
		b.WriteString("ChatGPT request failed")
	}
	if e.Status != 0 {
		fmt.Fprintf(&b, " (status %d)", e.Status)
	}
	if e.Code != "" {
		b.WriteString(": " + e.Code)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	if e.RequestID != "" {
		b.WriteString(" [request " + e.RequestID + "]")
	}
	return b.String()
}

func (e *ChatGPTError) Retryable() bool {
	if strings.Contains(e.Code, "usage_limit") {
		return false
	}
	switch e.Code {
	case "rate_limit_exceeded", "slow_down", "server_is_overloaded", "server_error",
		"subscription_sharing_usage_unavailable", "subscription_sharing_user_unavailable":
		return true
	}
	return e.Status == http.StatusTooManyRequests || e.Status >= 500
}

type ChatGPTModel struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Visibility  string `json:"visibility"`
}

type codexToolDef struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Strict      bool           `json:"strict"`
}

type codexNamespace struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Tools       []codexToolDef `json:"tools"`
}

type codexRequest struct {
	Model        string           `json:"model"`
	Input        []any            `json:"input"`
	Instructions string           `json:"instructions"`
	Tools        []codexNamespace `json:"tools,omitempty"`
	Store        bool             `json:"store"`
	Stream       bool             `json:"stream"`
}

type codexStreamItem struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Arguments string `json:"arguments"`
}

type codexStreamError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type codexUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type codexStreamEvent struct {
	Type      string            `json:"type"`
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Delta     string            `json:"delta"`
	Text      string            `json:"text"`
	ItemID    string            `json:"item_id"`
	CallID    string            `json:"call_id"`
	Name      string            `json:"name"`
	Arguments string            `json:"arguments"`
	Item      *codexStreamItem  `json:"item"`
	Error     *codexStreamError `json:"error"`
	Response  *struct {
		Status            string            `json:"status"`
		Error             *codexStreamError `json:"error"`
		Usage             *codexUsage       `json:"usage"`
		Output            []codexStreamItem `json:"output"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	} `json:"response"`
}

func NewCodexClient(authPath string) *CodexClient {
	p := strings.TrimSpace(authPath)
	if p == "" {
		p = ChatGPTAuthPath()
	}
	return &CodexClient{
		AuthPath: p,
		Issuer:   chatGPTDefaultIssuer,
		APIBase:  chatGPTDefaultAPIBase,
		HTTP:     &http.Client{},
	}
}

func (c *CodexClient) apiBase() string {
	if strings.TrimSpace(c.APIBase) != "" {
		return strings.TrimRight(c.APIBase, "/")
	}
	return chatGPTDefaultAPIBase
}

func (c *CodexClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *CodexClient) authorized(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	token, err := c.accessToken(ctx, "")
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.apiBase()+path, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("create ChatGPT request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", chatGPTUserAgent)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "text/event-stream")
		}
		resp, err := c.httpClient().Do(req)
		if err != nil {
			return nil, fmt.Errorf("ChatGPT request failed: %w", err)
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		if resp.StatusCode != http.StatusUnauthorized || attempt > 0 {
			defer resp.Body.Close()
			return nil, parseChatGPTError(resp)
		}
		_ = resp.Body.Close()
		if token, err = c.accessToken(ctx, token); err != nil {
			return nil, err
		}
	}
}

func parseChatGPTError(resp *http.Response) *ChatGPTError {
	out := &ChatGPTError{Status: resp.StatusCode, RequestID: resp.Header.Get("x-request-id")}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return out
	}
	var body struct {
		Error  json.RawMessage `json:"error"`
		Detail string          `json:"detail"`
	}
	if json.Unmarshal(data, &body) != nil {
		return out
	}
	out.Message = body.Detail
	var code string
	var object codexStreamError
	if json.Unmarshal(body.Error, &code) == nil {
		out.Code = code
	} else if json.Unmarshal(body.Error, &object) == nil {
		out.Code = object.Code
		out.Message = object.Message
	}
	return out
}

func (c *CodexClient) ListModels(ctx context.Context) ([]ChatGPTModel, error) {
	resp, err := c.authorized(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Models []ChatGPTModel `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode ChatGPT models: %w", err)
	}
	var out []ChatGPTModel
	for _, m := range body.Models {
		if m.Visibility == "list" && m.Slug != "" {
			out = append(out, m)
		}
	}
	return out, nil
}

func (c *CodexClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	start := time.Now()
	body, err := json.Marshal(buildCodexRequest(req))
	if err != nil {
		return ChatResponse{}, fmt.Errorf("encode ChatGPT request: %w", err)
	}
	resp, err := c.authorized(ctx, http.MethodPost, "/responses", body)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()
	out, err := parseCodexSSEStream(resp.Body, req.OnDelta)
	if err != nil {
		return ChatResponse{}, err
	}
	out.DurationMs = time.Since(start).Milliseconds()
	return out, nil
}

func buildCodexRequest(req ChatRequest) codexRequest {
	model := strings.TrimSpace(req.Model)
	model = strings.TrimPrefix(model, "openai-codex/")
	model = strings.TrimPrefix(model, "codex/")
	if model == "" {
		model = codexDefaultModel
	}

	var sysParts []string
	input := make([]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			if txt := strings.TrimSpace(m.Content); txt != "" {
				sysParts = append(sysParts, txt)
			}
		case "user":
			input = append(input, map[string]any{"role": "user", "content": codexUserContent(m.Content)})
		case "assistant":
			reasoning := m.Reasoning
			replayReasoning := func(call int) {
				for len(reasoning) > 0 && reasoning[0].BeforeCall <= call {
					input = append(input, reasoning[0].Item)
					reasoning = reasoning[1:]
				}
			}
			replayReasoning(0)
			if strings.TrimSpace(m.Content) != "" {
				input = append(input, map[string]any{"role": "assistant", "content": m.Content})
			}
			for i, tc := range m.ToolCalls {
				replayReasoning(i)
				callID := tc.ID
				if callID == "" {
					callID = "call_" + tc.Function.Name
				}
				args := tc.Function.Arguments
				if strings.TrimSpace(args) == "" {
					args = "{}"
				}
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   callID,
					"namespace": codexToolNamespace,
					"name":      tc.Function.Name,
					"arguments": args,
				})
			}
		case "tool":
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolCallID,
				"output":  m.Content,
			})
		}
	}
	if len(input) == 0 {
		input = append(input, map[string]any{"role": "user", "content": "Hello"})
	}

	instructions := strings.Join(sysParts, "\n\n")
	if strings.TrimSpace(instructions) == "" {
		instructions = codexDefaultInstructions
	}

	var tools []codexNamespace
	if len(req.Tools) > 0 {
		namespace := codexNamespace{Type: "namespace", Name: codexToolNamespace, Description: "Flockr agent tools."}
		for _, t := range req.Tools {
			params := t.Function.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			namespace.Tools = append(namespace.Tools, codexToolDef{
				Type:        "function",
				Name:        t.Function.Name,
				Description: t.Function.Description,
				Parameters:  params,
			})
		}
		tools = []codexNamespace{namespace}
	}

	return codexRequest{
		Model:        model,
		Input:        input,
		Instructions: instructions,
		Tools:        tools,
		Store:        false,
		Stream:       true,
	}
}

func parseCodexSSEStream(r io.Reader, onDelta func(string)) (ChatResponse, error) {
	type pendingCall struct {
		itemID string
		callID string
		name   string
		args   strings.Builder
		done   bool
	}

	var (
		answer     strings.Builder
		reasoning  []ReasoningItem
		callOrder  []string
		callsByKey = make(map[string]*pendingCall)
		usage      codexUsage
		completed  bool
	)

	getCall := func(key string) *pendingCall {
		if pc, ok := callsByKey[key]; ok {
			return pc
		}
		pc := &pendingCall{itemID: key}
		callsByKey[key] = pc
		callOrder = append(callOrder, key)
		return pc
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev codexStreamEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return ChatResponse{}, fmt.Errorf("decode ChatGPT stream event: %w", err)
		}
		if ev.Type == "response.output_item.done" && ev.Item != nil && ev.Item.Type == "reasoning" {
			var raw struct {
				Item json.RawMessage `json:"item"`
			}
			if err := json.Unmarshal([]byte(data), &raw); err != nil {
				return ChatResponse{}, fmt.Errorf("decode ChatGPT reasoning item: %w", err)
			}
			reasoning = append(reasoning, ReasoningItem{BeforeCall: len(callOrder), Item: raw.Item})
		}
		switch ev.Type {
		case "response.output_text.delta":
			if ev.Delta != "" {
				answer.WriteString(ev.Delta)
				if onDelta != nil {
					onDelta(ev.Delta)
				}
			}
		case "response.output_text.done":
			if answer.Len() == 0 && ev.Text != "" {
				answer.WriteString(ev.Text)
				if onDelta != nil {
					onDelta(ev.Text)
				}
			}
		case "response.output_item.added":
			if ev.Item != nil && ev.Item.Type == "function_call" && ownCodexTool(ev.Item) {
				key := ev.Item.ID
				if key == "" {
					key = ev.Item.CallID
				}
				if key == "" {
					key = fmt.Sprintf("call_%d", len(callOrder))
				}
				pc := getCall(key)
				if ev.Item.CallID != "" {
					pc.callID = ev.Item.CallID
				}
				if ev.Item.Name != "" {
					pc.name = ev.Item.Name
				}
				if ev.Item.Arguments != "" && pc.args.Len() == 0 {
					pc.args.WriteString(ev.Item.Arguments)
				}
			}
		case "response.function_call_arguments.delta":
			key := ev.ItemID
			if key == "" {
				key = ev.CallID
			}
			if key != "" && ev.Delta != "" {
				pc := getCall(key)
				if ev.CallID != "" && pc.callID == "" {
					pc.callID = ev.CallID
				}
				pc.args.WriteString(ev.Delta)
			}
		case "response.function_call_arguments.done":
			key := ev.ItemID
			if key == "" {
				key = ev.CallID
			}
			if key != "" {
				pc := getCall(key)
				if ev.Name != "" {
					pc.name = ev.Name
				}
				if ev.CallID != "" && pc.callID == "" {
					pc.callID = ev.CallID
				}
				if ev.Arguments != "" {
					pc.args.Reset()
					pc.args.WriteString(ev.Arguments)
				}
				pc.done = true
			}
		case "response.output_item.done":
			if ev.Item != nil && ev.Item.Type == "function_call" && ownCodexTool(ev.Item) {
				key := ev.Item.ID
				if key == "" {
					key = ev.Item.CallID
				}
				if key == "" {
					key = fmt.Sprintf("call_%d", len(callOrder))
				}
				pc := getCall(key)
				if ev.Item.CallID != "" {
					pc.callID = ev.Item.CallID
				}
				if ev.Item.Name != "" {
					pc.name = ev.Item.Name
				}
				if ev.Item.Arguments != "" {
					pc.args.Reset()
					pc.args.WriteString(ev.Item.Arguments)
				}
				pc.done = true
			}
		case "response.completed":
			completed = true
			if ev.Response != nil {
				if ev.Response.Usage != nil {
					usage = *ev.Response.Usage
				}
				for _, item := range ev.Response.Output {
					if item.Type != "function_call" || !ownCodexTool(&item) {
						continue
					}
					key := item.ID
					if key == "" {
						key = item.CallID
					}
					if key == "" {
						continue
					}
					pc := getCall(key)
					if item.CallID != "" {
						pc.callID = item.CallID
					}
					if item.Name != "" {
						pc.name = item.Name
					}
					if item.Arguments != "" && pc.args.Len() == 0 {
						pc.args.WriteString(item.Arguments)
					}
				}
			}
		case "error":
			if ev.Error != nil {
				return ChatResponse{}, &ChatGPTError{Code: ev.Error.Code, Message: ev.Error.Message}
			}
			return ChatResponse{}, &ChatGPTError{Code: ev.Code, Message: ev.Message}
		case "response.failed":
			failure := &ChatGPTError{}
			if ev.Response != nil && ev.Response.Error != nil {
				failure.Code, failure.Message = ev.Response.Error.Code, ev.Response.Error.Message
			}
			return ChatResponse{}, failure
		case "response.incomplete":
			reason := "unknown reason"
			if ev.Response != nil && ev.Response.IncompleteDetails != nil {
				reason = ev.Response.IncompleteDetails.Reason
			}
			return ChatResponse{}, fmt.Errorf("ChatGPT response is incomplete: %s", reason)
		}
		if completed {
			break
		}
	}
	if !completed {
		if err := scanner.Err(); err != nil {
			return ChatResponse{}, fmt.Errorf("ChatGPT stream was interrupted before response.completed: %w", err)
		}
		return ChatResponse{}, errors.New("ChatGPT stream was interrupted before response.completed")
	}

	var toolCalls []ToolCall
	for _, key := range callOrder {
		pc := callsByKey[key]
		if pc.name == "" {
			continue
		}
		callID := pc.callID
		if callID == "" {
			callID = pc.itemID
		}
		args := strings.TrimSpace(pc.args.String())
		if args == "" {
			args = "{}"
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:   callID,
			Type: "function",
			Function: ToolFunction{
				Name:      pc.name,
				Arguments: args,
			},
		})
	}

	total := usage.TotalTokens
	if total == 0 {
		total = usage.InputTokens + usage.OutputTokens
	}
	return ChatResponse{
		Content:      strings.TrimSpace(answer.String()),
		ToolCalls:    toolCalls,
		Reasoning:    reasoning,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		TotalTokens:  total,
	}, nil
}

func ownCodexTool(item *codexStreamItem) bool {
	return item.Namespace == "" || item.Namespace == codexToolNamespace
}
