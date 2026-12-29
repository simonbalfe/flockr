package compact

import (
	"context"
	"strings"
	"testing"

	"github.com/simonbalfe/flockr/internal/llm"
)

type fakeLLM struct {
	calls int
}

func (f *fakeLLM) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	f.calls++
	return llm.ChatResponse{Content: "## Goal\nCompacted summary #" + string(rune('0'+f.calls))}, nil
}

func TestPrepareAndApplyChatCompactionPreservesToolBoundaryAndIterates(t *testing.T) {
	msgs := []llm.ChatMessage{
		{Role: "system", Content: "You are a coding agent."},
		{Role: "user", Content: strings.Repeat("initial goal context ", 40)},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "tc1", Type: "function", Function: llm.ToolFunction{Name: "sandbox_read_file", Arguments: `{"path":"a.go"}`}}}},
		{Role: "tool", ToolCallID: "tc1", Content: strings.Repeat("old file contents ", 80)},
		{Role: "assistant", Content: strings.Repeat("early analysis ", 40)},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "tc2", Type: "function", Function: llm.ToolFunction{Name: "sandbox_exec", Arguments: `{"command":"go test"}`}}}},
		{Role: "tool", ToolCallID: "tc2", Content: strings.Repeat("recent test output ", 10)},
	}

	cfg := ChatCompactionConfig{
		ContextWindow:    400,
		ReserveTokens:    100,
		KeepRecentTokens: 40,
	}

	plan, ok := PrepareChatCompaction("test-model", msgs, 0, cfg)
	if !ok {
		t.Fatalf("expected compaction plan to trigger")
	}
	if msgs[plan.CutIndex].Role == "tool" {
		t.Fatalf("cut point must not land on tool message (cut=%d)", plan.CutIndex)
	}
	if plan.CutIndex != 5 {
		t.Fatalf("expected cut index 5 (assistant tool call boundary), got %d (role=%s)", plan.CutIndex, msgs[plan.CutIndex].Role)
	}

	fl := &fakeLLM{}
	compacted, did, summary, err := CompactChatMessages(context.Background(), fl, "test-model", msgs, 0, cfg)
	if err != nil || !did || !strings.Contains(summary, "Compacted summary #1") {
		t.Fatalf("expected compaction to succeed: did=%v summary=%q err=%v", did, summary, err)
	}
	if compacted[0].Role != "system" {
		t.Fatalf("expected system prompt preserved at index 0, got %+v", compacted[0])
	}
	if compacted[1].Role != "user" || !strings.HasPrefix(compacted[1].Content, CompactedSummaryPrefix) {
		t.Fatalf("expected summary message at index 1, got %+v", compacted[1])
	}
	if compacted[2].Role != "assistant" || len(compacted[2].ToolCalls) != 1 || compacted[2].ToolCalls[0].ID != "tc2" {
		t.Fatalf("expected recent assistant tool call preserved at index 2, got %+v", compacted[2])
	}
	if compacted[3].Role != "tool" || compacted[3].ToolCallID != "tc2" {
		t.Fatalf("expected recent tool result preserved at index 3, got %+v", compacted[3])
	}

	compacted = append(compacted,
		llm.ChatMessage{Role: "assistant", Content: strings.Repeat("more progress ", 60)},
		llm.ChatMessage{Role: "user", Content: "final check"},
	)
	plan2, ok2 := PrepareChatCompaction("test-model", compacted, 500, cfg)
	if !ok2 {
		t.Fatalf("expected second compaction round to trigger via reportedInputTokens")
	}
	if !strings.Contains(plan2.PreviousSummary, "Compacted summary #1") {
		t.Fatalf("expected previous summary carried into second compaction, got %q", plan2.PreviousSummary)
	}
	if !strings.Contains(plan2.Request.Messages[1].Content, "Previous summary:") {
		t.Fatalf("expected Previous summary section in compaction prompt")
	}
}
