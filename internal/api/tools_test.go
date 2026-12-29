package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simonbalfe/flockr/internal/objvfs"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type memToolStore struct {
	mu       sync.Mutex
	tools    map[string]sqlcgen.CoreTool
	releases []sqlcgen.CoreToolRelease
	docs     map[string]string
	nextID   int64
}

func newMemToolStore() *memToolStore {
	return &memToolStore{
		tools: make(map[string]sqlcgen.CoreTool),
		docs:  make(map[string]string),
	}
}

func (m *memToolStore) ListTools(_ context.Context) ([]sqlcgen.CoreTool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]sqlcgen.CoreTool, 0, len(m.tools))
	for _, t := range m.tools {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memToolStore) GetTool(_ context.Context, name string) (sqlcgen.CoreTool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tools[name]
	if !ok {
		return sqlcgen.CoreTool{}, errToolNotFound
	}
	return t, nil
}

func (m *memToolStore) UpsertToolMetadata(_ context.Context, name string, patch ToolMetadataPatch) (sqlcgen.CoreTool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	t, ok := m.tools[name]
	if !ok {
		t = sqlcgen.CoreTool{Name: name, Kind: "binary", CreatedAt: now}
	}
	if patch.Summary != nil {
		t.Summary = *patch.Summary
	}
	if patch.AuthHint != nil {
		t.AuthHint = *patch.AuthHint
	}
	if patch.DocPath != nil {
		t.DocPath = *patch.DocPath
	}
	if patch.Kind != nil && *patch.Kind != "" {
		t.Kind = *patch.Kind
	}
	t.UpdatedAt = now
	m.tools[name] = t
	return t, nil
}

func (m *memToolStore) DeleteTool(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tools, name)
	kept := m.releases[:0]
	for _, rel := range m.releases {
		if rel.ToolName != name {
			kept = append(kept, rel)
		}
	}
	m.releases = kept
	return nil
}

func (m *memToolStore) ListLatestToolReleases(_ context.Context) ([]sqlcgen.CoreToolRelease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlcgen.CoreToolRelease
	for _, rel := range m.releases {
		if rel.IsLatest {
			out = append(out, rel)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ToolName != out[j].ToolName {
			return out[i].ToolName < out[j].ToolName
		}
		return out[i].Platform < out[j].Platform
	})
	return out, nil
}

func (m *memToolStore) ListToolReleases(_ context.Context, toolName string) ([]sqlcgen.CoreToolRelease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlcgen.CoreToolRelease
	for _, rel := range m.releases {
		if rel.ToolName == toolName {
			out = append(out, rel)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsLatest != out[j].IsLatest {
			return out[i].IsLatest
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *memToolStore) GetLatestToolRelease(_ context.Context, toolName, platform string) (sqlcgen.CoreToolRelease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.releases) - 1; i >= 0; i-- {
		rel := m.releases[i]
		if rel.ToolName == toolName && rel.Platform == platform && rel.IsLatest {
			return rel, nil
		}
	}
	return sqlcgen.CoreToolRelease{}, errReleaseNotFound
}

func (m *memToolStore) GetToolReleaseByVersion(_ context.Context, toolName, version, platform string) (sqlcgen.CoreToolRelease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rel := range m.releases {
		if rel.ToolName == toolName && rel.Version == version && rel.Platform == platform {
			return rel, nil
		}
	}
	return sqlcgen.CoreToolRelease{}, errReleaseNotFound
}

func (m *memToolStore) PublishRelease(_ context.Context, in PublishToolReleaseInput) (sqlcgen.CoreTool, sqlcgen.CoreToolRelease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	tool, ok := m.tools[in.Name]
	if !ok {
		kind := in.Kind
		if kind == "" {
			kind = "binary"
		}
		tool = sqlcgen.CoreTool{
			Name:      in.Name,
			Summary:   in.Summary,
			AuthHint:  in.AuthHint,
			DocPath:   in.DocPath,
			Kind:      kind,
			CreatedAt: now,
			UpdatedAt: now,
		}
	} else {
		if in.Summary != "" {
			tool.Summary = in.Summary
		}
		if in.AuthHint != "" {
			tool.AuthHint = in.AuthHint
		}
		if in.DocPath != "" {
			tool.DocPath = in.DocPath
		}
		if in.Kind != "" {
			tool.Kind = in.Kind
		}
		tool.UpdatedAt = now
	}
	m.tools[in.Name] = tool

	for i := range m.releases {
		if m.releases[i].ToolName == in.Name && m.releases[i].Platform == in.Platform {
			m.releases[i].IsLatest = false
		}
	}
	for i := range m.releases {
		if m.releases[i].ToolName == in.Name && m.releases[i].Version == in.Version && m.releases[i].Platform == in.Platform {
			m.releases[i].Sha256 = in.Sha256
			m.releases[i].SizeBytes = in.SizeBytes
			m.releases[i].R2Key = in.R2Key
			m.releases[i].IsLatest = true
			m.releases[i].PublishedAt = now
			return tool, m.releases[i], nil
		}
	}
	m.nextID++
	rel := sqlcgen.CoreToolRelease{
		ID:          m.nextID,
		ToolName:    in.Name,
		Version:     in.Version,
		Platform:    in.Platform,
		Sha256:      in.Sha256,
		SizeBytes:   in.SizeBytes,
		R2Key:       in.R2Key,
		IsLatest:    true,
		PublishedAt: now,
	}
	m.releases = append(m.releases, rel)
	return tool, rel, nil
}

func (m *memToolStore) GetDocBody(_ context.Context, path string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	body, ok := m.docs[path]
	return body, ok
}

func newTestToolsServer(t *testing.T) (*Server, *memToolStore, *objvfs.MemStore) {
	t.Helper()
	ts := newMemToolStore()
	blobs := objvfs.NewMemStore()
	srv := &Server{
		BlobStore: blobs,
		toolStore: ts,
		nowFn:     func() time.Time { return time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC) },
	}
	return srv, ts, blobs
}

func TestToolRegistryPublishListInfoDownloadAndBootstrap(t *testing.T) {
	t.Setenv("FLOCKR_RELEASES_TOKEN", "rel-secret-tok")
	srv, ts, blobs := newTestToolsServer(t)
	ts.docs["tools/herdr.md"] = "# herdr\nManage terminal panes."
	h := srv.Handler()

	binV1 := []byte("fake-macho-binary-v1")
	sumV1 := sha256.Sum256(binV1)
	hexV1 := hex.EncodeToString(sumV1[:])

	req := httptest.NewRequest(http.MethodPut, "/api/v1/tools/herdr/releases/0.1.0/darwin-arm64", bytes.NewReader(binV1))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d (%s)", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPut, "/api/v1/tools/herdr/releases/0.1.0/darwin-arm64", bytes.NewReader(binV1))
	req.Header.Set("Authorization", "Bearer wrong-tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", rec.Code)
	}

	req = httptest.NewRequest(
		http.MethodPut,
		"/api/v1/tools/herdr/releases/0.1.0/darwin-arm64?summary=Terminal+orchestrator&auth_hint=Run+herdr+init&doc_path=tools/herdr.md&kind=binary",
		bytes.NewReader(binV1),
	)
	req.Header.Set("Authorization", "Bearer rel-secret-tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on publish v1, got %d (%s)", rec.Code, rec.Body.String())
	}

	var pubResp struct {
		Tool    sqlcgen.CoreTool        `json:"tool"`
		Release sqlcgen.CoreToolRelease `json:"release"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pubResp); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}
	if pubResp.Release.Sha256 != hexV1 {
		t.Fatalf("expected sha256 %s, got %s", hexV1, pubResp.Release.Sha256)
	}
	if pubResp.Release.SizeBytes != int64(len(binV1)) {
		t.Fatalf("expected size %d, got %d", len(binV1), pubResp.Release.SizeBytes)
	}
	if pubResp.Release.R2Key != "releases/herdr/0.1.0/darwin-arm64" {
		t.Fatalf("unexpected r2_key: %s", pubResp.Release.R2Key)
	}

	stored, err := blobs.Get(context.Background(), "releases/herdr/0.1.0/darwin-arm64")
	if err != nil || !bytes.Equal(stored, binV1) {
		t.Fatalf("expected blob stored in R2, err=%v", err)
	}
	manifestRaw, err := blobs.Get(context.Background(), releasesManifestKey)
	if err != nil {
		t.Fatalf("expected manifest.json written to R2, err=%v", err)
	}
	if !strings.Contains(string(manifestRaw), `"herdr"`) || !strings.Contains(string(manifestRaw), hexV1) {
		t.Fatalf("unexpected manifest content: %s", string(manifestRaw))
	}

	binV2 := []byte("fake-macho-binary-v2-newer")
	sumV2 := sha256.Sum256(binV2)
	hexV2 := hex.EncodeToString(sumV2[:])
	req = httptest.NewRequest(http.MethodPut, "/api/v1/tools/herdr/releases/0.2.0/darwin-arm64", bytes.NewReader(binV2))
	req.Header.Set("Authorization", "Bearer rel-secret-tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on publish v2, got %d", rec.Code)
	}

	scriptBytes := []byte("#!/usr/bin/env bun\nconsole.log('flockr');\n")
	sumScript := sha256.Sum256(scriptBytes)
	hexScript := hex.EncodeToString(sumScript[:])
	req = httptest.NewRequest(
		http.MethodPut,
		"/api/v1/tools/flockr/releases/1.0.0/any?summary=Flockr+CLI&kind=script",
		bytes.NewReader(scriptBytes),
	)
	req.Header.Set("Authorization", "Bearer rel-secret-tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on publish script, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tools", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on list tools, got %d", rec.Code)
	}
	var listResp struct {
		Tools []ToolListEntry `json:"tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listResp.Tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(listResp.Tools))
	}
	if listResp.Tools[1].Name != "herdr" || len(listResp.Tools[1].LatestReleases) != 1 || listResp.Tools[1].LatestReleases[0].Version != "0.2.0" {
		t.Fatalf("expected herdr latest 0.2.0, got %+v", listResp.Tools[1])
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tools", nil)
	req.Header.Set("Authorization", "Bearer bad-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on GET with bad token, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tools/herdr", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on get tool, got %d", rec.Code)
	}
	var detail ToolDetailView
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode tool detail: %v", err)
	}
	if detail.Summary != "Terminal orchestrator" || detail.AuthHint != "Run herdr init" {
		t.Fatalf("metadata lost after v2 publish: %+v", detail)
	}
	if detail.DocContent != "# herdr\nManage terminal panes." {
		t.Fatalf("expected doc_content, got %q", detail.DocContent)
	}
	if len(detail.Releases) != 2 || !detail.Releases[0].IsLatest || detail.Releases[0].Version != "0.2.0" {
		t.Fatalf("unexpected releases list: %+v", detail.Releases)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tools/herdr/download/darwin-arm64", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on download latest, got %d", rec.Code)
	}
	if rec.Header().Get("X-Checksum-Sha256") != hexV2 || rec.Header().Get("X-Tool-Version") != "0.2.0" {
		t.Fatalf("unexpected download headers: sha=%s ver=%s", rec.Header().Get("X-Checksum-Sha256"), rec.Header().Get("X-Tool-Version"))
	}
	if !bytes.Equal(rec.Body.Bytes(), binV2) {
		t.Fatalf("downloaded body mismatch for v2")
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tools/herdr/download/darwin-arm64?version=0.1.0", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on download pinned v1, got %d", rec.Code)
	}
	if rec.Header().Get("X-Checksum-Sha256") != hexV1 || rec.Header().Get("X-Tool-Version") != "0.1.0" {
		t.Fatalf("unexpected pinned headers: sha=%s ver=%s", rec.Header().Get("X-Checksum-Sha256"), rec.Header().Get("X-Tool-Version"))
	}
	if !bytes.Equal(rec.Body.Bytes(), binV1) {
		t.Fatalf("downloaded body mismatch for v1")
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tools/flockr/download/linux-amd64", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on script fallback to any, got %d", rec.Code)
	}
	if rec.Header().Get("X-Checksum-Sha256") != hexScript || rec.Header().Get("X-Tool-Platform") != "any" {
		t.Fatalf("unexpected fallback headers: sha=%s plat=%s", rec.Header().Get("X-Checksum-Sha256"), rec.Header().Get("X-Tool-Platform"))
	}
	if !bytes.Equal(rec.Body.Bytes(), scriptBytes) {
		t.Fatalf("downloaded body mismatch for script")
	}

	req = httptest.NewRequest(http.MethodGet, "http://192.0.2.10:8788/api/v1/tools/bootstrap.sh", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on bootstrap.sh, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, "#!/bin/sh\n") {
		t.Fatalf("expected POSIX sh shebang, got %q", body[:min(len(body), 40)])
	}
	if !strings.Contains(body, "http://192.0.2.10:8788") || !strings.Contains(body, "flockr bin sync") {
		t.Fatalf("unexpected bootstrap.sh body: %s", body)
	}
}

func TestToolRegistryWriteFailsClosedWithoutTokenConfigured(t *testing.T) {
	t.Setenv("FLOCKR_RELEASES_TOKEN", "")
	srv, _, _ := newTestToolsServer(t)
	h := srv.Handler()

	req := httptest.NewRequest(http.MethodPut, "/api/v1/tools/demo/releases/1.0.0/any", strings.NewReader("payload"))
	req.Header.Set("Authorization", "Bearer anything")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when FLOCKR_RELEASES_TOKEN is unset, got %d", rec.Code)
	}
}

func TestToolRegistryMetadataUpdateDeleteAndCLI(t *testing.T) {
	t.Setenv("FLOCKR_RELEASES_TOKEN", "cli-test-token")
	srv, _, _ := newTestToolsServer(t)
	tsrv := httptest.NewServer(srv.Handler())
	defer tsrv.Close()

	resp, err := http.Get(tsrv.URL + "/api/v1/tools/bootstrap.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	bootstrapPath := filepath.Join(t.TempDir(), "bootstrap.sh")
	var bbuf bytes.Buffer
	_, _ = bbuf.ReadFrom(resp.Body)
	if err := os.WriteFile(bootstrapPath, bbuf.Bytes(), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", bootstrapPath).CombinedOutput(); err != nil {
		t.Fatalf("bootstrap.sh failed sh -n: %v (%s)", err, string(out))
	}

	bunPath, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun not in PATH")
	}

	cliPath := filepath.Join("..", "..", "cli", "flockr.ts")
	binDir := t.TempDir()
	srcBin := filepath.Join(t.TempDir(), "demo-tool")
	srcPayload := []byte("#!/bin/sh\necho hello-demo\n")
	if err := os.WriteFile(srcBin, srcPayload, 0o755); err != nil {
		t.Fatal(err)
	}

	runCLI := func(extraEnv []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bunPath, append([]string{cliPath, "--url", tsrv.URL}, args...)...)
		cmd.Env = append(os.Environ(), "FLOCKR_BIN_DIR="+binDir)
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cli %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}

	pubOut := runCLI(
		[]string{"FLOCKR_RELEASES_TOKEN=cli-test-token"},
		"bin", "publish", "demo", "1.0.0", srcBin,
		"--platform", "any",
		"--kind", "script",
		"--summary", "Demo tool",
		"--auth-hint", "Run demo login",
	)
	if !strings.Contains(pubOut, "published demo 1.0.0 (any)") {
		t.Fatalf("unexpected publish output: %s", pubOut)
	}

	listOut := runCLI(nil, "bin", "list")
	if !strings.Contains(listOut, "demo") || !strings.Contains(listOut, "not installed") {
		t.Fatalf("unexpected list output: %s", listOut)
	}

	infoOut := runCLI(nil, "bin", "info", "demo")
	if !strings.Contains(infoOut, "Run demo login") || !strings.Contains(infoOut, "1.0.0") {
		t.Fatalf("unexpected info output: %s", infoOut)
	}

	installOut := runCLI(nil, "bin", "install", "demo")
	if !strings.Contains(installOut, "installed demo 1.0.0") || !strings.Contains(installOut, "setup: Run demo login") {
		t.Fatalf("unexpected install output: %s", installOut)
	}
	installedBytes, err := os.ReadFile(filepath.Join(binDir, "demo"))
	if err != nil || !bytes.Equal(installedBytes, srcPayload) {
		t.Fatalf("installed binary mismatch: err=%v", err)
	}

	syncOut := runCLI(nil, "bin", "sync")
	if !strings.Contains(syncOut, "0 changed, 1 up-to-date") {
		t.Fatalf("expected up-to-date sync, got: %s", syncOut)
	}

	v2Payload := []byte("#!/bin/sh\necho hello-demo-v2\n")
	if err := os.WriteFile(srcBin, v2Payload, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = runCLI([]string{"FLOCKR_RELEASES_TOKEN=cli-test-token"}, "bin", "publish", "demo", "1.1.0", srcBin, "--platform", "any")

	syncOut2 := runCLI(nil, "bin", "sync")
	if !strings.Contains(syncOut2, "updated demo 1.1.0") || !strings.Contains(syncOut2, "1 changed, 0 up-to-date") {
		t.Fatalf("expected updated sync, got: %s", syncOut2)
	}
	installedBytes2, err := os.ReadFile(filepath.Join(binDir, "demo"))
	if err != nil || !bytes.Equal(installedBytes2, v2Payload) {
		t.Fatalf("synced v2 binary mismatch: err=%v", err)
	}

	patchReq, _ := http.NewRequest(http.MethodPut, tsrv.URL+"/api/v1/tools/demo", strings.NewReader(`{"summary":"Updated summary"}`))
	patchReq.Header.Set("Authorization", "Bearer cli-test-token")
	patchResp, err := http.DefaultClient.Do(patchReq)
	if err != nil || patchResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on metadata update, err=%v resp=%v", err, patchResp)
	}
	patchResp.Body.Close()

	delReq, _ := http.NewRequest(http.MethodDelete, tsrv.URL+"/api/v1/tools/demo", nil)
	delReq.Header.Set("Authorization", "Bearer cli-test-token")
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on delete tool, err=%v resp=%v", err, delResp)
	}
	delResp.Body.Close()

	getResp, err := http.Get(tsrv.URL + "/api/v1/tools/demo")
	if err != nil || getResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, err=%v resp=%v", err, getResp)
	}
	getResp.Body.Close()
}
