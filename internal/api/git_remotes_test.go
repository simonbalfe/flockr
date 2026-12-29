package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
)

type memGitStore struct {
	orgs  map[string]sqlcgen.GitOrg
	repos map[string]sqlcgen.GitRepository
}

func (m *memGitStore) GetGitOrg(_ context.Context, owner string) (sqlcgen.GitOrg, error) {
	if o, ok := m.orgs[owner]; ok {
		return o, nil
	}
	return sqlcgen.GitOrg{}, errors.New("not found")
}

func (m *memGitStore) ListGitOrgs(_ context.Context) ([]sqlcgen.GitOrg, error) {
	out := make([]sqlcgen.GitOrg, 0, len(m.orgs))
	for _, o := range m.orgs {
		out = append(out, o)
	}
	return out, nil
}

func (m *memGitStore) GetRepositoryByRef(_ context.Context, ref string) (sqlcgen.GitRepository, error) {
	if r, ok := m.repos[ref]; ok {
		return r, nil
	}
	return sqlcgen.GitRepository{}, errors.New("not found")
}

func (m *memGitStore) GetRepositoryByOwnerName(_ context.Context, arg sqlcgen.GetRepositoryByOwnerNameParams) (sqlcgen.GitRepository, error) {
	for _, r := range m.repos {
		if strings.EqualFold(r.Owner, arg.Owner) && strings.EqualFold(r.Name, arg.Name) {
			return r, nil
		}
	}
	return sqlcgen.GitRepository{}, errors.New("not found")
}

func (m *memGitStore) ListRepositories(_ context.Context) ([]sqlcgen.GitRepository, error) {
	out := make([]sqlcgen.GitRepository, 0, len(m.repos))
	for _, r := range m.repos {
		out = append(out, r)
	}
	return out, nil
}

type localTestSandbox struct {
	root string
}

func (l *localTestSandbox) wsDir(botID string) string {
	dir := filepath.Join(l.root, sanitizeSlug(botID), "workspace")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

func copyTree(src, dst string) error {
	_ = os.RemoveAll(dst)
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}

func (l *localTestSandbox) CopyDirIn(_ context.Context, botID, localDir, remoteRelPath string) error {
	return copyTree(localDir, filepath.Join(l.wsDir(botID), remoteRelPath))
}

func (l *localTestSandbox) CopyDirOut(_ context.Context, botID, remoteRelPath, localDir string) error {
	return copyTree(filepath.Join(l.wsDir(botID), remoteRelPath), localDir)
}

func (l *localTestSandbox) Exec(ctx context.Context, botID, _ string, command string, _ time.Duration) (sandbox.ExecResult, error) {
	ws := l.wsDir(botID)
	rewritten := strings.ReplaceAll(command, "/workspace", ws)
	cmd := exec.CommandContext(ctx, "sh", "-lc", rewritten)
	cmd.Dir = ws
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			return sandbox.ExecResult{}, err
		}
	}
	return sandbox.ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exitCode}, nil
}

func (l *localTestSandbox) ReadFile(botID, _, relPath string) (string, error) {
	ws := l.wsDir(botID)
	p := strings.TrimPrefix(strings.TrimPrefix(relPath, "/workspace/"), "/")
	raw, err := os.ReadFile(filepath.Join(ws, p))
	return string(raw), err
}

func (l *localTestSandbox) WriteFile(botID, _, relPath, content string) error {
	ws := l.wsDir(botID)
	p := strings.TrimPrefix(strings.TrimPrefix(relPath, "/workspace/"), "/")
	full := filepath.Join(ws, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o644)
}

func (l *localTestSandbox) ListFiles(botID, _, relPath string) ([]string, error) {
	ws := l.wsDir(botID)
	start := filepath.Join(ws, strings.TrimPrefix(relPath, "/"))
	var out []string
	err := filepath.Walk(start, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || p == start {
			return nil
		}
		rel, _ := filepath.Rel(ws, p)
		out = append(out, rel)
		return nil
	})
	return out, err
}

func (l *localTestSandbox) Stop(string) error { return nil }
func (l *localTestSandbox) StopAll()          {}

func initBareGitRemote(t *testing.T, rootDir, relPath string) string {
	t.Helper()
	barePath := filepath.Join(rootDir, relPath)
	if err := os.MkdirAll(filepath.Dir(barePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, stderr, err := runHostGit(context.Background(), "", "init", "--bare", "--initial-branch=main", barePath); err != nil {
		t.Fatalf("git init --bare: %v (%s %s)", err, out, stderr)
	}
	if _, _, err := runHostGit(context.Background(), barePath, "config", "http.receivepack", "true"); err != nil {
		t.Fatalf("git config http.receivepack: %v", err)
	}

	seedDir := t.TempDir()
	mustGit := func(args ...string) {
		t.Helper()
		if out, stderr, err := runHostGit(context.Background(), seedDir, args...); err != nil {
			t.Fatalf("git %v failed: %v (%s %s)", args, err, out, stderr)
		}
	}
	mustGit("init", "--initial-branch=main")
	mustGit("config", "user.name", "Seed User")
	mustGit("config", "user.email", "seed@example.test")
	if err := os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("# Flockr Test Repo\nHello from main.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(seedDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedDir, "src", "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "initial commit")
	mustGit("remote", "add", "origin", barePath)
	mustGit("push", "-u", "origin", "main")

	mustGit("checkout", "-b", "feature/demo")
	if err := os.WriteFile(filepath.Join(seedDir, "src", "app.txt"), []byte("v2-feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "feature commit")
	mustGit("push", "-u", "origin", "feature/demo")

	return barePath
}

func startGitHTTPBackendServer(t *testing.T, projectRoot, expectedAuth string) (*httptest.Server, *[]string) {
	t.Helper()
	execPathRaw, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPathRaw)), "git-http-backend")
	var mu sync.Mutex
	var authSeen []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth := r.Header.Get("Authorization")
		mu.Lock()
		authSeen = append(authSeen, gotAuth)
		mu.Unlock()
		if expectedAuth != "" && gotAuth != expectedAuth {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h := &cgi.Handler{
			Path: backend,
			Env: []string{
				"GIT_PROJECT_ROOT=" + projectRoot,
				"GIT_HTTP_EXPORT_ALL=1",
				"REMOTE_USER=tester",
			},
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &authSeen
}

func TestParseRepoRefWithBranch(t *testing.T) {
	cases := []struct {
		in       string
		provider string
		owner    string
		repo     string
		branch   string
	}{
		{"artifacts:private/flockr@main", "artifacts", "private", "flockr", "main"},
		{"cf:private/flockr@feat/x", "artifacts", "private", "flockr", "feat/x"},
		{"github:simonbalfe/flockr", "github", "simonbalfe", "flockr", ""},
		{"git:team/app@dev", "git", "team", "app", "dev"},
		{"https://git.example.com/team/app.git@feat/v2", "git", "team", "app", "feat/v2"},
		{"https://user@git.example.com/team/app.git", "git", "team", "app", ""},
		{"https://acct123.artifacts.cloudflare.net/git/private/flockr.git@release", "artifacts", "private", "flockr", "release"},
	}
	for _, tc := range cases {
		spec := parseRepoRefSpec(tc.in)
		if spec.Provider != tc.provider || spec.Owner != tc.owner || spec.Repo != tc.repo || spec.Branch != tc.branch {
			t.Fatalf("parseRepoRefSpec(%q) = %+v, want provider=%q owner=%q repo=%q branch=%q",
				tc.in, spec, tc.provider, tc.owner, tc.repo, tc.branch)
		}
		owner, repo, branch := parseRepoRefWithBranch(tc.in)
		if owner != tc.owner || repo != tc.repo || branch != tc.branch {
			t.Fatalf("parseRepoRefWithBranch(%q) = (%q,%q,%q), want (%q,%q,%q)",
				tc.in, owner, repo, branch, tc.owner, tc.repo, tc.branch)
		}
	}
}

func TestGitProxyRoutingAllProviders(t *testing.T) {
	t.Setenv("GH_TEST_TOKEN", "ghp_secret_123")
	t.Setenv("GITLAB_TEST_TOKEN", "glpat_secret_456")
	t.Setenv("BASIC_USER_PASS", "alice:s3cr3t")
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "acct999")
	t.Setenv("CLOUDFLARE_API_TOKEN", "cf_api_tok")

	var gotGHAuth, gotGHPath string
	ghUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGHAuth = r.Header.Get("Authorization")
		gotGHPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "gh-ok")
	}))
	defer ghUpstream.Close()

	var gotArtAuth, gotArtPath, gotArtScope string
	artGitUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotArtAuth = r.Header.Get("Authorization")
		gotArtPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "art-ok")
	}))
	defer artGitUpstream.Close()

	cfAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Repo  string `json:"repo"`
			Scope string `json:"scope"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotArtScope = body.Scope
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result": map[string]any{
				"id":        "tok-1",
				"plaintext": "cf_short_lived_bearer",
				"scope":     body.Scope,
			},
		})
	}))
	defer cfAPI.Close()

	var gotGitAuth, gotGitPath string
	genericUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGitAuth = r.Header.Get("Authorization")
		gotGitPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "git-ok")
	}))
	defer genericUpstream.Close()

	gs := &memGitStore{
		orgs: map[string]sqlcgen.GitOrg{
			"octo":    {Owner: "octo", Provider: "github", SecretName: "GH_TEST_TOKEN"},
			"private": {Owner: "private", Provider: "artifacts"},
			"team":    {Owner: "team", Provider: "git", SecretName: "GITLAB_TEST_TOKEN", BaseUrl: genericUpstream.URL},
		},
		repos: map[string]sqlcgen.GitRepository{
			"git:solo/app": {
				Ref:        "git:solo/app",
				Provider:   "git",
				Owner:      "solo",
				Name:       "app",
				CloneUrl:   genericUpstream.URL + "/nested/solo/app.git",
				SecretName: "BASIC_USER_PASS",
			},
		},
	}

	srv := &Server{
		gitStoreOverride:    gs,
		githubGitBaseURL:    ghUpstream.URL,
		artifactsGitBaseURL: artGitUpstream.URL,
		artifactsClientFactory: func(accountID string) *sandbox.ArtifactsClient {
			c := sandbox.NewArtifacts(accountID)
			c.BaseURL = cfAPI.URL
			return c
		},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/git/octo/demo.git/info/refs?service=git-upload-pack", nil)
	req.Header.Set("Authorization", "Bearer leaked-client-token")
	srv.handleGitProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("github proxy status %d: %s", rec.Code, rec.Body.String())
	}
	wantGHAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghp_secret_123"))
	if gotGHAuth != wantGHAuth || gotGHPath != "/octo/demo.git/info/refs" {
		t.Fatalf("unexpected github proxy auth=%q path=%q", gotGHAuth, gotGHPath)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/git/_/artifacts/private/flockr.git/info/refs?service=git-upload-pack", nil)
	srv.handleGitProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("artifacts read proxy status %d: %s", rec.Code, rec.Body.String())
	}
	if gotArtAuth != "Bearer cf_short_lived_bearer" || gotArtScope != "read" || gotArtPath != "/git/private/flockr.git/info/refs" {
		t.Fatalf("unexpected artifacts read proxy auth=%q scope=%q path=%q", gotArtAuth, gotArtScope, gotArtPath)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/git/_/artifacts/private/flockr.git/git-receive-pack", nil)
	srv.handleGitProxy(rec, req)
	if rec.Code != http.StatusOK || gotArtScope != "write" {
		t.Fatalf("expected artifacts write scope, status=%d scope=%q", rec.Code, gotArtScope)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/git/team/service.git/info/refs?service=git-upload-pack", nil)
	srv.handleGitProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("generic git org proxy status %d: %s", rec.Code, rec.Body.String())
	}
	wantGitAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("oauth2:glpat_secret_456"))
	if gotGitAuth != wantGitAuth || gotGitPath != "/team/service.git/info/refs" {
		t.Fatalf("unexpected generic git org proxy auth=%q path=%q", gotGitAuth, gotGitPath)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/git/solo/app.git/info/refs?service=git-upload-pack", nil)
	srv.handleGitProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("standalone repo proxy status %d: %s", rec.Code, rec.Body.String())
	}
	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cr3t"))
	if gotGitAuth != wantBasic || gotGitPath != "/nested/solo/app.git/info/refs" {
		t.Fatalf("unexpected standalone repo proxy auth=%q path=%q", gotGitAuth, gotGitPath)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/git/unknown/repo.git/info/refs", nil)
	srv.handleGitProxy(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unregistered org, got %d", rec.Code)
	}
}

func TestSandboxCloneFetchPushAndBrowseGenericAndArtifactsRemotes(t *testing.T) {
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "acct123")
	t.Setenv("CLOUDFLARE_API_TOKEN", "cf_master_token")
	t.Setenv("FLOCKR_GIT_AUTHOR_EMAIL", "bot-ci@flockr.test")

	gitRoot := t.TempDir()
	bareArtPath := initBareGitRemote(t, gitRoot, filepath.Join("git", "private", "flockr.git"))
	upstreamGit, authSeen := startGitHTTPBackendServer(t, gitRoot, "Bearer cf_issued_secret_tok")

	cfAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result": map[string]any{
				"id":        "tok-art",
				"plaintext": "cf_issued_secret_tok",
				"scope":     "write",
			},
		})
	}))
	defer cfAPI.Close()

	gs := &memGitStore{
		orgs: map[string]sqlcgen.GitOrg{
			"private": {Owner: "private", Provider: "artifacts"},
		},
		repos: map[string]sqlcgen.GitRepository{
			"artifacts:private/flockr": {
				Ref:           "artifacts:private/flockr",
				Provider:      "artifacts",
				Owner:         "private",
				Name:          "flockr",
				DefaultBranch: "main",
				CloneUrl:      "https://acct123.artifacts.cloudflare.net/git/private/flockr.git",
			},
		},
	}

	sbx := &localTestSandbox{root: t.TempDir()}
	srv := &Server{
		gitStoreOverride:    gs,
		artifactsGitBaseURL: upstreamGit.URL,
		repoCacheRoot:       t.TempDir(),
		Sandbox:             sbx,
		artifactsClientFactory: func(accountID string) *sandbox.ArtifactsClient {
			c := sandbox.NewArtifacts(accountID)
			c.BaseURL = cfAPI.URL
			return c
		},
	}

	mux := http.NewServeMux()
	srv.NewHumaAPI(mux)
	mux.HandleFunc("/git/", srv.handleGitProxy)
	flockrHTTP := httptest.NewServer(mux)
	defer flockrHTTP.Close()
	srv.localProxyBaseURL = flockrHTTP.URL

	agent := sqlcgen.ActorsAgent{
		ID:                  "agent-art",
		Name:                "art-coder",
		RepoRef:             "artifacts:private/flockr",
		AllowedIntegrations: []byte(`["sandbox","docs","inbox","github"]`),
	}

	cloneOut, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:   "tc-clone",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "sandbox_clone_repo",
			Arguments: `{"ref":"artifacts:private/flockr"}`,
		},
	})
	if err != nil {
		t.Fatalf("sandbox_clone_repo failed: %v", err)
	}
	if !strings.Contains(cloneOut, "artifacts:private/flockr") {
		t.Fatalf("unexpected clone output: %s", cloneOut)
	}

	sbxKey := sandboxKeyForAgent(agent)
	gitCfg, err := sbx.ReadFile(sbxKey, "", "flockr/.git/config")
	if err != nil {
		t.Fatalf("read sandbox .git/config: %v", err)
	}
	if strings.Contains(gitCfg, "github.com") {
		t.Fatalf("sandbox origin was wrongly overwritten to github.com:\n%s", gitCfg)
	}
	if !strings.Contains(gitCfg, "https://acct123.artifacts.cloudflare.net/git/private/flockr.git") {
		t.Fatalf("expected artifacts origin URL in .git/config:\n%s", gitCfg)
	}
	if strings.Contains(gitCfg, "cf_issued_secret_tok") || strings.Contains(gitCfg, "cf_master_token") || strings.Contains(gitCfg, flockrHTTP.URL) {
		t.Fatalf("credentials or proxy URL leaked into sandbox .git/config:\n%s", gitCfg)
	}

	if err := sbx.WriteFile(sbxKey, "", "flockr/hello.txt", "from sandbox\n"); err != nil {
		t.Fatalf("write sandbox file: %v", err)
	}

	pushOut, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:   "tc-push",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "sandbox_push",
			Arguments: `{"branch":"feat/sandbox-push","commit_message":"add hello from sandbox"}`,
		},
	})
	if err != nil {
		t.Fatalf("sandbox_push failed: %v", err)
	}
	if !strings.Contains(pushOut, "pushed artifacts:private/flockr branch feat/sandbox-push") {
		t.Fatalf("unexpected push output: %s", pushOut)
	}

	showOut, stderr, err := runHostGit(context.Background(), bareArtPath, "show", "feat/sandbox-push:hello.txt")
	if err != nil || showOut != "from sandbox\n" {
		t.Fatalf("expected pushed file in bare upstream, got %q err=%v (%s)", showOut, err, stderr)
	}
	authorOut, _, err := runHostGit(context.Background(), bareArtPath, "log", "-1", "--format=%ae", "feat/sandbox-push")
	if err != nil || strings.TrimSpace(authorOut) != "bot-ci@flockr.test" {
		t.Fatalf("expected FLOCKR_GIT_AUTHOR_EMAIL bot-ci@flockr.test, got %q (err=%v)", authorOut, err)
	}

	_, err = srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:   "tc-pr-reject",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "sandbox_create_pr",
			Arguments: `{"branch":"feat/sandbox-push","title":"should reject"}`,
		},
	})
	if err == nil || !strings.Contains(err.Error(), "sandbox_push") {
		t.Fatalf("expected sandbox_create_pr on artifacts repo to instruct using sandbox_push, got %v", err)
	}

	fetchOut, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:   "tc-fetch",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "sandbox_fetch",
			Arguments: `{"branch":"feature/demo","checkout":true}`,
		},
	})
	if err != nil {
		t.Fatalf("sandbox_fetch failed: %v", err)
	}
	if !strings.Contains(fetchOut, "branch=feature/demo") {
		t.Fatalf("unexpected fetch output: %s", fetchOut)
	}
	fetchedApp, err := sbx.ReadFile(sbxKey, "", "flockr/src/app.txt")
	if err != nil || fetchedApp != "v2-feature\n" {
		t.Fatalf("expected feature/demo content after sandbox_fetch, got %q (err=%v)", fetchedApp, err)
	}

	resp, err := http.Get(flockrHTTP.URL + "/api/v1/repos/private/flockr/branches")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /branches failed (%d): %s", resp.StatusCode, string(raw))
	}
	var brPayload struct {
		DefaultBranch string   `json:"default_branch"`
		Branches      []string `json:"branches"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&brPayload); err != nil {
		t.Fatal(err)
	}
	if brPayload.DefaultBranch != "main" || !slices.Contains(brPayload.Branches, "feature/demo") || !slices.Contains(brPayload.Branches, "feat/sandbox-push") {
		t.Fatalf("unexpected branches response: %+v", brPayload)
	}

	srvNoSbx := &Server{
		gitStoreOverride:    gs,
		artifactsGitBaseURL: upstreamGit.URL,
		localProxyBaseURL:   flockrHTTP.URL,
		repoCacheRoot:       t.TempDir(),
		artifactsClientFactory: func(accountID string) *sandbox.ArtifactsClient {
			c := sandbox.NewArtifacts(accountID)
			c.BaseURL = cfAPI.URL
			return c
		},
	}
	muxNoSbx := http.NewServeMux()
	srvNoSbx.NewHumaAPI(muxNoSbx)
	browseSrv := httptest.NewServer(muxNoSbx)
	defer browseSrv.Close()

	treeResp, err := http.Get(browseSrv.URL + "/api/v1/repos/private/flockr/tree")
	if err != nil {
		t.Fatal(err)
	}
	defer treeResp.Body.Close()
	if treeResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(treeResp.Body)
		t.Fatalf("GET /tree failed (%d): %s", treeResp.StatusCode, string(raw))
	}
	var treePayload struct {
		Entries []RepoTreeEntry `json:"entries"`
	}
	if err := json.NewDecoder(treeResp.Body).Decode(&treePayload); err != nil {
		t.Fatal(err)
	}
	foundReadme := false
	for _, e := range treePayload.Entries {
		if e.Path == "README.md" && e.Type == "file" {
			foundReadme = true
		}
	}
	if !foundReadme {
		t.Fatalf("expected README.md in tree entries, got %+v", treePayload.Entries)
	}

	fileResp, err := http.Get(browseSrv.URL + "/api/v1/repos/private/flockr/file?path=src/app.txt&ref=feature/demo")
	if err != nil {
		t.Fatal(err)
	}
	defer fileResp.Body.Close()
	if fileResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(fileResp.Body)
		t.Fatalf("GET /file failed (%d): %s", fileResp.StatusCode, string(raw))
	}
	var filePayload struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(fileResp.Body).Decode(&filePayload); err != nil {
		t.Fatal(err)
	}
	if filePayload.Path != "src/app.txt" || filePayload.Content != "v2-feature\n" {
		t.Fatalf("unexpected file payload: %+v", filePayload)
	}

	travResp, err := http.Get(browseSrv.URL + "/api/v1/repos/private/flockr/file?path=../../etc/passwd")
	if err != nil {
		t.Fatal(err)
	}
	travResp.Body.Close()
	if travResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal, got %d", travResp.StatusCode)
	}

	if len(*authSeen) == 0 {
		t.Fatalf("expected upstream git server to receive authenticated proxy requests")
	}
}

func TestSandboxCreatePRGitHub(t *testing.T) {
	t.Setenv("GH_PR_TOKEN", "ghp_pr_secret")
	t.Setenv("FLOCKR_GIT_AUTHOR_EMAIL", "pr-bot@flockr.test")

	gitRoot := t.TempDir()
	barePath := initBareGitRemote(t, gitRoot, filepath.Join("octo", "demo.git"))
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghp_pr_secret"))
	ghGit, _ := startGitHTTPBackendServer(t, gitRoot, wantAuth)

	var prReqBody map[string]any
	var prAuth string
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&prReqBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":   42,
			"html_url": "https://github.com/octo/demo/pull/42",
		})
	}))
	defer ghAPI.Close()

	gs := &memGitStore{
		orgs: map[string]sqlcgen.GitOrg{
			"octo": {Owner: "octo", Provider: "github", SecretName: "GH_PR_TOKEN"},
		},
		repos: map[string]sqlcgen.GitRepository{},
	}
	sbx := &localTestSandbox{root: t.TempDir()}
	srv := &Server{
		gitStoreOverride: gs,
		githubGitBaseURL: ghGit.URL,
		githubAPIBase:    ghAPI.URL,
		Sandbox:          sbx,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/git/", srv.handleGitProxy)
	flockrHTTP := httptest.NewServer(mux)
	defer flockrHTTP.Close()
	srv.localProxyBaseURL = flockrHTTP.URL

	agent := sqlcgen.ActorsAgent{
		ID:                  "agent-gh",
		Name:                "gh-coder",
		RepoRef:             "github:octo/demo",
		AllowedIntegrations: []byte(`["sandbox","github"]`),
	}
	if _, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:       "tc-1",
		Type:     "function",
		Function: llm.ToolFunction{Name: "sandbox_clone_repo", Arguments: `{}`},
	}); err != nil {
		t.Fatalf("clone failed: %v", err)
	}
	if err := sbx.WriteFile(sandboxKeyForAgent(agent), "", "demo/fix.txt", "fixed\n"); err != nil {
		t.Fatal(err)
	}
	out, err := srv.execFlockrTool(context.Background(), agent, "t1", "r1", llm.ToolCall{
		ID:   "tc-2",
		Type: "function",
		Function: llm.ToolFunction{
			Name:      "sandbox_create_pr",
			Arguments: `{"branch":"fix/thing","title":"Fix thing","body":"Details"}`,
		},
	})
	if err != nil {
		t.Fatalf("sandbox_create_pr failed: %v", err)
	}
	if !strings.Contains(out, "#42") || prAuth != "Bearer ghp_pr_secret" || prReqBody["head"] != "fix/thing" {
		t.Fatalf("unexpected PR result out=%q auth=%q body=%+v", out, prAuth, prReqBody)
	}
	pushed, _, err := runHostGit(context.Background(), barePath, "show", "fix/thing:fix.txt")
	if err != nil || pushed != "fixed\n" {
		t.Fatalf("expected fix.txt in github bare remote, got %q (err=%v)", pushed, err)
	}
}
