package sandbox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestArtifactsRESTClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Fatalf("expected bearer token, got %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct123/artifacts/namespaces":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": []map[string]any{
					{"namespace": "playground", "repo_count": 2},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct123/artifacts/namespaces/playground/repos":
			cursor := r.URL.Query().Get("cursor")
			if cursor == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": true,
					"result": []map[string]any{
						{"name": "repo-a", "default_branch": "main", "remote": "https://acct123.artifacts.cloudflare.net/git/playground/repo-a.git"},
					},
					"result_info": map[string]any{
						"cursor":   "page-2",
						"per_page": 200,
						"count":    1,
					},
				})
				return
			}
			if cursor == "page-2" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": true,
					"result": []map[string]any{
						{"name": "repo-b", "default_branch": "main"},
					},
				})
				return
			}
			t.Fatalf("unexpected cursor %q", cursor)
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct123/artifacts/namespaces/playground/repos":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["name"] != "new-repo" {
				t.Fatalf("unexpected repo name %v", body["name"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": map[string]any{
					"name":           "new-repo",
					"default_branch": "main",
					"remote":         "https://acct123.artifacts.cloudflare.net/git/playground/new-repo.git",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct123/artifacts/namespaces/playground/tokens":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["repo"] != "repo-a" || body["scope"] != "read" || body["ttl"] != float64(3600) {
				t.Fatalf("unexpected token request body %#v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": map[string]any{
					"id":         "tok1",
					"plaintext":  "art_v2_test?expires=1760000000",
					"scope":      "read",
					"expires_at": "2026-12-26T20:00:00Z",
				},
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	c := &ArtifactsClient{
		AccountID:  "acct123",
		APIToken:   "test-token",
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	}

	ctx := context.Background()
	ns, err := c.ListNamespaces(ctx)
	if err != nil || len(ns) != 1 || ns[0].Namespace != "playground" || ns[0].RepoCount != 2 {
		t.Fatalf("ListNamespaces failed: %v %#v", err, ns)
	}

	repos, err := c.ListRepos(ctx, "playground")
	if err != nil || len(repos) != 2 {
		t.Fatalf("ListRepos failed: %v %#v", err, repos)
	}
	if repos[1].Remote != "https://acct123.artifacts.cloudflare.net/git/playground/repo-b.git" {
		t.Fatalf("expected fallback remote URL, got %q", repos[1].Remote)
	}

	created, err := c.CreateRepo(ctx, "playground", "new-repo")
	if err != nil || created.Name != "new-repo" || created.Namespace != "playground" {
		t.Fatalf("CreateRepo failed: %v %#v", err, created)
	}

	tok, err := c.IssueToken(ctx, "playground", "repo-a", "read", 3600)
	if err != nil || tok.Plaintext != "art_v2_test?expires=1760000000" {
		t.Fatalf("IssueToken failed: %v %#v", err, tok)
	}
}
