package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
)

func seedConfigRemote(t *testing.T, root, relPath string, commits []map[string]string) {
	t.Helper()
	bare := filepath.Join(root, relPath)
	seed := t.TempDir()
	mustGit := func(dir string, args ...string) {
		t.Helper()
		if out, stderr, err := runHostGit(context.Background(), dir, args...); err != nil {
			t.Fatalf("git %v: %v (%s %s)", args, err, out, stderr)
		}
	}
	mustGit("", "init", "--bare", "--initial-branch=main", bare)
	mustGit(seed, "init", "--initial-branch=main")
	mustGit(seed, "config", "user.name", "Seed User")
	mustGit(seed, "config", "user.email", "seed@example.test")
	for i, files := range commits {
		for name, content := range files {
			full := filepath.Join(seed, name)
			if content == "" {
				if err := os.Remove(full); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		mustGit(seed, "add", "-A")
		mustGit(seed, "commit", "-m", "commit "+string(rune('1'+i)))
	}
	mustGit(seed, "push", bare, "main")
}

func newHistoryServer(t *testing.T) *httptest.Server {
	t.Helper()
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "acct123")
	t.Setenv("CLOUDFLARE_API_TOKEN", "cf_master_token")

	root := t.TempDir()
	body := strings.Repeat("a line of rules\n", 20)
	dotfiles := []map[string]string{
		{"rules/first.md": body, "hooks/guard.sh": "exit 0\n", "skills/a/scripts/run.sh": "true\n"},
		{"rules/first.md": "", "rules/renamed.md": body + "one more\n"},
		{"tools/herdr-helper.sh": "true\n", "logo.bin": "a\x00b"},
	}
	seedConfigRemote(t, root, "git/private/dotfiles.git", dotfiles)
	seedConfigRemote(t, root, "octo/infra.git", []map[string]string{{"ansible.cfg": "[defaults]\n", "site.yml": "- hosts: all\n"}})
	upstream, _ := startGitHTTPBackendServer(t, root, "")

	cf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"id": "t", "plaintext": "short"}})
	}))
	t.Cleanup(cf.Close)

	srv := &Server{
		gitStoreOverride: &memGitStore{
			orgs: map[string]sqlcgen.GitOrg{},
			repos: map[string]sqlcgen.GitRepository{
				"artifacts:private/dotfiles": {Ref: "artifacts:private/dotfiles", Provider: "artifacts", Owner: "private", Name: "dotfiles", DefaultBranch: "main", CloneUrl: "https://acct123.artifacts.cloudflare.net/git/private/dotfiles.git"},
				"github:octo/infra":           {Ref: "github:octo/infra", Provider: "github", Owner: "octo", Name: "infra", DefaultBranch: "main"},
			},
		},
		artifactsGitBaseURL: upstream.URL,
		githubGitBaseURL:    upstream.URL,
		repoCacheRoot:       t.TempDir(),
		artifactsClientFactory: func(accountID string) *sandbox.ArtifactsClient {
			c := sandbox.NewArtifacts(accountID)
			c.BaseURL = cf.URL
			return c
		},
	}
	mux := http.NewServeMux()
	srv.NewHumaAPI(mux)
	mux.HandleFunc("/git/", srv.handleGitProxy)
	flockr := httptest.NewServer(cors(mux))
	t.Cleanup(flockr.Close)
	srv.localProxyBaseURL = flockr.URL
	return flockr
}

func getJSON(t *testing.T, url string, want int, into any) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		t.Fatalf("GET %s: status %d, want %d", url, res.StatusCode, want)
	}
	if into != nil {
		if err := json.NewDecoder(res.Body).Decode(into); err != nil {
			t.Fatal(err)
		}
	}
}

type commitList struct {
	Commits []RepoCommit `json:"commits"`
	HasMore bool         `json:"has_more"`
}

type commitDetail struct {
	Subject string           `json:"subject"`
	Files   []RepoCommitFile `json:"files"`
}

func TestRepoHistoryAndCommitDiff(t *testing.T) {
	flockr := newHistoryServer(t)
	for _, repo := range []string{"private/dotfiles", "octo/infra"} {
		var list commitList
		getJSON(t, flockr.URL+"/api/v1/repos/"+repo+"/commits", http.StatusOK, &list)
		if len(list.Commits) == 0 || list.Commits[0].Author != "Seed User" {
			t.Fatalf("%s: unexpected history %+v", repo, list)
		}
	}
	base := flockr.URL + "/api/v1/repos/private/dotfiles/commits"

	var page commitList
	getJSON(t, base+"?limit=2", http.StatusOK, &page)
	if len(page.Commits) != 2 || !page.HasMore || page.Commits[0].Subject != "commit 3" {
		t.Fatalf("unexpected first page %+v", page)
	}
	getJSON(t, base+"?limit=2&skip=2", http.StatusOK, &page)
	if len(page.Commits) != 1 || page.HasMore || page.Commits[0].Subject != "commit 1" {
		t.Fatalf("unexpected second page %+v", page)
	}

	var file commitList
	getJSON(t, base+"?path=rules/renamed.md", http.StatusOK, &file)
	if len(file.Commits) != 2 || file.Commits[0].Subject != "commit 2" {
		t.Fatalf("file history should follow the rename: %+v", file)
	}

	var detail commitDetail
	getJSON(t, base+"/"+file.Commits[0].SHA, http.StatusOK, &detail)
	if len(detail.Files) != 1 || detail.Files[0].OldPath != "rules/first.md" || detail.Files[0].Path != "rules/renamed.md" ||
		detail.Files[0].Additions != 1 || !strings.Contains(detail.Files[0].Patch, "+one more") {
		t.Fatalf("unexpected diff %+v", detail)
	}

	getJSON(t, base+"?limit=1", http.StatusOK, &page)
	getJSON(t, base+"/"+page.Commits[0].SHA, http.StatusOK, &detail)
	if len(detail.Files) != 2 || !detail.Files[0].Binary || detail.Files[0].Patch != "" || !strings.HasPrefix(detail.Files[1].Patch, "@@") {
		t.Fatalf("unexpected binary diff %+v", detail.Files)
	}

	getJSON(t, base+"/--output=x", http.StatusBadRequest, nil)
	getJSON(t, base+"/deadbeef", http.StatusNotFound, nil)
	getJSON(t, base+"?branch=--all", http.StatusNotFound, nil)
	getJSON(t, base+"?path=../x", http.StatusBadRequest, nil)
	getJSON(t, flockr.URL+"/api/v1/repos/nobody/nothing/commits", http.StatusNotFound, nil)
}

func TestAgentConfigLinksComeFromRepositoryFolders(t *testing.T) {
	flockr := newHistoryServer(t)
	t.Setenv(configReposSetting, "private/dotfiles, github:octo/infra, private/absent")

	var got struct {
		Repositories []AgentConfigRepo    `json:"repositories"`
		Sections     []AgentConfigSection `json:"sections"`
	}
	getJSON(t, flockr.URL+"/api/v1/agent-config", http.StatusOK, &got)
	if len(got.Repositories) != 2 || got.Repositories[0].Name != "dotfiles" || got.Repositories[0].Error != "" {
		t.Fatalf("unexpected repositories %+v", got.Repositories)
	}
	links := map[string]string{}
	for _, section := range got.Sections {
		var paths []string
		for _, l := range section.Links {
			paths = append(paths, l.Path)
		}
		links[section.ID] = strings.Join(paths, " ")
	}
	want := map[string]string{
		"rules": "rules", "subagents": "", "hooks": "hooks", "tools": "tools", "settings": "",
		"herdr": "tools/herdr-helper.sh", "server": "ansible.cfg site.yml",
	}
	for id, paths := range want {
		if links[id] != paths {
			t.Fatalf("section %s = %q, want %q", id, links[id], paths)
		}
	}
}

func TestRepoContentRefusesOtherWebOrigins(t *testing.T) {
	flockr := newHistoryServer(t)
	for _, path := range []string{"/api/v1/agent-config", "/api/v1/repos/private/dotfiles/file?path=rules/renamed.md", "/api/v1/repos/private/dotfiles/commits"} {
		req, _ := http.NewRequest(http.MethodGet, flockr.URL+path, nil)
		req.Header.Set("Origin", "https://elsewhere.example")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden || res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s: status %d", path, res.StatusCode)
		}
		req.Header.Set("Origin", flockr.URL)
		res, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s same origin: status %d", path, res.StatusCode)
		}
	}
}
