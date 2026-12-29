package api

import (
	"context"
	"strings"
	"testing"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

func TestFilterSubagentToolsStripsNestedAndWriteTools(t *testing.T) {
	parent := []llm.ToolSpec{
		subagentToolSpec(),
		{Type: "function", Function: llm.ToolSpecFunc{Name: "sandbox_read_file"}},
		{Type: "function", Function: llm.ToolSpecFunc{Name: "sandbox_write_file"}},
		{Type: "function", Function: llm.ToolSpecFunc{Name: "agent_create"}},
		{Type: "function", Function: llm.ToolSpecFunc{Name: "docs_read"}},
	}

	rw := filterSubagentTools(parent, false)
	rwNames := map[string]bool{}
	for _, s := range rw {
		rwNames[s.Function.Name] = true
	}
	if rwNames["subagent"] || rwNames["agent_create"] {
		t.Fatalf("expected subagent and agent_create to be stripped, got %v", rwNames)
	}
	if !rwNames["sandbox_read_file"] || !rwNames["sandbox_write_file"] || !rwNames["docs_read"] {
		t.Fatalf("expected read/write tools in rw mode, got %v", rwNames)
	}

	ro := filterSubagentTools(parent, true)
	roNames := map[string]bool{}
	for _, s := range ro {
		roNames[s.Function.Name] = true
	}
	if roNames["sandbox_write_file"] {
		t.Fatalf("expected write tools stripped in read_only mode, got %v", roNames)
	}
	if !roNames["sandbox_read_file"] || !roNames["docs_read"] {
		t.Fatalf("expected read-only tools preserved, got %v", roNames)
	}
}

func TestExecSubagentBlocksNestedSpawn(t *testing.T) {
	srv := &Server{}
	ctx := withSubagentDepth(context.Background(), 1)
	_, err := srv.execSubagent(ctx, sqlcgen.ActorsAgent{Name: "coder"}, "thread-1", "run-1", "tc-1", map[string]any{
		"role":   "researcher",
		"prompt": "inspect code",
	})
	if err == nil || !strings.Contains(err.Error(), "nested subagents") {
		t.Fatalf("expected nested subagent error, got %v", err)
	}
}
