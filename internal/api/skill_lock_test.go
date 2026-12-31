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

func TestVersionedSkillWrites(t *testing.T) {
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
	tag := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	name := "ver-" + tag
	agentName := "agent-" + tag
	dir := "skills/testing/" + name
	agentDir := "skills/testing/" + agentName
	suggName := "sugg-" + tag
	suggDir := "skills/testing/" + suggName
	defer func() {
		_, _ = pool.Exec(ctx, "DELETE FROM core.docs WHERE path LIKE $1 OR path LIKE $2 OR path LIKE $3 OR path LIKE $4",
			dir+"%", agentDir+"%", suggDir+"%", "suggestions/"+suggName+"/%")
		_, _ = pool.Exec(ctx, "DELETE FROM core.skill_groups WHERE id = $1", "grp-"+tag)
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

	for label, badPath := range map[string]string{
		"too short":      "skills/bad.md",
		"empty seg":      "skills/testing//bad/SKILL.md",
		"trailing slash": "skills/testing/" + name + "/SKILL.md/",
		"dotdot":         "skills/testing/../SKILL.md",
		"wrong casing":   "Skills/testing/" + name + "/SKILL.md",
	} {
		code, out := post("/api/v1/docs", nil, map[string]any{"path": badPath, "body": "x"})
		if code != http.StatusBadRequest {
			t.Fatalf("%s (%s): want 400 got %d %s", label, badPath, code, out)
		}
	}

	customGroup := "grp-" + tag
	if _, err := q.UpsertSkillGroup(ctx, sqlcgen.UpsertSkillGroupParams{ID: customGroup, Name: "Test Group"}); err != nil {
		t.Fatal(err)
	}

	v1Body := "---\nname: " + name + "\ndescription: first\n---\nfirst\n"
	v2Body := "---\nname: " + name + "\ndescription: second\n---\nsecond\n"

	code, out := post("/api/v1/docs", nil, map[string]any{"path": dir + "/SKILL.md", "group_id": customGroup, "body": v1Body, "message": "Create skill"})
	if code != http.StatusOK || !strings.Contains(out, `"version":1`) {
		t.Fatalf("create skill v1: %d %s", code, out)
	}

	code, out = post("/api/v1/docs", nil, map[string]any{"path": "//" + dir + "/SKILL.md", "body": v2Body, "message": "Edit skill"})
	if code != http.StatusOK || !strings.Contains(out, `"version":2`) {
		t.Fatalf("update skill v2: %d %s", code, out)
	}

	code, out = post("/api/v1/docs", nil, map[string]any{"path": dir + "/references/extra.md", "body": "extra one\n"})
	if code != http.StatusOK || !strings.Contains(out, `"version":1`) {
		t.Fatalf("create side file: %d %s", code, out)
	}
	sideDoc, err := q.GetDoc(ctx, dir+"/references/extra.md")
	if err != nil || sideDoc.GroupID != customGroup {
		t.Fatalf("side file must inherit skill group_id %q: %+v %v", customGroup, sideDoc, err)
	}
	head, err := q.GetDoc(ctx, dir+"/SKILL.md")
	if err != nil || head.Version != 3 || head.Body != v2Body || head.GroupID != customGroup {
		t.Fatalf("side file write must bump SKILL.md to v3 preserving body and group_id: %+v %v", head, err)
	}

	code, out = post("/api/v1/docs/revert", nil, map[string]any{"path": dir + "/SKILL.md", "version": 1})
	if code != http.StatusOK || !strings.Contains(out, `"version":4`) {
		t.Fatalf("revert skill to v1 as v4: %d %s", code, out)
	}
	revs, err := q.ListDocRevisions(ctx, dir+"/SKILL.md")
	if err != nil || len(revs) != 4 {
		t.Fatalf("expected 4 revisions preserved: %d %v", len(revs), err)
	}
	head, err = q.GetDoc(ctx, dir+"/SKILL.md")
	if err != nil || head.Version != 4 || head.Body != v1Body {
		t.Fatalf("reverted head mismatch: %+v %v", head, err)
	}

	agent := sqlcgen.ActorsAgent{ID: uuid.NewString(), Name: "tester"}
	agentBody := "---\nname: " + agentName + "\ndescription: agent\n---\nfrom agent\n"
	args, _ := json.Marshal(map[string]any{"path": agentDir + "/SKILL.md", "body": agentBody, "message": "Agent create"})
	resText, err := s.execFlockrTool(ctx, agent, "", "", llm.ToolCall{Function: llm.ToolFunction{Name: "docs_write", Arguments: string(args)}})
	if err != nil || !strings.Contains(resText, "(v1)") {
		t.Fatalf("agent docs_write create v1: %q %v", resText, err)
	}
	agentEditArgs, _ := json.Marshal(map[string]any{"path": dir + "/SKILL.md", "body": v2Body, "message": "Agent edit"})
	resText, err = s.execFlockrTool(ctx, agent, "", "", llm.ToolCall{Function: llm.ToolFunction{Name: "docs_write", Arguments: string(agentEditArgs)}})
	if err != nil || !strings.Contains(resText, "(v5)") {
		t.Fatalf("agent docs_write edit v5: %q %v", resText, err)
	}
	head, err = q.GetDoc(ctx, dir+"/SKILL.md")
	if err != nil || head.GroupID != customGroup {
		t.Fatalf("agent docs_write must preserve group_id %q: %+v %v", customGroup, head, err)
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

	suggest := func(base int32, files map[string]string) (int, string, string) {
		code, out := post("/api/v1/skills/suggestions", nil, map[string]any{"name": suggName, "category": "testing", "base_version": base, "files": files})
		var parsed struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(out), &parsed)
		return code, out, parsed.Path
	}
	decide := func(verb, path string) (int, string) {
		return post("/api/v1/skills/suggestions/"+verb, nil, map[string]any{"path": path})
	}
	suggSkill := "---\nname: " + suggName + "\ndescription: d\n---\nfirst\n"
	files := map[string]string{"SKILL.md": suggSkill, "references/a.md": "side one\n"}
	code, out, fresh := suggest(0, files)
	if code != http.StatusOK {
		t.Fatalf("suggest a new skill: %d %s", code, out)
	}
	if _, err := q.GetDoc(ctx, suggDir+"/SKILL.md"); err == nil {
		t.Fatal("a suggestion published a new skill")
	}
	if code, out := post("/api/v1/docs", nil, map[string]any{"path": fresh, "body": "{}"}); code != http.StatusForbidden {
		t.Fatalf("a suggestion was overwritten by a doc write: %d %s", code, out)
	}
	if _, err := docs.Write(ctx, pool, sqlcgen.UpsertDocParams{Path: fresh, Body: "{}"}, "x"); !errors.Is(err, docs.ErrSkillLocked) {
		t.Fatalf("direct Write to suggestion: want ErrSkillLocked got %v", err)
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
		if code, out := post("/api/v1/skills/suggestions/"+verb, map[string]string{connectorViaHeader: "connector"}, map[string]any{"path": fresh}); code != http.StatusForbidden {
			t.Fatalf("%s via connector: %d %s", verb, code, out)
		}
	}
	tool := func(path string, input map[string]any) string {
		_, out := post("/mcp", nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": "call", "arguments": map[string]any{"calls": map[string]any{"path": path, "input": input}},
		}})
		return out
	}
	for _, verb := range []string{"approve", "decline"} {
		out := tool("flockr.request", map[string]any{"method": "POST", "path": "/api/v1/skills/suggestions/" + verb, "body": map[string]any{"path": fresh}})
		if !strings.Contains(out, "cannot approve or decline") {
			t.Fatalf("connector %s: %s", verb, out)
		}
	}
	files["references/a.md"] = "side two\n"
	_, _, dropped := suggest(1, files)
	if code, out := decide("decline", dropped); code != http.StatusOK || !strings.Contains(out, "declined") {
		t.Fatalf("decline: %d %s", code, out)
	}
}
