package llm

import (
	"os"
	"path/filepath"
	"strings"
)

func stateDir() string {
	if dir := strings.TrimSpace(os.Getenv("FLOCKR_STATE_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".config", "flockr")
	}
	return filepath.Join(home, ".config", "flockr")
}
