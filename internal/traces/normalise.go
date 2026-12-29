package traces

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

type Fields struct {
	Harness      string
	Machine      string
	SessionID    string
	Model        string
	ToolName     string
	InputTokens  int64
	OutputTokens int64
	Failed       bool
	Internal     bool
}

var harnessPrefixes = []struct{ prefix, harness string }{
	{"claude-code", "claude-code"},
	{"claude_code", "claude-code"},
	{"codex", "codex"},
	{"antigravity", "antigravity"},
	{"pi-coding-agent", "pi"},
}

var (
	sessionKeys    = []string{"gen_ai.conversation.id", "session.id", "conversation.id", "thread.id", "thread_id"}
	modelKeys      = []string{"gen_ai.response.model", "gen_ai.request.model", "model", "llm.model_name"}
	toolKeys       = []string{"gen_ai.tool.name", "tool_name", "tool.name"}
	genAIInputKeys = []string{"gen_ai.usage.input_tokens", "gen_ai.usage.prompt_tokens"}
	inputKeys      = []string{"input_tokens", "input_token_count", "llm.token_count.prompt"}
	outputKeys     = []string{"gen_ai.usage.output_tokens", "gen_ai.usage.completion_tokens", "output_tokens", "output_token_count", "llm.token_count.completion"}
	uncachedKeys   = []string{"cache_read_tokens", "cache_creation_tokens"}
)

func Normalise(resource, attrs map[string]any) Fields {
	input, ok := number(attrs, genAIInputKeys)
	if !ok {
		input, _ = number(attrs, inputKeys)
		for _, key := range uncachedKeys {
			extra, _ := number(attrs, []string{key})
			input += extra
		}
	}
	output, _ := number(attrs, outputKeys)
	f := Fields{
		Harness:      Harness(text(resource, []string{"service.name"})),
		Machine:      text(resource, []string{"host.name", "host.id"}),
		SessionID:    word(attrs, sessionKeys),
		Model:        text(attrs, modelKeys),
		ToolName:     text(attrs, toolKeys),
		InputTokens:  input,
		OutputTokens: output,
		Failed:       text(attrs, []string{"success"}) == "false" || text(attrs, []string{"error.type"}) != "",
	}
	if f.SessionID == "" {
		f.SessionID = word(resource, sessionKeys)
	}
	return f
}

func Harness(service string) string {
	name := strings.ToLower(strings.TrimSpace(service))
	if name == "" {
		return "unknown"
	}
	for _, known := range harnessPrefixes {
		if strings.HasPrefix(name, known.prefix) {
			return known.harness
		}
	}
	return name
}

var codexSteps = map[string]bool{"session_task.turn": true, "try_run_sampling_request": true}

func internalStep(name string, attrs map[string]any, f Fields) bool {
	return f.Harness == "codex" && !codexSteps[name] &&
		f.InputTokens+f.OutputTokens == 0 && word(attrs, []string{"codex.tool.phase"}) != "dispatch"
}

func word(values map[string]any, keys []string) string {
	for _, key := range keys {
		if v, ok := values[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func text(values map[string]any, keys []string) string {
	for _, key := range keys {
		switch v := values[key].(type) {
		case string:
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		case bool:
			return strconv.FormatBool(v)
		case int64:
			return strconv.FormatInt(v, 10)
		}
	}
	return ""
}

func number(values map[string]any, keys []string) (int64, bool) {
	for _, key := range keys {
		var n float64
		switch v := values[key].(type) {
		case int64:
			n = float64(v)
		case float64:
			n = v
		case json.Number:
			n, _ = v.Float64()
		case string:
			parsed, err := strconv.ParseFloat(v, 64)
			if err != nil {
				continue
			}
			n = parsed
		default:
			continue
		}
		if math.IsNaN(n) || n < 0 || n > 1<<53 {
			continue
		}
		return int64(n), true
	}
	return 0, false
}
