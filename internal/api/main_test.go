package api

import (
	"os"
	"testing"

	"github.com/simonbalfe/flockr/pkg/codemode"
)

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "flockr-test-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	for _, key := range []string{"FLOCKR_STATE_DIR", "FLOCKR_CHATGPT_AUTH_PATH", "CLAUDE_CONFIG_DIR"} {
		os.Unsetenv(key)
	}
	code := m.Run()
	codemode.Shutdown()
	os.RemoveAll(home)
	os.Exit(code)
}
