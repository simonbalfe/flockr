package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSnapperReader(t *testing.T) {
	var lists, users atomic.Int32
	var usersDown atomic.Bool
	var delay atomic.Int64
	row := func(identifier, status string, extra map[string]any) map[string]any {
		out := map[string]any{"id": "id-" + identifier, "identifier": identifier, "title": "Fix · it", "description": "Steps", "status": status, "kind": "task", "parentId": nil, "assigneeId": nil, "dueDate": nil, "fields": map[string]any{}, "updatedAt": "2026-12-01T00:00:00.000Z", "archivedAt": nil}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	first := row("TSK-1", "todo", map[string]any{"assigneeId": "user_sam", "fields": map[string]any{"priority": "Critical", "system": "Acme"}})
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("secret body"))
			return
		}
		time.Sleep(time.Duration(delay.Load()))
		var out any
		switch {
		case r.URL.Path == "/api/ops/user.list":
			users.Add(1)
			if usersDown.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			out = map[string]any{"users": []any{map[string]any{"id": "user_kim", "name": "Kim", "email": "kim@example.com", "handle": "kim"}}, "former": []any{map[string]any{"id": "user_sam", "name": "Sam"}}, "agents": []any{map[string]any{"id": "agent_1", "userId": "user_kim", "name": "codex"}}}
		case r.URL.Path == "/api/ops/task.list" && in["cursor"] == nil:
			lists.Add(1)
			out = map[string]any{"summary": "", "tasks": []any{first}, "nextCursor": "page2"}
		case r.URL.Path == "/api/ops/task.list":
			blocked := func(identifier, kind, by string) map[string]any {
				return row(identifier, "in_progress", map[string]any{"assigneeAgentId": "agent_1", "blockKind": kind, "blockReason": "Which list?", "blockedBy": by, "blockedAt": "2026-12-03T00:00:00.000Z"})
			}
			out = map[string]any{"summary": "", "tasks": []any{
				row("TSK-2", "done", map[string]any{"assigneeId": "user_kim"}),
				row("TSK-7", "in_progress", map[string]any{"vettedBy": "user_kim", "reviewerId": "user_kim", "reviewAskedAt": "2026-12-04T00:00:00.000Z"}),
				row("TSK-8", "in_progress", map[string]any{"vettedBy": "user_kim", "reviewerId": "user_sam", "reviewAskedAt": "2026-12-04T00:00:00.000Z"}),
				row("TSK-9", "backlog", nil),
				blocked("TSK-3", "needs_input", "user_kim"),
				blocked("TSK-4", "edited", "user_kim"),
				blocked("TSK-5", "needs_input", "user_sam"),
				blocked("TSK-6", "needs_input", "user_kim"),
			}, "nextCursor": nil}
		case r.URL.Path == "/api/ops/me.get":
			out = map[string]any{"userId": "user_kim", "workspace": map[string]any{"slug": "acme"}}
		case r.URL.Path == "/api/ops/approval.list":
			approval := func(id, op, status, expires string, input map[string]any) map[string]any {
				return map[string]any{"id": id, "agentName": "codex", "op": op, "input": input, "summary": "Codex asks " + id, "detail": strings.Repeat("d", 5000), "status": status, "createdAt": "2026-12-02T00:00:00.000Z", "expiresAt": expires}
			}
			later := "2999-01-01T00:00:00.000Z"
			out = map[string]any{"summary": "", "approvals": []any{
				approval("apr_question", "approval.ask", "waiting", later, map[string]any{"task": "TSK-6", "action": "Pick a list", "options": []any{map[string]any{"label": "Trial", "says": "a"}, map[string]any{"label": "All", "says": "b"}}}),
				approval("apr_held", "task.archive", "waiting", later, map[string]any{"task": "tsk-1", "payload": "raw-input"}),
				approval("apr_answered", "task.archive", "used", later, map[string]any{}),
				approval("apr_expired", "task.archive", "waiting", "2026-01-01T00:00:00.000Z", map[string]any{}),
			}}
		case r.URL.Path == "/api/ops/task.get":
			out = map[string]any{"summary": "", "task": first, "children": []any{}, "docs": []any{}, "pulls": []any{map[string]any{"ref": "a/b#1", "url": "https://github.com/a/b/pull/1", "title": nil, "state": "open", "review": "waiting", "checks": "passing", "how": "named", "miss": nil, "readAt": nil}}}
		case r.URL.Path == "/api/ops/comment.list":
			out = map[string]any{"summary": "", "comments": []any{map[string]any{"id": "c1", "taskId": "id-TSK-1", "authorId": "user_sam", "author": "Sam", "body": "Done", "via": "cli", "createdAt": "2026-12-02T00:00:00.000Z", "editedAt": nil}}}
		default:
			t.Errorf("unexpected call %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer fake.Close()
	t.Setenv("SNAPPER_URL", fake.URL)

	get := func(s *Server, path string) (int, string) {
		mux := http.NewServeMux()
		s.NewHumaAPI(mux)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	check := func(code int, body string, wantCode int, wants ...string) {
		t.Helper()
		if code != wantCode {
			t.Fatalf("status %d, want %d: %s", code, wantCode, body)
		}
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Fatalf("missing %q in %s", want, body)
			}
		}
	}

	t.Setenv("SNAPPER_API_TOKEN", "")
	code, body := get(&Server{}, "/api/v1/snapper/tasks")
	check(code, body, 200, `"configured":false`, `"fetched_at":null`, `"tasks":[]`)
	code, body = get(&Server{}, "/api/v1/snapper/tasks/TSK-1")
	check(code, body, 404, "not set up")

	t.Setenv("SNAPPER_API_TOKEN", "bad")
	code, body = get(&Server{}, "/api/v1/snapper/tasks")
	check(code, body, 502, "refused the token")
	if strings.Contains(body, "secret body") || strings.Contains(body, "Bearer") {
		t.Fatalf("leaked upstream detail: %s", body)
	}

	t.Setenv("SNAPPER_API_TOKEN", "good")
	delay.Store(int64(50 * time.Millisecond))
	s := &Server{}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, body := get(s, "/api/v1/snapper/tasks?include_done=true"); code != 200 || !strings.Contains(body, "TSK-2") {
				t.Errorf("concurrent call: %d %s", code, body)
			}
		}()
	}
	wg.Wait()
	code, body = get(s, "/api/v1/snapper/tasks")
	check(code, body, 200, "TSK-1", `"assignee":"Sam"`, `"priority":"Critical"`, `"category":null`, `"url":"`+fake.URL+`/t/TSK-1"`)
	if strings.Contains(body, "TSK-2") || lists.Load() != 1 || users.Load() != 1 {
		t.Fatalf("lists=%d users=%d body=%s", lists.Load(), users.Load(), body)
	}
	code, body = get(s, "/api/v1/snapper/tasks/TSK-1")
	check(code, body, 200, `"description":"Steps"`, `"title":null`, `"checks":"passing"`, `"author":"Sam"`)

	code, body = get(s, "/api/v1/snapper/decisions")
	check(code, body, 200, `"configured":true`)
	var waiting SnapperDecisionsResponse
	if err := json.Unmarshal([]byte(body), &waiting.Body); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range waiting.Body.Decisions {
		got = append(got, d.Source+" "+d.Title+" "+d.URL[len(fake.URL):])
		if len([]rune(d.Context)) > snapperContextRunes+1 {
			t.Fatalf("context not cut: %d", len(d.Context))
		}
	}
	want := "Snapper 5 tasks need your check before an agent can start them /w/acme, Snapper TSK-6: Pick a list /w/acme/inbox?open=apr_question, Snapper TSK-1: Codex asks apr_held /w/acme/inbox?open=apr_held, Snapper TSK-3: Fix · it /w/acme/t/TSK-3, Snapper Review TSK-7: Fix · it /w/acme/t/TSK-7"
	if strings.Join(got, ", ") != want || lists.Load() != 1 || strings.Contains(body, "raw-input") {
		t.Fatalf("lists=%d got %v", lists.Load(), got)
	}
	check(code, body, 200, `"options":["Trial","All"]`, `"recommended":"Trial"`, `"asked_by":"codex"`)

	t.Setenv("SNAPPER_API_TOKEN", "")
	code, body = get(&Server{}, "/api/v1/snapper/decisions")
	check(code, body, 200, `"configured":false`, `"decisions":[]`)
	t.Setenv("SNAPPER_API_TOKEN", "bad")
	code, body = get(&Server{}, "/api/v1/snapper/decisions")
	check(code, body, 502, "refused the token")
	if strings.Contains(body, "secret body") || strings.Contains(body, "Bearer") {
		t.Fatalf("leaked upstream detail: %s", body)
	}
	t.Setenv("SNAPPER_API_TOKEN", "good")

	usersDown.Store(true)
	code, body = get(&Server{}, "/api/v1/snapper/tasks")
	check(code, body, 200, "TSK-1", `"assignee":null`)
	usersDown.Store(false)

	handler := (&Server{}).Handler()
	for _, path := range []string{"/api/v1/integrations", "/api/v1/integrations/detect", "/api/v1/integrations/x", "/api/v1/secrets/sync", "/api/v1/git/orgs", "/api/v1/repos", "/api/v1/pulls", "/api/v1/agents/a/messages", "/api/v1/threads/t/messages", "/api/v1/boards/b/posts", "/api/v1/issues", "/api/v1/decisions/d/resolve", "/api/v1/events", "/api/v1/shapes", "/git/_/github/a/b.git/git-receive-pack", "/api/v1/snapper/tasks", "/api/v1/snapper/decisions"} {
		for _, origin := range []string{"https://other.example", "null", "", "https://flockr.example.com", "wails://wails"} {
			req := httptest.NewRequest(http.MethodOptions, path, nil)
			req.Host = "flockr.example.com"
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			want := http.StatusNoContent
			if origin == "https://other.example" || origin == "null" {
				want = http.StatusForbidden
			}
			if rec.Code != want {
				t.Fatalf("%s from %q: status %d, want %d", path, origin, rec.Code, want)
			}
		}
	}

	delay.Store(int64(300 * time.Millisecond))
	code, body = get(&Server{snapperTimeout: 20 * time.Millisecond}, "/api/v1/snapper/tasks")
	check(code, body, 502, "did not answer in time")
	code, body = get(&Server{snapperTimeout: 20 * time.Millisecond}, "/api/v1/snapper/decisions")
	check(code, body, 502, "did not answer in time")
}
