package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"
)

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ReasoningItem struct {
	BeforeCall int             `json:"before_call"`
	Item       json.RawMessage `json:"item"`
}

type ChatMessage struct {
	Role       string          `json:"role"`
	Content    string          `json:"content,omitempty"`
	ToolCalls  []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Reasoning  []ReasoningItem `json:"reasoning_items,omitempty"`
}

func withoutReasoning(msgs []ChatMessage) []ChatMessage {
	out := slices.Clone(msgs)
	for i := range out {
		out[i].Reasoning = nil
	}
	return out
}

type ToolSpec struct {
	Type     string       `json:"type"`
	Function ToolSpecFunc `json:"function"`
}

type ToolSpecFunc struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type ChatRequest struct {
	Model    string             `json:"model"`
	Messages []ChatMessage      `json:"messages"`
	Tools    []ToolSpec         `json:"tools,omitempty"`
	OnDelta  func(delta string) `json:"-"`
}

type ChatResponse struct {
	Content      string
	ToolCalls    []ToolCall
	Reasoning    []ReasoningItem `json:",omitempty"`
	InputTokens  int
	OutputTokens int
	TotalTokens  int
	DurationMs   int64
}

type Client interface {
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

type OpenRouterClient struct {
	APIKey  string
	BaseURL string
	HTTP    *http.Client
}

func NewOpenRouter(apiKey string) *OpenRouterClient {
	return &OpenRouterClient{
		APIKey:  apiKey,
		BaseURL: "https://openrouter.ai/api/v1/chat/completions",
		HTTP:    &http.Client{Timeout: 120 * time.Second},
	}
}

func (c *OpenRouterClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if c.APIKey == "" {
		return ChatResponse{}, fmt.Errorf("OPENROUTER_API_KEY is not set")
	}
	req.Messages = withoutReasoning(req.Messages)
	body, err := json.Marshal(req)
	if err != nil {
		return ChatResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL, bytes.NewReader(body))
	if err != nil {
		return ChatResponse{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Title", "clankr")

	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return ChatResponse{}, err
	}
	if resp.StatusCode >= 300 {
		return ChatResponse{}, fmt.Errorf("openrouter status %d: %s", resp.StatusCode, string(raw))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string           `json:"content"`
				ToolCalls []ToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ChatResponse{}, err
	}
	if len(parsed.Choices) == 0 {
		return ChatResponse{}, fmt.Errorf("openrouter returned empty choices")
	}
	return ChatResponse{
		Content:   parsed.Choices[0].Message.Content,
		ToolCalls: parsed.Choices[0].Message.ToolCalls,
	}, nil
}
