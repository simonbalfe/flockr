package llm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLargeImageIsNotInlined(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLOCKR_UPLOAD_DIR", dir)
	for name, size := range map[string]int64{"small.png": 8, "huge.png": maxInlineImageBytes + 1} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
	}
	const huge = "![h](/api/v1/uploads/huge.png)"

	if got := codexUserContent(huge); got != huge {
		t.Fatalf("large image alone should stay as text, got %T", got)
	}
	encoded, err := json.Marshal(codexUserContent("![s](/api/v1/uploads/small.png) " + huge))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(encoded), `"input_image"`) != 1 || !strings.Contains(string(encoded), huge) || len(encoded) > 1000 {
		t.Fatalf("unexpected content of %d bytes", len(encoded))
	}
}
