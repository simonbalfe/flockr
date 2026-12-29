package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const sbxWriteChunkBytes = 48 * 1024

var sbxWriteSeq atomic.Uint64

type Previewer interface {
	Preview(ctx context.Context, botID string, port int) (string, error)
}

type Detacher interface {
	ExecDetached(ctx context.Context, botID, command string) (string, error)
}

type SBXProvider struct {
	BaseURL    string
	APIKey     string
	Image      string
	TimeoutSec int
	MemMiB     int
	DiskGB     int
	HTTP       *http.Client

	mu        sync.Mutex
	sandboxes map[string]string
	gen       map[string]uint64
}

func ResolveSBXKey() string {
	if k := strings.TrimSpace(os.Getenv("SBX_API_KEY")); k != "" {
		return k
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	candidates := []string{
		filepath.Join(home, ".config", "sbx", "key"),
	}
	if runtime.GOOS == "darwin" {
		candidates = append([]string{filepath.Join(home, "Library", "Application Support", "sbx", "key")}, candidates...)
	}
	for _, p := range candidates {
		if raw, err := os.ReadFile(p); err == nil {
			if k := strings.TrimSpace(string(raw)); k != "" {
				return k
			}
		}
	}
	return ""
}

var defaultSBXURL string

func NewSBX(baseURL, apiKey, image string) *SBXProvider {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = strings.TrimSpace(os.Getenv("SBX_API_URL"))
	}
	if baseURL == "" {
		baseURL = defaultSBXURL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	if strings.TrimSpace(apiKey) == "" {
		apiKey = ResolveSBXKey()
	}
	memMiB, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("SBX_MEM_MIB")))
	diskGB, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("SBX_DISK_GB")))
	return &SBXProvider{
		BaseURL:    baseURL,
		APIKey:     apiKey,
		Image:      strings.TrimSpace(image),
		TimeoutSec: 600,
		MemMiB:     memMiB,
		DiskGB:     diskGB,
		HTTP:       &http.Client{Timeout: 6 * time.Minute},
		sandboxes:  make(map[string]string),
		gen:        make(map[string]uint64),
	}
}

func (s *SBXProvider) SandboxGeneration(botID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen[botID]
}

func (s *SBXProvider) sandboxName(botID string) string {
	return "clankr-" + safeID(botID)
}

func (s *SBXProvider) EnsureSandboxName(ctx context.Context, botID string) (string, error) {
	if _, err := s.ensureSandbox(ctx, botID); err != nil {
		return "", err
	}
	return s.sandboxName(botID), nil
}

func (s *SBXProvider) doJSON(ctx context.Context, method, path string, body any) (*http.Response, error) {
	if s.APIKey == "" {
		return nil, fmt.Errorf("SBX_API_KEY is not set and no saved sbx login key was found")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return s.HTTP.Do(req)
}

func (s *SBXProvider) ensureSandbox(ctx context.Context, botID string) (string, error) {
	s.mu.Lock()
	if id, ok := s.sandboxes[botID]; ok && id != "" {
		s.mu.Unlock()
		return id, nil
	}
	s.mu.Unlock()

	payload := map[string]any{
		"name":        s.sandboxName(botID),
		"timeout_sec": s.TimeoutSec,
	}
	if s.Image != "" {
		payload["image"] = s.Image
	}
	if s.MemMiB > 0 {
		payload["mem_mib"] = s.MemMiB
	}
	if s.DiskGB > 0 {
		payload["disk_gb"] = s.DiskGB
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := s.doJSON(ctx, http.MethodPost, "/v1/sandboxes", payload)
		if err != nil {
			return "", err
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
			var created struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &created); err != nil {
				return "", err
			}
			s.mu.Lock()
			if s.sandboxes == nil {
				s.sandboxes = make(map[string]string)
			}
			if s.gen == nil {
				s.gen = make(map[string]uint64)
			}
			if s.sandboxes[botID] != created.ID {
				s.gen[botID]++
			}
			s.sandboxes[botID] = created.ID
			s.mu.Unlock()
			return created.ID, nil
		}
		if strings.Contains(strings.ToLower(string(raw)), "limit") && s.pruneOldestStopped(ctx) {
			lastErr = fmt.Errorf("sbx %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
			continue
		}
		if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusServiceUnavailable {
			lastErr = fmt.Errorf("sbx %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
			time.Sleep(1500 * time.Millisecond)
			continue
		}
		return "", fmt.Errorf("sbx create failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return "", lastErr
}

func (s *SBXProvider) pruneOldestStopped(ctx context.Context) bool {
	cmd := exec.CommandContext(ctx, "sbx", "ls")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		name := fields[1]
		state := fields[len(fields)-1]
		if strings.HasPrefix(name, "clankr-") && state == "stopped" {
			if err := exec.CommandContext(ctx, "sbx", "rm", "-y", name).Run(); err == nil {
				return true
			}
		}
	}
	return false
}

func (s *SBXProvider) Exec(ctx context.Context, botID, _ string, command string, timeout time.Duration) (ExecResult, error) {
	if strings.TrimSpace(command) == "" {
		return ExecResult{}, fmt.Errorf("command is required")
	}
	timeout = normalizeExecTimeout(timeout)
	timeoutSec := int((timeout + time.Second - 1) / time.Second)
	if timeoutSec <= 0 {
		timeoutSec = int(DefaultExecTimeout.Seconds())
	}

	id, err := s.ensureSandbox(ctx, botID)
	if err != nil {
		return ExecResult{}, err
	}

	res, status, err := s.execOnce(ctx, id, command, timeoutSec)
	if err == nil {
		return res, nil
	}
	if status == http.StatusNotFound || status == http.StatusBadGateway {
		s.mu.Lock()
		delete(s.sandboxes, botID)
		if s.gen == nil {
			s.gen = make(map[string]uint64)
		}
		s.gen[botID]++
		s.mu.Unlock()
		id, err = s.ensureSandbox(ctx, botID)
		if err != nil {
			return ExecResult{}, err
		}
		res, _, err = s.execOnce(ctx, id, command, timeoutSec)
		return res, err
	}
	return ExecResult{}, err
}

func (s *SBXProvider) execOnce(ctx context.Context, sandboxID, command string, timeoutSec int) (ExecResult, int, error) {
	resp, err := s.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+sandboxID+"/exec", map[string]any{
		"cmd":         []string{"sh", "-lc", "mkdir -p /workspace && cd /workspace && " + command},
		"cwd":         "/root",
		"timeout_sec": timeoutSec,
	})
	if err != nil {
		return ExecResult{}, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		return ExecResult{}, resp.StatusCode, fmt.Errorf("sbx exec failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var stdout, stderr strings.Builder
	exitCode := 0
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Type   string `json:"type"`
			Data   string `json:"data"`
			Base64 bool   `json:"base64"`
			Code   int    `json:"code"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		chunk := ev.Data
		if ev.Base64 {
			if dec, err := base64.StdEncoding.DecodeString(ev.Data); err == nil {
				chunk = string(dec)
			}
		}
		switch ev.Type {
		case "stdout":
			stdout.WriteString(chunk)
		case "stderr":
			stderr.WriteString(chunk)
		case "error":
			stderr.WriteString(chunk)
			if exitCode == 0 {
				exitCode = 1
			}
		case "exit":
			exitCode = ev.Code
		}
	}
	return ExecResult{
		Stdout:   truncateBytes(stdout.String(), maxOutputBytes),
		Stderr:   truncateBytes(stderr.String(), maxOutputBytes),
		ExitCode: exitCode,
	}, resp.StatusCode, scanner.Err()
}

func quotePOSIX(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func sbxPath(relPath string) string {
	raw := strings.TrimSpace(relPath)
	if raw == "" || raw == "." || raw == "/" {
		return "/workspace"
	}
	if strings.HasPrefix(raw, "/workspace/") || raw == "/workspace" || strings.HasPrefix(raw, "/tmp/") || strings.HasPrefix(raw, "/root/") {
		return filepath.Clean(raw)
	}
	clean := strings.TrimPrefix(filepath.Clean("/"+raw), "/")
	clean = strings.TrimPrefix(clean, "workspace/")
	if clean == "workspace" || clean == "." || clean == "" {
		return "/workspace"
	}
	return "/workspace/" + clean
}

func (s *SBXProvider) ReadFile(botID, workdir, relPath string) (string, error) {
	res, err := s.Exec(context.Background(), botID, workdir, "cat "+quotePOSIX(sbxPath(relPath)), 15*time.Second)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("read %s: %s", relPath, strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

func (s *SBXProvider) WriteFile(botID, workdir, relPath, content string) error {
	full := sbxPath(relPath)
	dir := filepath.Dir(full)
	enc := base64.StdEncoding.EncodeToString([]byte(content))
	if len(enc) <= sbxWriteChunkBytes {
		cmd := fmt.Sprintf("mkdir -p %s && printf %%s %s | base64 -d > %s", quotePOSIX(dir), quotePOSIX(enc), quotePOSIX(full))
		res, err := s.Exec(context.Background(), botID, workdir, cmd, 30*time.Second)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("write %s: %s", relPath, strings.TrimSpace(res.Stderr))
		}
		return nil
	}
	seq := sbxWriteSeq.Add(1)
	ts := time.Now().UnixNano()
	tmpB64 := fmt.Sprintf("/tmp/.flockr-w-%d-%d.b64", ts, seq)
	tmpOut := fmt.Sprintf("%s.flockr-tmp-%d-%d", full, ts, seq)
	cleanup := func() {
		_, _ = s.Exec(context.Background(), botID, workdir, fmt.Sprintf("rm -f %s %s", quotePOSIX(tmpB64), quotePOSIX(tmpOut)), 15*time.Second)
	}
	for offset := 0; offset < len(enc); offset += sbxWriteChunkBytes {
		end := offset + sbxWriteChunkBytes
		if end > len(enc) {
			end = len(enc)
		}
		chunk := enc[offset:end]
		var cmd string
		if offset == 0 {
			cmd = fmt.Sprintf("mkdir -p %s && printf %%s %s > %s", quotePOSIX(dir), quotePOSIX(chunk), quotePOSIX(tmpB64))
		} else {
			cmd = fmt.Sprintf("printf %%s %s >> %s", quotePOSIX(chunk), quotePOSIX(tmpB64))
		}
		res, err := s.Exec(context.Background(), botID, workdir, cmd, 30*time.Second)
		if err != nil {
			cleanup()
			return err
		}
		if res.ExitCode != 0 {
			cleanup()
			return fmt.Errorf("write %s (chunk %d): %s", relPath, offset/sbxWriteChunkBytes, strings.TrimSpace(res.Stderr))
		}
	}
	decodeCmd := fmt.Sprintf("base64 -d < %s > %s && mv -f %s %s && rm -f %s", quotePOSIX(tmpB64), quotePOSIX(tmpOut), quotePOSIX(tmpOut), quotePOSIX(full), quotePOSIX(tmpB64))
	res, err := s.Exec(context.Background(), botID, workdir, decodeCmd, 30*time.Second)
	if err != nil {
		cleanup()
		return err
	}
	if res.ExitCode != 0 {
		cleanup()
		return fmt.Errorf("write %s (decode): %s", relPath, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (s *SBXProvider) ListFiles(botID, workdir, relPath string) ([]string, error) {
	target := sbxPath(relPath)
	res, err := s.Exec(context.Background(), botID, workdir, "find "+quotePOSIX(target)+" -maxdepth 3 -mindepth 1 | head -n 200", 15*time.Second)
	if err != nil {
		return nil, err
	}
	lines := []string{}
	for _, ln := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			lines = append(lines, strings.TrimPrefix(ln, "/workspace/"))
		}
	}
	return lines, nil
}

func (s *SBXProvider) ExecDetached(ctx context.Context, botID, command string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", fmt.Errorf("command is required")
	}
	id, err := s.ensureSandbox(ctx, botID)
	if err != nil {
		return "", err
	}
	execID, status, err := s.execDetachedOnce(ctx, id, command)
	if err == nil {
		return execID, nil
	}
	if status == http.StatusNotFound || status == http.StatusBadGateway {
		s.mu.Lock()
		delete(s.sandboxes, botID)
		if s.gen == nil {
			s.gen = make(map[string]uint64)
		}
		s.gen[botID]++
		s.mu.Unlock()
		id, err = s.ensureSandbox(ctx, botID)
		if err != nil {
			return "", err
		}
		execID, _, err = s.execDetachedOnce(ctx, id, command)
		return execID, err
	}
	return "", err
}

func (s *SBXProvider) execDetachedOnce(ctx context.Context, sandboxID, command string) (string, int, error) {
	resp, err := s.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+sandboxID+"/exec", map[string]any{
		"cmd":    []string{"sh", "-lc", "mkdir -p /workspace && cd /workspace && " + command},
		"cwd":    "/root",
		"detach": true,
	})
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", resp.StatusCode, fmt.Errorf("sbx detached exec failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err == nil && out.ID != "" {
		return out.ID, resp.StatusCode, nil
	}
	return strings.TrimSpace(string(raw)), resp.StatusCode, nil
}

func (s *SBXProvider) Preview(ctx context.Context, botID string, port int) (string, error) {
	id, err := s.ensureSandbox(ctx, botID)
	if err != nil {
		return "", err
	}
	resp, err := s.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+id+"/preview", map[string]any{"port": port})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("sbx preview failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out.URL, nil
}

func (s *SBXProvider) Stop(botID string) error {
	s.mu.Lock()
	id, ok := s.sandboxes[botID]
	delete(s.sandboxes, botID)
	if s.gen == nil {
		s.gen = make(map[string]uint64)
	}
	s.gen[botID]++
	s.mu.Unlock()
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := s.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+id+"/stop", nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (s *SBXProvider) Delete(ctx context.Context, botID string) error {
	s.mu.Lock()
	delete(s.sandboxes, botID)
	if s.gen == nil {
		s.gen = make(map[string]uint64)
	}
	s.gen[botID]++
	s.mu.Unlock()
	resp, err := s.doJSON(ctx, http.MethodDelete, "/v1/sandboxes/"+s.sandboxName(botID), nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (s *SBXProvider) StopAll() {
	s.mu.Lock()
	ids := make([]string, 0, len(s.sandboxes))
	if s.gen == nil {
		s.gen = make(map[string]uint64)
	}
	for k, id := range s.sandboxes {
		ids = append(ids, id)
		delete(s.sandboxes, k)
		s.gen[k]++
	}
	s.mu.Unlock()
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		resp, err := s.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+id+"/stop", nil)
		if err == nil {
			resp.Body.Close()
		}
		cancel()
	}
}
