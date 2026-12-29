package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/simonbalfe/flockr/internal/compact"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type subagentDepthKey struct{}
type spanTraceKey struct{}

type spanTraceContext struct {
	traceID      string
	parentSpanID string
}

func withSpanTrace(ctx context.Context, traceID, parentSpanID string) context.Context {
	return context.WithValue(ctx, spanTraceKey{}, spanTraceContext{
		traceID:      traceID,
		parentSpanID: parentSpanID,
	})
}

func spanTraceFromContext(ctx context.Context) (string, string) {
	if ctx == nil {
		return "", ""
	}
	if v, ok := ctx.Value(spanTraceKey{}).(spanTraceContext); ok {
		return v.traceID, v.parentSpanID
	}
	return "", ""
}

type subagentStepRecord struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	DurationMs int64  `json:"duration_ms"`
}

func subagentDepthFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if v, ok := ctx.Value(subagentDepthKey{}).(int); ok {
		return v
	}
	return 0
}

func withSubagentDepth(ctx context.Context, depth int) context.Context {
	return context.WithValue(ctx, subagentDepthKey{}, depth)
}

func subagentToolSpec() llm.ToolSpec {
	return llm.ToolSpec{
		Type: "function",
		Function: llm.ToolSpecFunc{
			Name:        "subagent",
			Description: "Spawn an ephemeral, thread-private subagent (child goroutine with a fresh isolated context window) to handle a self-contained research, audit, or coding subtask and return only its concise final summary. Cannot be accessed by other threads and cannot spawn nested subagents. Call multiple subagents in one turn to run them in parallel.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"role": map[string]any{
						"type":        "string",
						"description": "Short 2-4 word role name (e.g. codebase-researcher, test-verifier, doc-auditor).",
					},
					"prompt": map[string]any{
						"type":        "string",
						"description": "Complete, self-contained instructions and exact output format to return. The subagent has a fresh context and cannot see the parent conversation.",
					},
					"model": map[string]any{
						"type":        "string",
						"description": "Optional model override. Defaults to the parent agent's model.",
					},
					"read_only": map[string]any{
						"type":        "boolean",
						"description": "When true, restricts the subagent to read-only tools only.",
					},
				},
				"required": []string{"role", "prompt"},
			},
		},
	}
}

func filterSubagentTools(parentTools []llm.ToolSpec, readOnly bool) []llm.ToolSpec {
	out := make([]llm.ToolSpec, 0, len(parentTools))
	for _, spec := range parentTools {
		name := spec.Function.Name
		switch name {
		case "subagent", "agent_create", "agent_send", "swarm_manage", "board_post", "ssh_exec", "ssh_upload":
			continue
		}
		if readOnly && !isReadOnlyFlockrTool(name) {
			continue
		}
		out = append(out, spec)
	}
	return out
}

func (s *Server) execSubagent(ctx context.Context, agent sqlcgen.ActorsAgent, threadID, parentRunID, parentToolCallID string, args map[string]any) (string, error) {
	depth := subagentDepthFromContext(ctx)
	if depth >= 1 {
		return "", fmt.Errorf("subagents cannot spawn nested subagents (max depth 1)")
	}

	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	boolArg := func(k string) bool {
		if v, ok := args[k].(bool); ok {
			return v
		}
		return false
	}

	role := strArg("role")
	prompt := strArg("prompt")
	if role == "" || prompt == "" {
		return "", fmt.Errorf("role and prompt are required")
	}
	readOnly := boolArg("read_only")
	modelName := strArg("model")
	if modelName == "" {
		modelName = agent.Model
	}
	subID := parentToolCallID
	if subID == "" {
		subID = uuid.NewString()
	}

	childCtx, cancel := context.WithTimeout(withSubagentDepth(ctx, depth+1), 10*time.Minute)
	defer cancel()

	chatClient, engineName, modelName := s.selectLLMClient(agent.Provider, modelName)

	parentTools := s.toolSpecsForThread(childCtx, agent, threadID)
	tools := filterSubagentTools(parentTools, readOnly)

	var sysLines []string
	sysLines = append(sysLines, fmt.Sprintf("You are an ephemeral, thread-private subagent (%s) spawned by @%s inside Flockr.", role, agent.Name))
	if repoName := repoNameForAgent(agent); repoName != "" {
		sysLines = append(sysLines, fmt.Sprintf("Active workspace: `/workspace/%s` (`%s`).", repoName, strings.TrimSpace(agent.RepoRef)))
	}
	if readOnly {
		sysLines = append(sysLines, "You are running in read-only mode. Do not attempt to modify files or state.")
	}
	sysLines = append(sysLines, "Batch tool calls aggressively: use `sandbox_read_files` to read multiple files at once, emit independent `sandbox_grep`/`sandbox_find`/`sandbox_read_files` calls in the same turn, and chain related shell commands with `&&`. Complete the task thoroughly using your tools, then return a concise, verified final answer directly to your parent agent. Do not ask follow-up questions.")

	chatMsgs := []llm.ChatMessage{
		{Role: "system", Content: strings.Join(sysLines, "\n\n")},
		{Role: "user", Content: prompt},
	}

	s.emitAGUI(AGUIEvent{
		Type:             AGUIEventStepStarted,
		ThreadID:         threadID,
		RunID:            parentRunID,
		AgentID:          agent.ID,
		ParentToolCallID: subID,
		StepName:         "subagent",
		Role:             role,
		Content:          prompt,
	})

	start := time.Now().UTC()
	totalTokens := 0
	var recordedSteps []subagentStepRecord
	finalReply := ""
	status := "ok"
	var runErr error

	const maxSteps = 20
	lastInputTokens := 0
	for step := 0; step < maxSteps; step++ {
		if childCtx.Err() != nil {
			runErr = childCtx.Err()
			status = "error"
			break
		}
		if compacted, did, _, cerr := compact.CompactChatMessages(childCtx, chatClient, modelName, chatMsgs, lastInputTokens, compact.ChatCompactionConfig{}); cerr == nil && did {
			chatMsgs = compacted
			lastInputTokens = 0
		}
		resp, err := chatClient.Chat(childCtx, llm.ChatRequest{
			Model:    modelName,
			Messages: chatMsgs,
			Tools:    tools,
		})
		if err != nil {
			runErr = err
			status = "error"
			break
		}
		totalTokens += resp.TotalTokens
		if resp.InputTokens > 0 {
			lastInputTokens = resp.InputTokens
		}
		if len(resp.ToolCalls) == 0 {
			finalReply = strings.TrimSpace(resp.Content)
			break
		}

		chatMsgs = append(chatMsgs, assistantToolTurn(resp))

		type subToolOut struct {
			id  string
			out string
			rec subagentStepRecord
		}
		outs := make([]subToolOut, len(resp.ToolCalls))

		execOne := func(tc llm.ToolCall) (string, subagentStepRecord) {
			innerID := tc.ID
			if innerID == "" {
				innerID = uuid.NewString()
			}
			s.emitAGUI(AGUIEvent{
				Type:             AGUIEventStepStarted,
				ThreadID:         threadID,
				RunID:            parentRunID,
				AgentID:          agent.ID,
				ParentToolCallID: subID,
				ToolCallID:       innerID,
				ToolCallName:     tc.Function.Name,
				StepName:         "subagent_tool",
				Role:             role,
			})
			t0 := time.Now()
			res, terr := s.execFlockrTool(childCtx, agent, threadID, parentRunID, tc)
			st := "done"
			if terr != nil {
				st = "error"
				res = "Error: " + terr.Error()
			}
			dur := time.Since(t0).Milliseconds()
			s.emitAGUI(AGUIEvent{
				Type:             AGUIEventStepFinished,
				ThreadID:         threadID,
				RunID:            parentRunID,
				AgentID:          agent.ID,
				ParentToolCallID: subID,
				ToolCallID:       innerID,
				ToolCallName:     tc.Function.Name,
				StepName:         "subagent_tool",
				Role:             role,
				Code:             st,
			})
			res = truncateToolOutputForTool(tc.Function.Name, res)
			return res, subagentStepRecord{ID: innerID, Name: tc.Function.Name, Status: st, DurationMs: dur}
		}

		batches := partitionToolCallBatches(resp.ToolCalls, isReadOnlyFlockrTool)
		for _, batch := range batches {
			if batch.parallel {
				var wg sync.WaitGroup
				for i, tc := range batch.calls {
					wg.Add(1)
					go func(idx int, call llm.ToolCall) {
						defer wg.Done()
						out, rec := execOne(call)
						outs[idx] = subToolOut{id: call.ID, out: out, rec: rec}
					}(batch.startIdx+i, tc)
				}
				wg.Wait()
			} else {
				for i, tc := range batch.calls {
					out, rec := execOne(tc)
					outs[batch.startIdx+i] = subToolOut{id: tc.ID, out: out, rec: rec}
				}
			}
		}

		for _, o := range outs {
			recordedSteps = append(recordedSteps, o.rec)
			chatMsgs = append(chatMsgs, llm.ChatMessage{
				Role:       "tool",
				ToolCallID: o.id,
				Content:    o.out,
			})
		}
	}

	code := "done"
	if runErr != nil {
		code = "error"
	}
	s.emitAGUI(AGUIEvent{
		Type:             AGUIEventStepFinished,
		ThreadID:         threadID,
		RunID:            parentRunID,
		AgentID:          agent.ID,
		ParentToolCallID: subID,
		StepName:         "subagent",
		Role:             role,
		Code:             code,
		Content:          finalReply,
	})

	if s.PG != nil {
		attrsMap := map[string]any{
			"role":       role,
			"engine":     engineName,
			"model":      modelName,
			"read_only":  readOnly,
			"tool_calls": len(recordedSteps),
			"steps":      recordedSteps,
			"tokens":     totalTokens,
			"prompt":     prompt,
			"reply":      finalReply,
		}
		if runErr != nil {
			attrsMap["error"] = runErr.Error()
		}
		traceID, parentSpanID := spanTraceFromContext(ctx)
		if traceID == "" {
			traceID = parentRunID
		}
		if parentSpanID == "" {
			parentSpanID = parentRunID
		}
		attrs, _ := json.Marshal(attrsMap)
		_, _ = s.PG.InsertSpan(context.Background(), sqlcgen.InsertSpanParams{
			SpanID:       uuid.NewString(),
			TraceID:      traceID,
			ParentSpanID: parentSpanID,
			AgentID:      &agent.ID,
			RunID:        &parentRunID,
			Name:         fmt.Sprintf("subagent.%s", role),
			Kind:         "internal",
			Status:       status,
			DurationMs:   time.Since(start).Milliseconds(),
			Tokens:       int32(totalTokens),
			Attributes:   attrs,
			StartedAt:    start,
		})
		s.emit("spans")
	}

	if runErr != nil {
		return "", fmt.Errorf("subagent %s failed: %w", role, runErr)
	}
	if finalReply == "" {
		return fmt.Sprintf("subagent %s completed after %d tool calls with no final text.", role, len(recordedSteps)), nil
	}
	return finalReply, nil
}
