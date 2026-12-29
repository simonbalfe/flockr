package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/docs"
)

func TestSkillsAreImmutable(t *testing.T) {
	dsn := os.Getenv("FLOCKR_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FLOCKR_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.OpenAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	q := sqlcgen.New(pool)
	name := "lock-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	dir := "skills/testing/" + name
	defer func() { _, _ = pool.Exec(ctx, "DELETE FROM core.docs WHERE path LIKE $1", dir+"%") }()

	s := &Server{PG: q, PGPool: pool}
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.Start()
	defer srv.Close()
	at, _ := url.Parse(srv.URL)
	t.Setenv("PORT", at.Port())
	t.Setenv("FLOCKR_MCP_TOKEN", "")
	t.Setenv("FLOCKR_PUBLISH_TOKEN", "")
	if _, err := pool.Exec(ctx, "DELETE FROM core.integrations WHERE name = 'flockr'"); err != nil {
		t.Fatal(err)
	}

	post := func(path string, headers map[string]string, body any) (int, string) {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	publish := func(token string, base int32, files map[string]string) (int, string) {
		return post("/api/v1/skills/publish", map[string]string{"Authorization": "Bearer " + token},
			map[string]any{"name": name, "category": "testing", "base_version": base, "files": files})
	}
	skill := "---\nname: " + name + "\ndescription: d\n---\nfirst\n"
	files := map[string]string{"SKILL.md": skill, "references/a.md": "side one\n"}

	if code, out := publish("", 0, files); code != http.StatusForbidden {
		t.Fatalf("publish with no server token: %d %s", code, out)
	}
	t.Setenv("FLOCKR_PUBLISH_TOKEN", "approve")
	if code, out := publish("wrong", 0, files); code != http.StatusForbidden {
		t.Fatalf("publish with a wrong token: %d %s", code, out)
	}
	if code, out := publish("approve", 0, files); code != http.StatusOK {
		t.Fatalf("publish new skill: %d %s", code, out)
	}

	refused := func(label, out string) {
		t.Helper()
		if !strings.Contains(out, "flockr skills fork "+name) {
			t.Fatalf("%s was not refused with the fork command: %s", label, out)
		}
	}
	for label, path := range map[string]string{
		"skill":        dir + "/SKILL.md",
		"side file":    dir + "/references/a.md",
		"new side":     dir + "/references/b.md",
		"slashes":      "//" + dir + "/SKILL.md",
		"other casing": "Skills/testing/" + name + "/SKILL.md",
	} {
		code, out := post("/api/v1/docs", nil, map[string]any{"path": path, "body": "overwritten"})
		if code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", label, code, out)
		}
		refused(label, out)
	}
	code, out := post("/api/v1/docs/revert", nil, map[string]any{"path": dir + "/SKILL.md", "version": 1})
	if code != http.StatusForbidden {
		t.Fatalf("revert: %d %s", code, out)
	}
	refused("revert", out)

	agent := sqlcgen.ActorsAgent{ID: uuid.NewString(), Name: "tester"}
	args, _ := json.Marshal(map[string]any{"path": dir + "/SKILL.md", "body": "overwritten"})
	_, err = s.execFlockrTool(ctx, agent, "", "", llm.ToolCall{Function: llm.ToolFunction{Name: "docs_write", Arguments: string(args)}})
	if !errors.Is(err, docs.ErrSkillLocked) {
		t.Fatalf("agent docs_write: %v", err)
	}

	tool := func(path string, input map[string]any) string {
		_, out := post("/mcp", nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": "call", "arguments": map[string]any{"calls": map[string]any{"path": path, "input": input}},
		}})
		return out
	}
	refused("connector write", tool("flockr.request", map[string]any{"method": "POST", "path": "/api/v1/docs", "body": map[string]any{"path": dir + "/SKILL.md", "body": "overwritten"}}))
	viaConnector := tool("flockr.request", map[string]any{"method": "POST", "path": "/api/v1/skills/publish", "body": map[string]any{"name": name}})
	if !strings.Contains(viaConnector, "cannot publish skills through connectors") {
		t.Fatalf("connector publish: %s", viaConnector)
	}

	tmp := t.TempDir()
	if err := os.WriteFile(tmp+"/SKILL.md", []byte("overwritten"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := docs.ImportDir(ctx, pool, tmp, dir, "global", "simon"); !errors.Is(err, docs.ErrSkillLocked) {
		t.Fatalf("import: %v", err)
	}

	files["references/a.md"] = "side two\n"
	if code, out := publish("approve", 1, files); code != http.StatusOK || !strings.Contains(out, `"version":2`) {
		t.Fatalf("side file publish must raise SKILL.md: %d %s", code, out)
	}
	if code, out := publish("approve", 1, files); code != http.StatusConflict {
		t.Fatalf("stale publish: %d %s", code, out)
	}
	if code, out := publish("approve", 2, map[string]string{"SKILL.md": skill}); code != http.StatusBadRequest {
		t.Fatalf("removal: %d %s", code, out)
	}
	first, err := q.FindDocRevision(ctx, sqlcgen.FindDocRevisionParams{Path: dir + "/SKILL.md", Version: 1})
	if err != nil || len(first) != 1 || first[0].Body != skill {
		t.Fatalf("v1 changed: %v %v", first, err)
	}
	side, err := q.FindDocRevision(ctx, sqlcgen.FindDocRevisionParams{Path: dir + "/references/a.md", Before: first[0].CreatedAt})
	if err != nil || len(side) != 1 || side[0].Body != "side one\n" {
		t.Fatalf("side file at v1: %v %v", side, err)
	}

	if _, err := q.UpsertDoc(ctx, sqlcgen.UpsertDocParams{Path: dir + "/references/a.md", GroupID: "global", Storage: "postgres", MimeType: "text/markdown", Body: "legacy\n", UpdatedBy: "old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.AppendDocRevision(ctx, sqlcgen.AppendDocRevisionParams{Path: dir + "/references/a.md", Version: 9, Body: "legacy\n", Author: "old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := docs.SettleSkillVersions(ctx, pool); err != nil {
		t.Fatal(err)
	}
	head, err := q.GetDoc(ctx, dir+"/SKILL.md")
	if err != nil || head.Version != 3 || head.Body != skill {
		t.Fatalf("settle: %+v %v", head, err)
	}
}
