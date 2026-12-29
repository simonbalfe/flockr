package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectGoVersion(t *testing.T) {
	emptyDir := t.TempDir()
	if got := detectGoVersion(emptyDir); got != "" {
		t.Fatalf("expected empty version without go.mod, got %q", got)
	}

	dir1 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir1, "go.mod"), []byte("module example.com/app\n\ngo 1.26.10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectGoVersion(dir1); got != "1.26.10" {
		t.Fatalf("expected 1.26.10, got %q", got)
	}

	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "go.mod"), []byte("module example.com/app\n\ngo 1.25\ntoolchain go1.26.12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectGoVersion(dir2); got != "1.26.12" {
		t.Fatalf("expected toolchain 1.26.12, got %q", got)
	}

	dir3 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir3, "go.mod"), []byte("module example.com/app\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := detectGoVersion(dir3); got != "1.25.0" {
		t.Fatalf("expected 1.25.0, got %q", got)
	}
}

func TestBuildEnsureGoCommand(t *testing.T) {
	cmd := buildEnsureGoCommand("1.26.10")
	if !strings.Contains(cmd, "https://go.dev/dl/go1.26.10.linux-amd64.tar.gz") {
		t.Fatalf("expected exact version tarball URL in %q", cmd)
	}
	if !strings.Contains(cmd, "https://go.dev/dl/go"+sandboxDefaultGoVer+".linux-amd64.tar.gz") {
		t.Fatalf("expected fallback tarball URL in %q", cmd)
	}
	if !strings.Contains(cmd, "ln -sf /usr/local/go/bin/go /usr/local/bin/go") {
		t.Fatalf("expected /usr/local/bin/go symlink in %q", cmd)
	}
}

func TestBuildEnsureBaseToolsCommand(t *testing.T) {
	cmd := buildEnsureBaseToolsCommand()
	for _, want := range []string{
		"command -v jq",
		"command -v make",
		"command -v bun",
		"apt-get install",
		"npm i -g",
		"/usr/local/bin/bun",
		"/root/.bun/bin",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("expected %q in base tools command: %q", want, cmd)
		}
	}
}
