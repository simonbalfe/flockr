package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/simonbalfe/flockr/pkg/db"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type issueAPI struct {
	t    *testing.T
	pool *pgxpool.Pool
	srv  *Server
	mux  *http.ServeMux
}

func freshIssueDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("FLOCKR_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("FLOCKR_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "issues_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close()
	})
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = "/" + name
	return parsed.String()
}

func openIssueAPI(t *testing.T, dsn string) *issueAPI {
	t.Helper()
	pool, err := db.OpenAndMigrate(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	srv := &Server{PG: sqlcgen.New(pool), PGPool: pool}
	mux := http.NewServeMux()
	srv.NewHumaAPI(mux)
	return &issueAPI{t: t, pool: pool, srv: srv, mux: mux}
}

func (a *issueAPI) call(method, path, body string) (int, []byte) {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (a *issueAPI) project(key string) string {
	a.t.Helper()
	id := uuid.NewString()
	if _, err := a.srv.PG.CreateProject(context.Background(), sqlcgen.CreateProjectParams{ID: id, Key: key, Name: key}); err != nil {
		a.t.Fatal(err)
	}
	return id
}

func (a *issueAPI) write(method, path, body string) sqlcgen.WorkIssue {
	a.t.Helper()
	code, raw := a.call(method, path, body)
	if code != http.StatusOK {
		a.t.Fatalf("%s %s %s: status %d, %s", method, path, body, code, raw)
	}
	var issue sqlcgen.WorkIssue
	if err := json.Unmarshal(raw, &issue); err != nil {
		a.t.Fatal(err)
	}
	return issue
}

func (a *issueAPI) create(projectID, key, extra string) sqlcgen.WorkIssue {
	a.t.Helper()
	return a.write(http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project_id":%q,"key":%q,"title":%q%s}`, projectID, key, key, extra))
}

func (a *issueAPI) list(query string) map[string]sqlcgen.ListIssuesRow {
	a.t.Helper()
	code, raw := a.call(http.MethodGet, "/api/v1/issues"+query, "")
	if code != http.StatusOK {
		a.t.Fatalf("list %s: status %d, %s", query, code, raw)
	}
	var out struct {
		Issues []sqlcgen.ListIssuesRow `json:"issues"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		a.t.Fatal(err)
	}
	items := map[string]sqlcgen.ListIssuesRow{}
	for _, issue := range out.Issues {
		items[issue.Key] = issue
	}
	return items
}

func TestIssueFields(t *testing.T) {
	a := openIssueAPI(t, freshIssueDatabase(t))
	shop, other := a.project("SHOP"), a.project("OTHER")

	root := a.create(shop, "SHOP-1", `,"priority":"critical","kind":"bug","estimate_minutes":60`)
	child := a.create(shop, "SHOP-2", `,"parent":"SHOP-1","estimate_minutes":90`)
	grand := a.create(shop, "SHOP-3", `,"parent":"`+child.ID+`","estimate_minutes":210,"kind":"security","priority":"low"`)
	foreign := a.create(other, "OTHER-1", "")
	if root.Priority != "critical" || root.Kind != "bug" || *root.EstimateMinutes != 60 || root.ParentID != nil {
		t.Fatalf("root = %+v", root)
	}
	if child.Priority != "medium" || child.Kind != "feature" || *child.ParentID != root.ID || *grand.ParentID != child.ID {
		t.Fatalf("child = %+v grand = %+v", child, grand)
	}

	all := a.list("")
	if all["SHOP-1"].TotalEstimateMinutes != 360 || all["SHOP-2"].TotalEstimateMinutes != 300 || all["SHOP-3"].TotalEstimateMinutes != 210 || all["OTHER-1"].TotalEstimateMinutes != 0 {
		t.Fatalf("totals = %d %d %d", all["SHOP-1"].TotalEstimateMinutes, all["SHOP-2"].TotalEstimateMinutes, all["SHOP-3"].TotalEstimateMinutes)
	}
	for query, want := range map[string]string{
		"?priority=critical":          "SHOP-1",
		"?kind=security":              "SHOP-3",
		"?parent=SHOP-1":              "SHOP-2",
		"?parent=" + child.ID:         "SHOP-3",
		"?kind=bug&priority=critical": "SHOP-1",
	} {
		got := a.list(query)
		if _, ok := got[want]; !ok || len(got) != 1 {
			t.Fatalf("list %s = %v", query, got)
		}
	}
	if got := a.list("?parent=SHOP-1")["SHOP-2"].TotalEstimateMinutes; got != 300 {
		t.Fatalf("filtered total = %d", got)
	}

	updated := a.write(http.MethodPatch, "/api/v1/issues/SHOP-3", `{"priority":"high","kind":"performance","estimate_minutes":30,"parent":"`+root.ID+`"}`)
	if updated.Priority != "high" || updated.Kind != "performance" || *updated.EstimateMinutes != 30 || *updated.ParentID != root.ID || updated.State != "todo" {
		t.Fatalf("updated = %+v", updated)
	}
	kept := a.write(http.MethodPatch, "/api/v1/issues/"+grand.ID, `{"state":"done"}`)
	if kept.Priority != "high" || *kept.EstimateMinutes != 30 || *kept.ParentID != root.ID || kept.State != "done" {
		t.Fatalf("omitted fields changed: %+v", kept)
	}
	cleared := a.write(http.MethodPatch, "/api/v1/issues/SHOP-3", `{"estimate_minutes":null,"parent":null}`)
	if cleared.EstimateMinutes != nil || cleared.ParentID != nil {
		t.Fatalf("cleared = %+v", cleared)
	}
	a.write(http.MethodPatch, "/api/v1/issues/SHOP-3", `{"parent":"SHOP-2"}`)

	bad := []struct{ method, path, body, message string }{
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"priority":"normal"}`, "expected value to be one of"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"kind":"chore"}`, "expected value to be one of"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"estimate_minutes":0}`, "expected number >= 1"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"estimate_minutes":-5}`, "expected number >= 1"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"estimate_minutes":1.5}`, "expected integer"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"estimate_minutes":"2"}`, "expected integer"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"estimate_minutes":9999999999}`, "expected number <="},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"parent":""}`, "expected length >= 1"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"parent":"SHOP-404"}`, "not found"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"parent":"OTHER-1"}`, "same project"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"parent":"SHOP-1"}`, "its own parent"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"parent":"SHOP-2"}`, "loop"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{"parent":"SHOP-3"}`, "loop"},
		{http.MethodPatch, "/api/v1/issues/SHOP-1", `{}`, "nothing to update"},
		{http.MethodPost, "/api/v1/issues", `{"project_id":"` + shop + `","key":"SHOP-9","title":"x","priority":"urgent"}`, "expected value to be one of"},
		{http.MethodPost, "/api/v1/issues", `{"project_id":"` + shop + `","key":"SHOP-9","title":"x","kind":"task"}`, "expected value to be one of"},
		{http.MethodPost, "/api/v1/issues", `{"project_id":"` + shop + `","key":"SHOP-9","title":"x","estimate_minutes":0}`, "expected number >= 1"},
		{http.MethodPost, "/api/v1/issues", `{"project_id":"` + shop + `","key":"SHOP-9","title":"x","parent":"` + foreign.ID + `"}`, "same project"},
		{http.MethodPost, "/api/v1/issues", `{"project_id":"` + shop + `","key":"SHOP-9","title":"x","parent":"SHOP-9"}`, "not found"},
		{http.MethodGet, "/api/v1/issues?priority=urgent", "", "expected value to be one of"},
		{http.MethodGet, "/api/v1/issues?kind=chore", "", "expected value to be one of"},
		{http.MethodGet, "/api/v1/issues?parent=SHOP-404", "", "not found"},
	}
	for _, c := range bad {
		code, raw := a.call(c.method, c.path, c.body)
		text := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(raw))
		if code < 400 || code >= 500 || !strings.Contains(text, c.message) {
			t.Errorf("%s %s %s: status %d, %s; want %q", c.method, c.path, c.body, code, raw, c.message)
		}
	}
	if after := a.list("")["SHOP-1"]; after.ParentID != nil || after.Priority != "critical" || *after.EstimateMinutes != 60 {
		t.Fatalf("refused writes changed the issue: %+v", after)
	}

	lines, truncated, err := a.srv.listIssues(context.Background(), issueFilter{Parent: "SHOP-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := formatIssueLines(lines, truncated), "SHOP-2 [todo] priority=medium kind=feature estimate_minutes=90 total_estimate_minutes=90 parent=SHOP-1 SHOP-2"; got != want {
		t.Fatalf("agent lines = %q, want %q", got, want)
	}

	if _, err := a.pool.Exec(context.Background(), "DELETE FROM work.issues WHERE id = $1", root.ID); err != nil {
		t.Fatal(err)
	}
	left := a.list("")
	if left["SHOP-2"].ParentID != nil || *left["SHOP-3"].ParentID != child.ID {
		t.Fatalf("after deleting parent: %+v", left)
	}
}

func (a *issueAPI) page(query string) ([]sqlcgen.ListIssuesRow, bool) {
	a.t.Helper()
	code, raw := a.call(http.MethodGet, "/api/v1/issues"+query, "")
	if code != http.StatusOK {
		a.t.Fatalf("list %s: status %d, %s", query, code, raw)
	}
	var out struct {
		Issues    []sqlcgen.ListIssuesRow `json:"issues"`
		Truncated bool                    `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		a.t.Fatal(err)
	}
	return out.Issues, out.Truncated
}

func TestIssueListFiltersBeforeLimitAndReportsTruncation(t *testing.T) {
	a := openIssueAPI(t, freshIssueDatabase(t))
	shop, other := a.project("SHOP"), a.project("OTHER")
	a.create(shop, "SHOP-1", "")
	a.create(shop, "SHOP-2", `,"parent":"SHOP-1"`)
	a.write(http.MethodPatch, "/api/v1/issues/SHOP-2", `{"state":"done"}`)
	if _, err := a.pool.Exec(context.Background(), "INSERT INTO work.issues (id, key, project_id, title, updated_at) SELECT gen_random_uuid(), 'OTHER-' || n, $1, 'filler', NOW() + interval '1 hour' FROM generate_series(1, 1000) n", other); err != nil {
		t.Fatal(err)
	}

	if items, truncated := a.page(""); len(items) != 1000 || !truncated {
		t.Fatalf("default list = %d, truncated %v", len(items), truncated)
	}
	if items, truncated := a.page("?limit=1002"); len(items) != 1002 || truncated {
		t.Fatalf("raised limit = %d, truncated %v", len(items), truncated)
	}
	for query, want := range map[string]int{
		"?project=SHOP":             2,
		"?project=" + shop:          2,
		"?project=shop&state=done":  1,
		"?state=done":               1,
		"?project=SHOP&limit=2":     2,
		"?project=SHOP&parent=none": 1,
	} {
		if items, truncated := a.page(query); len(items) != want || truncated {
			t.Fatalf("list %s = %d, truncated %v", query, len(items), truncated)
		}
	}
	child, truncated := a.page("?project=SHOP&state=done&limit=1")
	if len(child) != 1 || truncated || child[0].ParentKey == nil || *child[0].ParentKey != "SHOP-1" {
		t.Fatalf("child without its parent = %+v", child)
	}
	top, truncated := a.page("?parent=none&limit=5000")
	if len(top) != 1001 || truncated {
		t.Fatalf("top level = %d, truncated %v", len(top), truncated)
	}
	for _, issue := range top {
		if issue.ParentID != nil {
			t.Fatalf("parent=none returned a sub-issue: %+v", issue)
		}
	}
	for query, status := range map[string]int{"?project=NOPE": 400, "?state=open": 422, "?limit=0": 422, "?limit=10001": 422} {
		if code, raw := a.call(http.MethodGet, "/api/v1/issues"+query, ""); code != status {
			t.Fatalf("list %s: status %d, %s", query, code, raw)
		}
	}

	lines, truncated, err := a.srv.listIssues(context.Background(), issueFilter{Project: "SHOP", Parent: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if got := formatIssueLines(lines, truncated); got != "SHOP-1 [todo] priority=medium kind=feature SHOP-1" {
		t.Fatalf("agent top level = %q", got)
	}
	lines, truncated, err = a.srv.listIssues(context.Background(), issueFilter{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := formatIssueLines(lines, truncated); !strings.HasPrefix(got, "TRUNCATED: showing only the 1 ") {
		t.Fatalf("agent truncation = %q", got)
	}
}

func TestIssueParentLoopsRefusedUnderConcurrentWrites(t *testing.T) {
	a := openIssueAPI(t, freshIssueDatabase(t))
	shop := a.project("SHOP")
	for round := range 20 {
		keys := []string{fmt.Sprintf("SHOP-%d-a", round), fmt.Sprintf("SHOP-%d-b", round), fmt.Sprintf("SHOP-%d-c", round)}
		for _, key := range keys {
			a.create(shop, key, "")
		}
		var wg sync.WaitGroup
		codes := make([]int, len(keys))
		for i, key := range keys {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[i], _ = a.call(http.MethodPatch, "/api/v1/issues/"+key, fmt.Sprintf(`{"parent":%q}`, keys[(i+1)%len(keys)]))
			}()
		}
		wg.Wait()
		ok, refused := 0, 0
		for _, code := range codes {
			switch code {
			case http.StatusOK:
				ok++
			case http.StatusBadRequest:
				refused++
			}
		}
		if ok != 2 || refused != 1 {
			t.Fatalf("round %d: codes %v", round, codes)
		}
	}
}

func TestIssuesFromBeforeIssueFieldsKeepWorking(t *testing.T) {
	ctx := context.Background()
	dsn := freshIssueDatabase(t)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, os.DirFS("../../pkg/db/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 9); err != nil {
		t.Fatal(err)
	}
	projectID := uuid.NewString()
	if _, err := pool.Exec(ctx, "INSERT INTO work.projects (id, key, name) VALUES ($1, 'OLD', 'Old')", projectID); err != nil {
		t.Fatal(err)
	}
	old := [][3]string{{"chore", "normal", "tech_debt/medium"}, {"infra", "high", "tech_debt/high"}, {"task", "low", "tech_debt/low"}, {"mystery", "urgent", "tech_debt/medium"}, {"debt", "future", "tech_debt/low"}, {"infra", "future", "tech_debt/low"}, {"test", "medium", "tech_debt/medium"}, {"docs", "low", "tech_debt/low"}, {"decision", "low", "tech_debt/low"}, {"bug", "critical", "bug/critical"}, {"performance", "medium", "performance/medium"}}
	for i, row := range old {
		if _, err := pool.Exec(ctx, "INSERT INTO work.issues (id, key, project_id, title, kind, priority) VALUES ($1, $2, $3, 'old', $4, $5)", uuid.NewString(), fmt.Sprintf("OLD-%d", i), projectID, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}

	a := openIssueAPI(t, dsn)
	items := a.list("")
	for i, row := range old {
		issue := items[fmt.Sprintf("OLD-%d", i)]
		if got := issue.Kind + "/" + issue.Priority; got != row[2] || issue.EstimateMinutes != nil || issue.ParentID != nil || issue.TotalEstimateMinutes != 0 {
			t.Fatalf("migrated %v = %+v", row, issue)
		}
	}
	moved := a.write(http.MethodPatch, "/api/v1/issues/OLD-0", `{"state":"done"}`)
	if moved.State != "done" || moved.EstimateMinutes != nil || moved.ParentID != nil {
		t.Fatalf("old issue update = %+v", moved)
	}
	a.write(http.MethodPatch, "/api/v1/issues/OLD-1", `{"parent":"OLD-0","estimate_minutes":15}`)
	if got := a.list("")["OLD-0"].TotalEstimateMinutes; got != 15 {
		t.Fatalf("total = %d", got)
	}
}
