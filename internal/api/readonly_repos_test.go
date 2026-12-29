package api

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
)

type recordingTransport struct{ sent []string }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := ""
	if req.Body != nil {
		raw, _ := io.ReadAll(req.Body)
		body = string(raw)
	}
	r.sent = append(r.sent, req.Method+" "+req.URL.String()+" "+body)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func setReadOnlyRepos(t *testing.T, repos ...readOnlyRepo) {
	t.Helper()
	before := readOnlyRepos
	readOnlyRepos = repos
	t.Cleanup(func() { readOnlyRepos = before })
}

func TestReadOnlyReposRefuseEveryWriteAndLeaveOthersAlone(t *testing.T) {
	const id = uint32(1234567890)
	setReadOnlyRepos(t, readOnlyRepo{Owner: "acme", Name: "open", ID: id, Review: "artifacts:private/review"})
	node := func(prefix string, repo uint32) string {
		raw := binary.BigEndian.AppendUint32([]byte{0x92, 0x00, 0xce}, repo)
		return prefix + "_" + base64.RawURLEncoding.EncodeToString(raw)
	}
	gql := func(query string, vars map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
		return string(raw)
	}
	mutation := `mutation($i: ID!) { createRef(input: {repositoryId: $i}) { clientMutationId } }`
	cases := []struct {
		method, url, body string
		refused           bool
	}{
		{"POST", "https://github.com/acme/open.git/git-receive-pack", "", true},
		{"GET", "https://github.com/Acme/Open.git/info/refs?service=git-receive-pack", "", true},
		{"GET", "https://github.com//acme/x/../open/info/refs?service=git-receive-pack", "", true},
		{"POST", "https://api.github.com/repos/acme/open/pulls", `{"draft":true}`, true},
		{"POST", "https://api.github.com/repos/acme/open/git/refs", "{}", true},
		{"PUT", "https://api.github.com/repos/ACME/open/contents/a.txt", "{}", true},
		{"POST", "https://api.github.com/repos/acme/open/forks", "", true},
		{"PATCH", "https://api.github.com/repositories/1234567890", "{}", true},
		{"POST", "https://api.github.com/graphql", gql(mutation, map[string]any{"i": node("R", id)}), true},
		{"POST", "https://api.github.com/graphql", gql(mutation, map[string]any{"i": node("PR", id)}), true},
		{"POST", "https://api.github.com/graphql", gql(`mutation { createCommitOnBranch(input: {branch: {repositoryNameWithOwner: "acme/OPEN"}}) { clientMutationId } }`, nil), true},

		{"GET", "https://github.com/acme/open.git/info/refs?service=git-upload-pack", "", false},
		{"POST", "https://github.com/acme/open.git/git-upload-pack", "", false},
		{"GET", "https://api.github.com/repos/acme/open/pulls", "", false},
		{"POST", "https://api.github.com/graphql", gql(`query { repository(owner: "acme", name: "open") { id } }`, nil), false},
		{"POST", "https://github.com/acme/other.git/git-receive-pack", "", false},
		{"POST", "https://github.com/acme/open-extra.git/git-receive-pack", "", false},
		{"POST", "https://api.github.com/repos/acme/other/pulls", "{}", false},
		{"POST", "https://api.github.com/graphql", gql(mutation, map[string]any{"i": node("R", id+1)}), false},
		{"POST", "https://slack.com/api/chat.postMessage", "acme/open mutation", false},
	}
	for _, c := range cases {
		upstream := &recordingTransport{}
		client := &http.Client{Transport: GuardReadOnlyRepos(upstream)}
		req, _ := http.NewRequest(c.method, c.url, strings.NewReader(c.body))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if c.refused != (resp.StatusCode == http.StatusForbidden) || c.refused != (len(upstream.sent) == 0) {
			t.Fatalf("%s %s: status %d, sent %v", c.method, c.url, resp.StatusCode, upstream.sent)
		}
		if !c.refused && !strings.HasSuffix(upstream.sent[0], c.body) {
			t.Fatalf("body changed: %s", upstream.sent[0])
		}
	}
}

func TestAgentPushToReadOnlyRepoGoesToPrivateReview(t *testing.T) {
	setReadOnlyRepos(t, readOnlyRepo{Owner: "acme", Name: "open", Review: "artifacts:private/review"})
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "acct123")
	t.Setenv("CLOUDFLARE_API_TOKEN", "cf_master_token")
	t.Setenv("GH_TEST_TOKEN", "gh")

	publicRoot, privateRoot := t.TempDir(), t.TempDir()
	publicPath := initBareGitRemote(t, publicRoot, filepath.Join("acme", "open.git"))
	privatePath := filepath.Join(privateRoot, "git", "private", "review.git")
	for _, args := range [][]string{{"init", "--bare", "--initial-branch=main", privatePath}, {"-C", privatePath, "config", "http.receivepack", "true"}} {
		if _, stderr, err := runHostGit(context.Background(), "", args...); err != nil {
			t.Fatal(stderr)
		}
	}
	publicGit, _ := startGitHTTPBackendServer(t, publicRoot, "")
	privateGit, _ := startGitHTTPBackendServer(t, privateRoot, "")
	cfAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"id": "t", "plaintext": "tok", "scope": "write"}})
	}))
	defer cfAPI.Close()

	srv := &Server{
		gitStoreOverride: &memGitStore{orgs: map[string]sqlcgen.GitOrg{
			"acme":    {Owner: "acme", Provider: "github", SecretName: "GH_TEST_TOKEN"},
			"private": {Owner: "private", Provider: "artifacts"},
		}},
		githubGitBaseURL:    publicGit.URL,
		artifactsGitBaseURL: privateGit.URL + "",
		Sandbox:             &localTestSandbox{root: t.TempDir()},
		artifactsClientFactory: func(accountID string) *sandbox.ArtifactsClient {
			c := sandbox.NewArtifacts(accountID)
			c.BaseURL = cfAPI.URL
			return c
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/git/", srv.handleGitProxy)
	host := httptest.NewServer(mux)
	defer host.Close()
	srv.localProxyBaseURL = host.URL

	ctx := context.Background()
	refs := func(dir string) string {
		out, _, _ := runHostGit(ctx, dir, "for-each-ref", "--format=%(refname:short) %(objectname)")
		return out
	}
	before := refs(publicPath)

	seed := filepath.Join(t.TempDir(), "seed")
	if _, stderr, err := runHostGit(ctx, "", "clone", publicPath, seed); err != nil {
		t.Fatal(stderr)
	}
	if out, stderr, err := runHostGit(ctx, seed, "push", host.URL+"/git/_/github/acme/open.git", "HEAD:refs/heads/direct"); err == nil {
		t.Fatalf("direct push through the proxy worked: %s %s", out, stderr)
	}

	agent := sqlcgen.ActorsAgent{ID: "a1", RepoRef: "github:acme/open"}
	key := sandboxKeyForAgent(agent)
	if _, err := srv.cloneRepoIntoSandbox(ctx, key, agent.RepoRef, "", "", ""); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(srv.Sandbox.(*localTestSandbox).wsDir(key), "open")
	if err := os.WriteFile(filepath.Join(work, "change.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := srv.pushRepoFromSandbox(ctx, key, agent.RepoRef, "", "", "main", "to main", true); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("push to main: %v", err)
	}
	dest, branch, _, _, err := srv.pushRepoFromSandbox(ctx, key, agent.RepoRef, "", "", "agent-change", "Add a change", false)
	if err != nil || dest.Provider != "artifacts" || dest.Repo != "review" || branch != "agent-change" {
		t.Fatalf("review push: %+v %s %v", dest, branch, err)
	}
	if after := refs(publicPath); after != before {
		t.Fatalf("public repo changed:\n%s\n%s", before, after)
	}
	if got := refs(privatePath); !strings.Contains(got, "agent-change ") || !strings.Contains(got, "main ") {
		t.Fatalf("private review repo: %s", got)
	}
	if out, _, _ := runHostGit(ctx, privatePath, "diff", "--name-only", "main", "agent-change"); strings.TrimSpace(out) != "change.txt" {
		t.Fatalf("review diff: %q", out)
	}
}
