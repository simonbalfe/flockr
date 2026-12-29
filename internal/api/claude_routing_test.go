package api

import (
	"testing"

	"github.com/simonbalfe/flockr/internal/llm"
)

func TestClaudeAgentsUseTheBridge(t *testing.T) {
	t.Setenv("FLOCKR_STATE_DIR", t.TempDir())
	s := &Server{}
	for _, tc := range [][2]string{{"anthropic", ""}, {"anthropic", "anthropic/claude-haiku-5-5"}, {"pi", "claude-bridge/claude-opus-5-6"}} {
		client, _, model := s.selectLLMClient(tc[0], tc[1])
		if _, ok := client.(*llm.ClaudeClient); !ok || model == "" {
			t.Fatalf("%v -> %T %q", tc, client, model)
		}
	}
	for _, tc := range [][2]string{{"anthropic-direct", ""}, {"anthropic-direct", "anthropic-direct/claude-opus-5-6"}, {"pi", "anthropic-direct/claude-haiku-5-5"}} {
		client, engine, model := s.selectLLMClient(tc[0], tc[1])
		if _, ok := client.(*llm.ClaudeDirectClient); !ok || engine != "anthropic-direct" || model == "" {
			t.Fatalf("%v -> %T %q %q", tc, client, engine, model)
		}
	}
	if client, _, _ := s.selectLLMClient("openrouter", "anthropic/claude-sonnet-4"); client == nil {
		t.Fatal("nil client")
	} else if _, ok := client.(*llm.ClaudeClient); ok {
		t.Fatal("openrouter must not use the Claude plan")
	}
}
