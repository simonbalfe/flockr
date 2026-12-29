package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/simonbalfe/flockr/internal/llm"
)

func TestSelectLLMClientEmptyModelUsesCodexAstra(t *testing.T) {
	srv := &Server{}
	for _, provider := range []string{"", "pi"} {
		client, engine, model := srv.selectLLMClient(provider, "")
		if _, ok := client.(*llm.CodexClient); !ok || engine != "openai-codex" || model != "gpt-6.3-astra" {
			t.Fatalf("provider %q: got client %T, engine %q, model %q", provider, client, engine, model)
		}
	}
}

func TestSelectLLMClientGoogleModelStaysOnPi(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	srv := &Server{}
	client, engine, model := srv.selectLLMClient("pi", "google-ai-ultra/gemini-4-neon")
	if _, ok := client.(*llm.PiClient); !ok || engine != "pi-inference" || model != "google-ai-ultra/gemini-4-neon" {
		t.Fatalf("got client %T, engine %q, model %q", client, engine, model)
	}
}
