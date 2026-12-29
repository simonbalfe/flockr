package llm

import (
	"errors"
	"strings"
	"testing"
)

func TestClaudeEnvKeepsAPIBillingOut(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK"} {
		t.Setenv(k, "leak")
	}
	for _, entry := range NewClaudeClient(t.TempDir()).baseEnv(claudeSession{}) {
		if strings.HasSuffix(entry, "=leak") {
			t.Fatalf("leaked %s", entry)
		}
	}
}

func TestClaudeErrorsAndRoot(t *testing.T) {
	for raw, want := range map[string]string{
		"pi inference failed: Not logged in · Please run /login": "signed out",
		"You've hit your session limit · resets 3pm":             "usage limit",
	} {
		err := classifyClaudeError(errors.New(raw))
		if !strings.Contains(err.Error(), want) || IsTransientPiError(err) {
			t.Fatalf("%q -> %v", raw, err)
		}
	}
	if !IsTransientPiError(classifyClaudeError(errors.New("API Error: 529 overloaded"))) {
		t.Fatal("overload should retry")
	}
	t.Setenv("IS_SANDBOX", "")
	if !claudeBlockedByRoot(0) || claudeBlockedByRoot(501) {
		t.Fatal("root guard")
	}
}
