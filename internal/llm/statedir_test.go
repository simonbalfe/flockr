package llm

import (
	"path/filepath"
	"testing"
)

func TestStateDirHoldsBothProviders(t *testing.T) {
	t.Setenv("FLOCKR_CHATGPT_AUTH_PATH", "")
	t.Setenv("HOME", "/home/someone")

	t.Setenv("FLOCKR_STATE_DIR", "/state")
	if got := []string{ChatGPTAuthPath(), NewClaudeClient("").dir()}; got[0] != "/state/chatgpt-auth.json" || got[1] != "/state" {
		t.Fatalf("with FLOCKR_STATE_DIR: %v", got)
	}

	t.Setenv("FLOCKR_STATE_DIR", "")
	if got := NewClaudeClient("").dir(); got != filepath.Join("/home/someone", ".config", "flockr") {
		t.Fatalf("without FLOCKR_STATE_DIR: %s", got)
	}
}
