package llm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFakePiWorker(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-pi-infer.sh")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPiClientPersistentReuseStreamingAndNativeTools(t *testing.T) {
	script := `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  case "$line" in
    *TOOL_TEST*)
      printf '{"id":"%s","type":"done","content":"","tool_calls":[{"id":"tc1","type":"function","function":{"name":"sandbox_list_files","arguments":"{\\"path\\":\\".\\"}"}}],"input_tokens":10,"output_tokens":12,"total_tokens":22,"duration_ms":50}\n' "$id"
      ;;
    *)
      printf '{"id":"%s","type":"text_delta","delta":"Hello "}\n' "$id"
      printf '{"id":"%s","type":"text_delta","delta":"pid=%s"}\n' "$id" "$$"
      printf '{"id":"%s","type":"done","content":"Hello pid=%s","tool_calls":[],"input_tokens":10,"output_tokens":5,"total_tokens":15,"duration_ms":42}\n' "$id" "$$"
      ;;
  esac
done
`
	bin := writeFakePiWorker(t, script)
	c := NewPi(bin)
	defer c.Close()

	var deltas1 []string
	resp1, err := c.Chat(context.Background(), ChatRequest{
		Model: "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{
			{Role: "system", Content: "Be concise."},
			{Role: "user", Content: "Hi"},
		},
		Tools:   []ToolSpec{{Type: "function", Function: ToolSpecFunc{Name: "sandbox_list_files", Description: "List files"}}},
		OnDelta: func(d string) { deltas1 = append(deltas1, d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(resp1.Content, "Hello pid=") {
		t.Fatalf("unexpected content: %q", resp1.Content)
	}
	if strings.Join(deltas1, "") != resp1.Content {
		t.Fatalf("expected streamed deltas %q, got %q", resp1.Content, strings.Join(deltas1, ""))
	}
	if resp1.TotalTokens != 15 || resp1.DurationMs != 42 {
		t.Fatalf("unexpected metrics: %+v", resp1)
	}

	var deltas2 []string
	resp2, err := c.Chat(context.Background(), ChatRequest{
		Model:    "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{{Role: "user", Content: "Again"}},
		Tools:    []ToolSpec{{Type: "function", Function: ToolSpecFunc{Name: "sandbox_list_files", Description: "List files"}}},
		OnDelta:  func(d string) { deltas2 = append(deltas2, d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp2.Content != resp1.Content {
		t.Fatalf("expected warm worker reuse with same pid (%q vs %q)", resp1.Content, resp2.Content)
	}

	var toolDeltas []string
	resp3, err := c.Chat(context.Background(), ChatRequest{
		Model:    "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{{Role: "user", Content: "TOOL_TEST"}},
		Tools:    []ToolSpec{{Type: "function", Function: ToolSpecFunc{Name: "sandbox_list_files", Description: "List files"}}},
		OnDelta:  func(d string) { toolDeltas = append(toolDeltas, d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp3.ToolCalls) != 1 || resp3.ToolCalls[0].Function.Name != "sandbox_list_files" {
		t.Fatalf("expected sandbox_list_files tool call, got %+v", resp3.ToolCalls)
	}
	if resp3.ToolCalls[0].Function.Arguments != `{"path":"."}` {
		t.Fatalf("unexpected tool arguments: %q", resp3.ToolCalls[0].Function.Arguments)
	}
	if len(toolDeltas) != 0 {
		t.Fatalf("expected no text deltas for pure tool call, got %v", toolDeltas)
	}
}

func TestPiClientRestartsAfterWorkerCrash(t *testing.T) {
	script := `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  printf '{"id":"%s","type":"done","content":"ok-%s","tool_calls":[],"input_tokens":1,"output_tokens":1,"total_tokens":2,"duration_ms":10}\n' "$id" "$$"
  exit 0
done
`
	bin := writeFakePiWorker(t, script)
	c := NewPi(bin)
	defer c.Close()

	resp1, err := c.Chat(context.Background(), ChatRequest{
		Model:    "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{{Role: "user", Content: "first"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := c.Chat(context.Background(), ChatRequest{
		Model:    "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{{Role: "user", Content: "second"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp1.Content == resp2.Content {
		t.Fatalf("expected fresh worker pid after exit, got same %q", resp2.Content)
	}
}

func TestPiClientRetriesTransientInteractionFailureOnFreshWorker(t *testing.T) {
	markerDir := t.TempDir()
	attemptFile := filepath.Join(markerDir, "attempts")
	pidLogFile := filepath.Join(markerDir, "pids")

	script := fmt.Sprintf(`#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  printf '%%s\n' "$$" >> %q
  if [ ! -f %q ]; then
    printf '1\n' > %q
    printf '{"id":"%%s","type":"error","error":"Interaction ended with status failed"}\n' "$id"
  else
    printf '{"id":"%%s","type":"text_delta","delta":"recovered-%%s"}\n' "$id" "$$"
    printf '{"id":"%%s","type":"done","content":"recovered-%%s","tool_calls":[],"input_tokens":5,"output_tokens":3,"total_tokens":8,"duration_ms":12}\n' "$id" "$$"
  fi
done
`, pidLogFile, attemptFile, attemptFile)

	bin := writeFakePiWorker(t, script)
	c := NewPi(bin)
	c.RetryBackoffs = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	defer c.Close()

	var deltas []string
	resp, err := c.Chat(context.Background(), ChatRequest{
		Model:    "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{{Role: "user", Content: "step 3"}},
		OnDelta:  func(d string) { deltas = append(deltas, d) },
	})
	if err != nil {
		t.Fatalf("expected transient failure to recover on retry, got error: %v", err)
	}
	if !strings.HasPrefix(resp.Content, "recovered-") {
		t.Fatalf("unexpected content: %q", resp.Content)
	}
	if strings.Join(deltas, "") != resp.Content {
		t.Fatalf("expected deltas %q, got %q", resp.Content, strings.Join(deltas, ""))
	}

	rawPids, err := os.ReadFile(pidLogFile)
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(strings.TrimSpace(string(rawPids)))
	if len(pids) != 2 {
		t.Fatalf("expected 2 attempts, got %d (%v)", len(pids), pids)
	}
	if pids[0] == pids[1] {
		t.Fatalf("expected failed worker to be discarded and retried on fresh worker pid, both were %s", pids[0])
	}
}

func TestPiClientErrorWrappedOnce(t *testing.T) {
	script := `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  printf '{"id":"%s","type":"error","error":"Interaction ended with status failed"}\n' "$id"
done
`
	bin := writeFakePiWorker(t, script)
	c := NewPi(bin)
	c.RetryBackoffs = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	defer c.Close()

	_, err := c.Chat(context.Background(), ChatRequest{
		Model:    "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{{Role: "user", Content: "always fail"}},
	})
	if err == nil {
		t.Fatal("expected error after exhausting retries")
	}
	want := "pi inference failed: Interaction ended with status failed"
	if err.Error() != want {
		t.Fatalf("expected %q, got %q", want, err.Error())
	}
}

func TestPiClientDisableInternalRetry(t *testing.T) {
	markerDir := t.TempDir()
	pidLogFile := filepath.Join(markerDir, "pids")

	script := fmt.Sprintf(`#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  printf '%%s\n' "$$" >> %q
  printf '{"id":"%%s","type":"error","error":"Interaction ended with status failed"}\n' "$id"
done
`, pidLogFile)

	bin := writeFakePiWorker(t, script)
	c := NewPi(bin)
	c.DisableInternalRetry = true
	defer c.Close()

	_, err := c.Chat(context.Background(), ChatRequest{
		Model:    "google-ai-ultra/gemini-4-neon",
		Messages: []ChatMessage{{Role: "user", Content: "fail once"}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !IsTransientPiError(err) {
		t.Fatalf("expected transient error classification for %v", err)
	}
	rawPids, err := os.ReadFile(pidLogFile)
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(strings.TrimSpace(string(rawPids)))
	if len(pids) != 1 {
		t.Fatalf("expected 1 attempt with DisableInternalRetry, got %d", len(pids))
	}
}
