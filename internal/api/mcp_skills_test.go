package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/simonbalfe/flockr/pkg/db"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

func modernMCP(t *testing.T, base, query, method string, params map[string]any) (int, map[string]any) {
	t.Helper()
	req := modernMCPRequest(t, base+"/mcp"+query, method, params)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, out
}

func modernMCPRequest(t *testing.T, target, method string, params map[string]any) *http.Request {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    mcpModernVersion,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", mcpModernVersion)
	req.Header.Set("Mcp-Method", method)
	for _, key := range []string{"name", "uri"} {
		if v, ok := params[key].(string); ok {
			req.Header.Set("Mcp-Name", v)
		}
	}
	return req
}

func skillDoc(group, path, frontmatter, body string) sqlcgen.CoreDoc {
	if frontmatter != "" {
		body = "---\n" + frontmatter + "\n---\n\n" + body
	}
	return sqlcgen.CoreDoc{Path: path, GroupID: group, Storage: "postgres", Body: body}
}

func TestMCPSkillCatalogFollowsGroupsAndLimits(t *testing.T) {
	docs := []sqlcgen.CoreDoc{
		skillDoc("general-planning", "skills/work/spec/SKILL.md", "name: spec\ndescription: \"Plan: a change\"\ndate: 2026-12-28", "Read [grill](grill.md)."),
		skillDoc("general-planning", "skills/work/spec/grill.md", "", "Ask."),
		skillDoc("domain-acme", "skills/work/leads/SKILL.md", "name: leads\ndescription: Acme leads\ndisable-model-invocation: true", "x"),
		skillDoc("domain-acme", "skills/work/wrong/SKILL.md", "name: other\ndescription: Name differs", "x"),
		skillDoc("domain-acme", "skills/work/broken/SKILL.md", "name: broken\ndescription: bad: yaml", "x"),
	}
	cat := buildMCPSkillCatalog(docs, []sqlcgen.CoreSkillGroup{{ID: "general-planning", Name: "Planning"}, {ID: "domain-acme", Name: "Acme"}})
	names := func(list []mcpSkill) string {
		var out []string
		for _, sk := range list {
			out = append(out, sk.name)
		}
		return strings.Join(out, ",")
	}
	if got := names(cat.listed(mcpSkillFilter{})); got != "all-skills,leads,spec" {
		t.Fatal(got)
	}
	if got := names(cat.listed(mcpSkillFilter{groups: []string{"planning"}})); got != "all-skills,spec" {
		t.Fatal(got)
	}
	if got := names(cat.listed(mcpSkillFilter{exclude: map[string]bool{"spec": true}})); got != "all-skills,leads" {
		t.Fatal(got)
	}
	spec, err := cat.get("skill://work/spec/SKILL.md")
	if err != nil || spec.Meta[mcpSkillGroupKey] != "general-planning" || len(spec.Resources) != 2 || spec.Frontmatter["date"] != "2026-12-28" {
		t.Fatalf("%+v %v", spec, err)
	}
	if group := cat.files["skill://all-skills/groups/domain-acme.md"]; !strings.Contains(group, "skill://work/broken/SKILL.md") || !strings.Contains(group, "only when asked for by name") {
		t.Fatal(group)
	}

	var many []sqlcgen.CoreDoc
	for i := range 130 {
		fm := fmt.Sprintf("name: s%03d\ndescription: Skill %d", i, i)
		if i%2 == 0 {
			fm += "\ndisable-model-invocation: true"
		}
		many = append(many, skillDoc("big", fmt.Sprintf("skills/big/s%03d/SKILL.md", i), fm, "x"))
	}
	big := buildMCPSkillCatalog(many, []sqlcgen.CoreSkillGroup{{ID: "big", Name: "Big"}})
	if got := len(big.listed(mcpSkillFilter{})); got != 66 {
		t.Fatalf("listed %d", got)
	}
	if !strings.Contains(big.files["skill://all-skills/groups/big.md"], "s000") {
		t.Fatal("index lost a skill the listing left out")
	}
}

func TestMCPModernRequestChecks(t *testing.T) {
	srv := httptest.NewServer((&Server{}).Handler())
	defer srv.Close()
	status, out := modernMCP(t, srv.URL, "", "server/discover", nil)
	caps := out["result"].(map[string]any)["capabilities"].(map[string]any)
	if status != http.StatusOK || caps["extensions"].(map[string]any)[mcpSkillsExtension] == nil || caps["prompts"] == nil {
		t.Fatalf("%d %v", status, out)
	}
	send := func(edit func(*http.Request)) (int, float64) {
		req := modernMCPRequest(t, srv.URL+"/mcp", "skills/list", nil)
		edit(req)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var body struct {
			Error struct{ Code float64 } `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&body)
		return res.StatusCode, body.Error.Code
	}
	if status, code := send(func(r *http.Request) { r.Header.Set("Mcp-Method", "tools/list") }); status != 400 || code != mcpCodeHeaderMismatch {
		t.Fatal(status, code)
	}
	if status, _ := send(func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); status != http.StatusForbidden {
		t.Fatal(status)
	}
	if status, out := modernMCP(t, srv.URL, "", "completion/complete", nil); status != http.StatusNotFound {
		t.Fatal(status, out)
	}
}

func TestMCPSkillsLiveFromStore(t *testing.T) {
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
	tag := "t" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	save := func(path, group, body string) {
		if _, err := q.UpsertDoc(ctx, sqlcgen.UpsertDocParams{Path: path, GroupID: group, Storage: "postgres", MimeType: "text/markdown", Body: body, UpdatedBy: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _, _ = pool.Exec(ctx, "DELETE FROM core.docs WHERE path LIKE 'skills/'||$1||'/%'", tag) }()
	if _, err := q.UpsertSkillGroup(ctx, sqlcgen.UpsertSkillGroupParams{ID: tag, Name: tag}); err != nil {
		t.Fatal(err)
	}
	project, err := q.CreateProject(ctx, sqlcgen.CreateProjectParams{ID: uuid.NewString(), Key: strings.ToUpper(tag), Name: tag})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.BindProjectSkillGroup(ctx, sqlcgen.BindProjectSkillGroupParams{ProjectID: project.ID, GroupID: tag}); err != nil {
		t.Fatal(err)
	}
	save("skills/"+tag+"/open/SKILL.md", "global", "---\nname: open\ndescription: Open one\n---\nfirst")
	save("skills/"+tag+"/hidden/SKILL.md", tag, "---\nname: hidden\ndescription: Hidden one\n---\nsecret")

	srv := httptest.NewServer((&Server{PG: q, PGPool: pool}).Handler())
	defer srv.Close()
	open := map[string]any{"uri": "skill://" + tag + "/open/SKILL.md"}
	hidden := map[string]any{"uri": "skill://" + tag + "/hidden/SKILL.md"}
	for _, method := range []string{"skills/get", "resources/read"} {
		if _, out := modernMCP(t, srv.URL, "", method, hidden); out["error"] == nil {
			t.Fatalf("%s served a hidden skill: %v", method, out)
		}
		if _, out := modernMCP(t, srv.URL, "?project="+project.Key, method, hidden); out["error"] != nil {
			t.Fatalf("%s: %v", method, out)
		}
	}

	_, viaDocs := modernMCP(t, srv.URL, "", "tools/call", map[string]any{"name": "docs", "arguments": map[string]any{"path": "skill://all-skills/groups/global.md"}})
	if raw, _ := json.Marshal(viaDocs); !strings.Contains(string(raw), tag+"/open/SKILL.md") || strings.Contains(string(raw), tag+"/hidden") {
		t.Fatal(string(raw))
	}

	listen := modernMCPRequest(t, srv.URL+"/mcp", "subscriptions/listen", map[string]any{"notifications": map[string]any{"promptsListChanged": true, "resourcesListChanged": true}})
	listenCtx, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	stream, err := http.DefaultClient.Do(listen.WithContext(listenCtx))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	lines := bufio.NewScanner(stream.Body)
	next := func(want string) {
		for lines.Scan() {
			if strings.HasPrefix(lines.Text(), "data: ") {
				if !strings.Contains(lines.Text(), want) {
					t.Fatalf("want %s, got %s", want, lines.Text())
				}
				return
			}
		}
		t.Fatalf("stream ended before %s: %v", want, lines.Err())
	}
	next("notifications/subscriptions/acknowledged")

	save("skills/"+tag+"/open/SKILL.md", "global", "---\nname: open\ndescription: Open one\n---\nsecond")
	next("notifications/prompts/list_changed")
	next("notifications/resources/list_changed")
	_, prompted := modernMCP(t, srv.URL, "", "prompts/get", map[string]any{"name": "open", "arguments": map[string]any{"input": "do it now"}})
	if raw, _ := json.Marshal(prompted); !strings.Contains(string(raw), "second") || !strings.Contains(string(raw), "The user typed: do it now") || !strings.Contains(string(raw), "skill://"+tag+"/open/ ") {
		t.Fatal(string(raw))
	}
	_, read := modernMCP(t, srv.URL, "", "resources/read", open)
	text := read["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)["text"].(string)
	_, got := modernMCP(t, srv.URL, "", "skills/get", open)
	file := got["result"].(map[string]any)["skill"].(map[string]any)["resources"].([]any)[0].(map[string]any)
	sum := sha256.Sum256([]byte(text))
	if !strings.Contains(text, "second") || file["digest"] != "sha256:"+hex.EncodeToString(sum[:]) || int(file["size"].(float64)) != len(text) {
		t.Fatalf("%q %v", text, file)
	}
}

func TestMCPPromptsAndInstructions(t *testing.T) {
	docs := []sqlcgen.CoreDoc{
		skillDoc("general-engineering", "skills/engineering/refactoring/SKILL.md", "name: refactoring\ndescription: Improve code", "# Refactoring"),
		skillDoc("general-engineering", "skills/engineering/how/SKILL.md", "name: how\ndescription: Explain code\ndisable-model-invocation: true", "x"),
		skillDoc("general-engineering", "skills/engineering/background/SKILL.md", "name: background\ndescription: Model only\nuser-invocable: false", "x"),
		skillDoc("general-writing", "skills/writing/prose/SKILL.md", "name: prose\ndescription: Write well", "x"),
	}
	cat := buildMCPSkillCatalog(docs, []sqlcgen.CoreSkillGroup{{ID: "general-engineering", Name: "Engineering"}, {ID: "general-writing", Name: "Writing"}})
	filter := mcpSkillFilter{groups: []string{"engineering"}}
	var names []string
	for _, p := range cat.prompts(filter) {
		names = append(names, p["name"].(string))
	}
	if got := strings.Join(names, ","); got != "how,refactoring" {
		t.Fatal(got)
	}
	for _, name := range []string{"background", "prose", "missing"} {
		if _, err := cat.prompt(filter, json.RawMessage(`{"name":"`+name+`"}`)); err == nil || asMCPError(err).Code != mcpCodeInvalidParams {
			t.Fatal(name, err)
		}
	}
	got, err := cat.prompt(filter, json.RawMessage(`{"name":"refactoring"}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), "# Refactoring") || strings.Contains(string(raw), "description: Improve") || strings.Contains(string(raw), "The user typed") {
		t.Fatal(string(raw))
	}
	text := cat.instructions(filter)
	if !strings.Contains(text, "skill://engineering/<name>/SKILL.md") || !strings.Contains(text, "\nrefactoring: Improve code") || !strings.Contains(text, "\nbackground: Model only") || strings.Contains(text, "\nhow:") || strings.Contains(text, "prose") {
		t.Fatal(text)
	}

	for _, count := range []int{30, 1000} {
		var many []sqlcgen.CoreDoc
		for i := range count {
			many = append(many, skillDoc("big", fmt.Sprintf("skills/big/s%03d/SKILL.md", i), fmt.Sprintf("name: s%03d\ndescription: %s", i, strings.Repeat("é long ", 40)), "x"))
		}
		text := buildMCPSkillCatalog(many, []sqlcgen.CoreSkillGroup{{ID: "big", Name: "Big"}}).instructions(mcpSkillFilter{groups: []string{"big"}})
		if len(text) > mcpMaxInstructionsBytes || !strings.Contains(text, "\ns000") {
			t.Fatal(len(text), text)
		}
		if complete := strings.Contains(text, fmt.Sprintf("\ns%03d", count-1)); complete != (count == 30) || strings.Contains(text, "More in ") == complete {
			t.Fatal(count, text)
		}
	}
}
