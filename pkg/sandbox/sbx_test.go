package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSBXProviderProtocol(t *testing.T) {
	stopped := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sbx_test_key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sbx-n1-abc123", "state": "running"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes/sbx-n1-abc123/exec":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"type":"stdout","data":"42\n"}` + "\n" + `{"type":"exit","code":0}` + "\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes/sbx-n1-abc123/preview":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"url": "https://preview.sbx.example/abc"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes/sbx-n1-abc123/stop":
			stopped = true
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "saving"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sbx := NewSBX(srv.URL, "sbx_test_key", "")
	res, err := sbx.Exec(context.Background(), "bot-1", "", "python3 -c 'print(6*7)'", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "42" {
		t.Fatalf("expected 42, got %+v", res)
	}
	previewURL, err := sbx.Preview(context.Background(), "bot-1", 3000)
	if err != nil || !strings.Contains(previewURL, "preview.sbx.example") {
		t.Fatalf("unexpected preview: %q err=%v", previewURL, err)
	}
	if err := sbx.Stop("bot-1"); err != nil || !stopped {
		t.Fatalf("expected stop call, stopped=%v err=%v", stopped, err)
	}
}

func TestSBXExecTimeoutClampingAndMax(t *testing.T) {
	var mu sync.Mutex
	var recordedTimeouts []int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sbx-timeout-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes/sbx-timeout-1/exec":
			var body struct {
				TimeoutSec int `json:"timeout_sec"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			recordedTimeouts = append(recordedTimeouts, body.TimeoutSec)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"type":"exit","code":0}` + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sbx := NewSBX(srv.URL, "sbx_test_key", "")
	cases := []struct {
		in   time.Duration
		want int
	}{
		{0, 30},
		{-5 * time.Second, 30},
		{45 * time.Second, 45},
		{180 * time.Second, 180},
		{300 * time.Second, 300},
		{600 * time.Second, 300},
	}
	for _, tc := range cases {
		if _, err := sbx.Exec(context.Background(), "bot-t", "", "echo ok", tc.in); err != nil {
			t.Fatalf("exec(%v) failed: %v", tc.in, err)
		}
	}
	if len(recordedTimeouts) != len(cases) {
		t.Fatalf("expected %d timeouts, got %d", len(cases), len(recordedTimeouts))
	}
	for i, tc := range cases {
		if recordedTimeouts[i] != tc.want {
			t.Fatalf("case %v: expected timeout_sec=%d, got %d", tc.in, tc.want, recordedTimeouts[i])
		}
	}
}

func TestSBXWriteFileLargeChunkedAvoidsArgMax(t *testing.T) {
	var mu sync.Mutex
	var cmds []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sbx-write-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes/sbx-write-1/exec":
			var body struct {
				Cmd []string `json:"cmd"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Cmd) >= 3 {
				mu.Lock()
				cmds = append(cmds, body.Cmd[2])
				mu.Unlock()
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"type":"exit","code":0}` + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sbx := NewSBX(srv.URL, "sbx_test_key", "")
	payload := strings.Repeat("0123456789abcdef", 8000)
	if err := sbx.WriteFile("bot-w", "", "big/file.txt", payload); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if len(cmds) < 4 {
		t.Fatalf("expected chunked write (>=4 exec calls), got %d", len(cmds))
	}
	var assembled strings.Builder
	for i, cmd := range cmds {
		if len(cmd) > 64*1024 {
			t.Fatalf("exec cmd %d exceeded safe argv limit: len=%d", i, len(cmd))
		}
		if i < len(cmds)-1 {
			marker := "printf %s '"
			start := strings.Index(cmd, marker)
			if start < 0 {
				t.Fatalf("expected printf chunk in cmd %d: %q", i, cmd)
			}
			rest := cmd[start+len(marker):]
			end := strings.Index(rest, "'")
			if end < 0 {
				t.Fatalf("unterminated chunk quote in cmd %d", i)
			}
			assembled.WriteString(rest[:end])
		} else {
			if !strings.Contains(cmd, "base64 -d <") || !strings.Contains(cmd, "mv -f") {
				t.Fatalf("expected final atomic decode+mv cmd, got %q", cmd)
			}
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(assembled.String())
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	if string(decoded) != payload {
		t.Fatalf("decoded payload mismatch: got %d bytes, want %d bytes", len(decoded), len(payload))
	}
}

func TestSBXExecDetachedAndGenerationTracking(t *testing.T) {
	var mu sync.Mutex
	createCount := 0
	execCount := 0
	var lastDetach bool
	var lastCmd string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			mu.Lock()
			createCount++
			id := fmt.Sprintf("sbx-det-%d", createCount)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/exec"):
			mu.Lock()
			execCount++
			n := execCount
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("gone"))
				return
			}
			var body struct {
				Cmd    []string `json:"cmd"`
				Detach bool     `json:"detach"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			lastDetach = body.Detach
			if len(body.Cmd) >= 3 {
				lastCmd = body.Cmd[2]
			}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "exec-bg-99"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sbx := NewSBX(srv.URL, "sbx_test_key", "")
	if g := sbx.SandboxGeneration("bot-det"); g != 0 {
		t.Fatalf("expected initial gen 0, got %d", g)
	}
	execID, err := sbx.ExecDetached(context.Background(), "bot-det", "npm run dev")
	if err != nil {
		t.Fatalf("ExecDetached failed: %v", err)
	}
	if execID != "exec-bg-99" {
		t.Fatalf("expected exec-bg-99, got %q", execID)
	}
	if !lastDetach || !strings.Contains(lastCmd, "cd /workspace && npm run dev") {
		t.Fatalf("unexpected detached payload: detach=%v cmd=%q", lastDetach, lastCmd)
	}
	if g := sbx.SandboxGeneration("bot-det"); g < 2 {
		t.Fatalf("expected generation bumped after 404 recreate, got %d", g)
	}
}

func TestTruncateBytesPreservesHeadAndTail(t *testing.T) {
	in := strings.Repeat("H", 200) + strings.Repeat("M", 500) + "TAIL_ERROR_MARKER"
	out := truncateBytes(in, 100)
	if !strings.HasPrefix(out, strings.Repeat("H", 25)) {
		t.Fatalf("expected head preserved, got %q", out[:40])
	}
	if !strings.HasSuffix(out, "TAIL_ERROR_MARKER") {
		t.Fatalf("expected tail preserved, got %q", out[len(out)-40:])
	}
	if !strings.Contains(out, "truncated") {
		t.Fatalf("expected truncation marker in %q", out)
	}
}

func TestSBXLiveIntegration(t *testing.T) {
	if os.Getenv("CLANKR_TEST_SBX_LIVE") != "1" {
		t.Skip("set CLANKR_TEST_SBX_LIVE=1 to run live sbx microVM test")
	}
	sbx := NewSBX("", "", "")
	if sbx.APIKey == "" {
		t.Fatal("no SBX_API_KEY or saved sbx key found")
	}
	botID := fmt.Sprintf("livecheck-%d", time.Now().Unix())
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := sbx.Delete(ctx, botID); err != nil {
			t.Errorf("cleanup delete failed: %v", err)
		}
	}()

	start := time.Now()
	if err := sbx.WriteFile(botID, "", "hello.py", "print(6 * 7)\n"); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	bootAndWrite := time.Since(start)

	got, err := sbx.ReadFile(botID, "", "hello.py")
	if err != nil || strings.TrimSpace(got) != "print(6 * 7)" {
		t.Fatalf("read mismatch: %q err=%v", got, err)
	}

	execStart := time.Now()
	res, err := sbx.Exec(context.Background(), botID, "", "python3 /root/hello.py && uname -a && env", 30*time.Second)
	if err != nil {
		t.Fatalf("exec failed: %v", err)
	}
	execDur := time.Since(execStart)
	if res.ExitCode != 0 {
		t.Fatalf("non-zero exit %d: stderr=%s", res.ExitCode, res.Stderr)
	}
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "42" {
		t.Fatalf("expected first line 42, got %q", res.Stdout)
	}
	if strings.Contains(res.Stdout, "OPENROUTER_API_KEY") || strings.Contains(res.Stdout, "S3_SECRET_ACCESS_KEY") || strings.Contains(res.Stdout, "SBX_API_KEY") {
		t.Fatalf("host secret leaked into sandbox env")
	}
	t.Logf("sbx live ok: boot+write=%s exec=%s kernel=%s", bootAndWrite.Round(time.Millisecond), execDur.Round(time.Millisecond), lines[1])
}
