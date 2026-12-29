package compact

import (
	"context"
	"fmt"
	"strings"

	"github.com/simonbalfe/flockr/internal/llm"
)

const (
	compactionPrompt = `Update the running conversation summary using the earlier summary (if any) and the older messages below.
Return concise Markdown with these exact headings:
## Goal
## Constraints & Preferences
## Progress
## Key Decisions
## Next Steps
## Critical Context`
	CompactedSummaryPrefix  = "Compacted earlier conversation summary:\n\n"
	DefaultContextWindow    = 128000
	DefaultReserveTokens    = 28000
	DefaultKeepRecentTokens = 24000
	maxCompactSnippetChars  = 4000
)

type ChatCompactionConfig struct {
	ContextWindow    int
	ReserveTokens    int
	KeepRecentTokens int
}

type ChatCompactionPlan struct {
	CutIndex              int
	StartIndex            int
	PreviousSummary       string
	CompactedCount        int
	EstimatedTokensBefore int
	Request               llm.ChatRequest
}

func normalizeChatCompactionConfig(cfg ChatCompactionConfig) ChatCompactionConfig {
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = DefaultContextWindow
	}
	if cfg.ReserveTokens <= 0 {
		cfg.ReserveTokens = DefaultReserveTokens
	}
	if cfg.KeepRecentTokens <= 0 {
		cfg.KeepRecentTokens = DefaultKeepRecentTokens
	}
	return cfg
}

func estimateTokens(text string) int {
	if len(text) == 0 {
		return 0
	}
	n := len(text) / 4
	if n < 1 {
		return 1
	}
	return n
}

func EstimateChatMessageTokens(m llm.ChatMessage) int {
	total := estimateTokens(m.Content)
	for _, tc := range m.ToolCalls {
		total += estimateTokens(tc.Function.Name) + estimateTokens(tc.Function.Arguments) + 8
	}
	if total == 0 {
		total = 4
	}
	return total
}

func EstimateChatMessagesTokens(msgs []llm.ChatMessage) int {
	total := 0
	for _, m := range msgs {
		total += EstimateChatMessageTokens(m)
	}
	return total
}

func FindChatCutPoint(msgs []llm.ChatMessage, startIdx, keepRecentTokens int) int {
	if startIdx < 0 {
		startIdx = 0
	}
	if len(msgs)-startIdx <= 1 {
		return startIdx
	}
	acc := 0
	cut := startIdx
	for i := len(msgs) - 1; i >= startIdx; i-- {
		acc += EstimateChatMessageTokens(msgs[i])
		if acc >= keepRecentTokens {
			cut = i
			break
		}
	}
	for cut > startIdx && msgs[cut].Role == "tool" {
		cut--
	}
	return cut
}

func truncateForCompaction(s string, maxChars int) string {
	if len(s) <= maxChars || maxChars <= 0 {
		return s
	}
	head := maxChars / 4
	tail := maxChars - head
	omitted := len(s) - head - tail
	if omitted <= 0 {
		return s
	}
	return s[:head] + fmt.Sprintf("\n...[omitted %d chars]...\n", omitted) + s[len(s)-tail:]
}

func PrepareChatCompaction(model string, msgs []llm.ChatMessage, reportedInputTokens int, cfg ChatCompactionConfig) (ChatCompactionPlan, bool) {
	cfg = normalizeChatCompactionConfig(cfg)
	threshold := cfg.ContextWindow - cfg.ReserveTokens
	if threshold <= 0 {
		return ChatCompactionPlan{}, false
	}
	estimated := EstimateChatMessagesTokens(msgs)
	effective := estimated
	if reportedInputTokens > effective {
		effective = reportedInputTokens
	}
	if effective <= threshold {
		return ChatCompactionPlan{}, false
	}
	startIdx := 0
	if len(msgs) > 0 && msgs[0].Role == "system" {
		startIdx = 1
	}
	prevSummary := ""
	if startIdx < len(msgs) && msgs[startIdx].Role == "user" && strings.HasPrefix(msgs[startIdx].Content, CompactedSummaryPrefix) {
		prevSummary = strings.TrimSpace(strings.TrimPrefix(msgs[startIdx].Content, CompactedSummaryPrefix))
		startIdx++
	}
	cut := FindChatCutPoint(msgs, startIdx, cfg.KeepRecentTokens)
	if cut <= startIdx {
		return ChatCompactionPlan{}, false
	}
	toSummarize := msgs[startIdx:cut]
	var sb strings.Builder
	if prevSummary != "" {
		sb.WriteString("Previous summary:\n")
		sb.WriteString(prevSummary)
		sb.WriteString("\n\n")
	}
	sb.WriteString("Messages to fold into summary:\n")
	for _, m := range toSummarize {
		if len(m.ToolCalls) > 0 {
			var names []string
			for _, tc := range m.ToolCalls {
				names = append(names, fmt.Sprintf("%s(%s)", tc.Function.Name, truncateForCompaction(tc.Function.Arguments, 400)))
			}
			fmt.Fprintf(&sb, "[%s tool_calls] %s\n", m.Role, strings.Join(names, ", "))
		}
		if strings.TrimSpace(m.Content) != "" {
			fmt.Fprintf(&sb, "[%s] %s\n", m.Role, truncateForCompaction(m.Content, maxCompactSnippetChars))
		}
	}
	return ChatCompactionPlan{
		CutIndex:              cut,
		StartIndex:            startIdx,
		PreviousSummary:       prevSummary,
		CompactedCount:        len(toSummarize),
		EstimatedTokensBefore: estimated,
		Request: llm.ChatRequest{
			Model: model,
			Messages: []llm.ChatMessage{
				{Role: "system", Content: compactionPrompt},
				{Role: "user", Content: sb.String()},
			},
		},
	}, true
}

func ApplyChatCompaction(msgs []llm.ChatMessage, plan ChatCompactionPlan, summary string) []llm.ChatMessage {
	summary = strings.TrimSpace(summary)
	if summary == "" || plan.CutIndex <= 0 || plan.CutIndex > len(msgs) {
		return msgs
	}
	kept := msgs[plan.CutIndex:]
	out := make([]llm.ChatMessage, 0, len(kept)+2)
	if len(msgs) > 0 && msgs[0].Role == "system" {
		out = append(out, msgs[0])
	}
	out = append(out, llm.ChatMessage{
		Role:    "user",
		Content: CompactedSummaryPrefix + summary,
	})
	out = append(out, kept...)
	return out
}

func CompactChatMessages(ctx context.Context, client llm.Client, model string, msgs []llm.ChatMessage, reportedInputTokens int, cfg ChatCompactionConfig) ([]llm.ChatMessage, bool, string, error) {
	plan, ok := PrepareChatCompaction(model, msgs, reportedInputTokens, cfg)
	if !ok {
		return msgs, false, "", nil
	}
	resp, err := client.Chat(ctx, plan.Request)
	if err != nil {
		return msgs, false, "", err
	}
	summary := strings.TrimSpace(resp.Content)
	if summary == "" {
		return msgs, false, "", nil
	}
	return ApplyChatCompaction(msgs, plan, summary), true, summary, nil
}
