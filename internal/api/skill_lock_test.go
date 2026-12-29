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
	defer func() {
		_, _ = pool.Exec(ctx, "DELETE FROM core.docs WHERE path LIKE $1 OR path LIKE $2", dir+"%", "suggestions/"+name+"/%")
	}()

	s := &Server{PG: q, PGPool: pool}
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.Start()
	defer srv.Close()
	at, _ := url.Parse(srv.URL)
	t.Setenv("PORT", at.Port())
	t.Setenv("FLOCKR_MCP_TOKEN", "")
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
	suggest := func(base int32, files map[string]string) (int, string, string) {
		code, out := post("/api/v1/skills/suggestions", nil, map[string]any{"name": name, "category": "testing", "base_version": base, "files": files})
		var res struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(out), &res)
		return code, out, res.Path
	}
	decide := func(verb, path string) (int, string) {
		return post("/api/v1/skills/suggestions/"+verb, nil, map[string]any{"path": path})
	}
	skill := "---\nname: " + name + "\ndescription: d\n---\nfirst\n"
	files := map[string]string{"SKILL.md": skill, "references/a.md": "side one\n"}

	code, out, fresh := suggest(0, files)
	if code != http.StatusOK {
		t.Fatalf("suggest a new skill: %d %s", code, out)
	}
	if _, err := q.GetDoc(ctx, dir+"/SKILL.md"); err == nil {
		t.Fatal("a suggestion published a new skill")
	}
	if code, out := post("/api/v1/docs", nil, map[string]any{"path": fresh, "body": "{}"}); code != http.StatusForbidden {
		t.Fatalf("a suggestion was overwritten by a doc write: %d %s", code, out)
	}
	if code, out := decide("approve", fresh); code != http.StatusOK || !strings.Contains(out, `"version":1`) {
		t.Fatalf("approve a new skill: %d %s", code, out)
	}
	if code, out := decide("approve", fresh); code != http.StatusBadRequest {
		t.Fatalf("approve twice: %d %s", code, out)
	}

	for _, verb := range []string{"approve", "decline"} {
		if code, out := post("/api/v1/skills/suggestions/"+verb, map[string]string{"Origin": "https://elsewhere.example"}, map[string]any{"path": fresh}); code != http.StatusForbidden {
			t.Fatalf("%s from another website: %d %s", verb, code, out)
		}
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
	code, out = post("/api/v1/docs/revert", nil, map[string]any{"path": dir + "/SKILL.md", "version": 1})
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

	del, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/docs?path="+url.QueryEscape(dir+"/SKILL.md"), nil)
	res, err := http.DefaultClient.Do(del)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if _, err := q.GetDoc(ctx, dir+"/SKILL.md"); err != nil || res.StatusCode < 400 {
		t.Fatalf("delete was not refused: %d %v", res.StatusCode, err)
	}

	tool := func(path string, input map[string]any) string {
		_, out := post("/mcp", nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": "call", "arguments": map[string]any{"calls": map[string]any{"path": path, "input": input}},
		}})
		return out
	}
	refused("connector write", tool("flockr.request", map[string]any{"method": "POST", "path": "/api/v1/docs", "body": map[string]any{"path": dir + "/SKILL.md", "body": "overwritten"}}))
	for _, verb := range []string{"approve", "decline"} {
		out := tool("flockr.request", map[string]any{"method": "POST", "path": "/api/v1/skills/suggestions/" + verb, "body": map[string]any{"path": fresh}})
		if !strings.Contains(out, "cannot approve or decline") {
			t.Fatalf("connector %s: %s", verb, out)
		}
	}

	tmp := t.TempDir()
	if err := os.WriteFile(tmp+"/SKILL.md", []byte("overwritten"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := docs.ImportDir(ctx, pool, tmp, dir, "global", "simon"); !errors.Is(err, docs.ErrSkillLocked) {
		t.Fatalf("import: %v", err)
	}

	files["references/a.md"] = "side two\n"
	_, _, kept := suggest(1, files)
	files["references/a.md"] = "side three\n"
	_, _, moved := suggest(1, files)
	_, _, dropped := suggest(1, files)
	if code, out := decide("decline", dropped); code != http.StatusOK || !strings.Contains(out, "declined") {
		t.Fatalf("decline: %d %s", code, out)
	}
	if code, out := decide("approve", dropped); code != http.StatusBadRequest {
		t.Fatalf("approve after decline: %d %s", code, out)
	}
	if code, out := decide("approve", kept); code != http.StatusOK || !strings.Contains(out, `"version":2`) {
		t.Fatalf("side file approval must raise SKILL.md: %d %s", code, out)
	}
	if code, out := decide("approve", moved); code != http.StatusConflict || !strings.Contains(out, "flockr skills fork "+name) {
		t.Fatalf("approve on a moved parent: %d %s", code, out)
	}
	if side, err := q.GetDoc(ctx, dir+"/references/a.md"); err != nil || side.Body != "side two\n" {
		t.Fatalf("a refused approval wrote: %v %q", err, side.Body)
	}
	if code, out, _ := suggest(1, files); code != http.StatusConflict {
		t.Fatalf("stale suggestion: %d %s", code, out)
	}
	if code, out, _ := suggest(2, map[string]string{"SKILL.md": skill}); code != http.StatusBadRequest {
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
