package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandleShapesTableAllowlist(t *testing.T) {
	srv := &Server{ElectricURL: "http://127.0.0.1:1"}
	h := srv.Handler()

	cases := []struct {
		name  string
		query string
	}{
		{name: "missing table", query: "?offset=-1"},
		{name: "secret table", query: "?table=core.credentials&offset=-1"},
		{name: "arbitrary table", query: "?table=pg_shadow&offset=-1"},
		{name: "sql injection attempt", query: "?table=actors.agents;DROP+TABLE+actors.agents&offset=-1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/shapes"+tc.query, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %s, got %d (%s)", tc.query, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHandleShapesMissingElectricURL(t *testing.T) {
	t.Setenv("ELECTRIC_URL", "")
	srv := &Server{}
	h := srv.Handler()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/shapes?table=actors.boards&offset=-1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when ELECTRIC_URL unset, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestHandleShapesProxyForwardingAndStreaming(t *testing.T) {
	var gotPath string
	var gotQuery map[string][]string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("electric-handle", "h-123")
		w.Header().Set("electric-offset", "0_0")
		w.Header().Set("electric-schema", `{"id":{"type":"uuid"}}`)
		w.Header().Set("electric-up-to-date", "")
		w.Header().Set("electric-cursor", "c-9")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, `[{"headers":{"operation":"insert"},"key":"k1","value":{"id":"1"}},`)
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, `{"headers":{"control":"up-to-date"}}]`)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	srv := &Server{
		ElectricURL:    upstream.URL,
		ElectricSecret: "top-secret",
	}
	frontend := httptest.NewServer(srv.Handler())
	defer frontend.Close()

	reqURL := frontend.URL + "/api/v1/shapes?table=actors.board_posts&offset=-1&handle=prev&live=true&cursor=c-1&where=board_id%3D%241&params[1]=b-1&secret=spoofed&evil=1"
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Origin", frontend.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET proxy failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d (%s)", resp.StatusCode, string(raw))
	}
	if gotPath != "/v1/shape" {
		t.Fatalf("expected upstream path /v1/shape, got %q", gotPath)
	}
	if gotQuery["table"][0] != "actors.board_posts" {
		t.Fatalf("unexpected table param: %v", gotQuery["table"])
	}
	if gotQuery["offset"][0] != "-1" || gotQuery["handle"][0] != "prev" || gotQuery["live"][0] != "true" || gotQuery["cursor"][0] != "c-1" {
		t.Fatalf("missing forwarded protocol params: %v", gotQuery)
	}
	if gotQuery["where"][0] != "board_id=$1" || gotQuery["params[1]"][0] != "b-1" {
		t.Fatalf("missing forwarded where/params: %v", gotQuery)
	}
	if gotQuery["secret"][0] != "top-secret" {
		t.Fatalf("expected server secret override, got %v", gotQuery["secret"])
	}
	if _, exists := gotQuery["evil"]; exists {
		t.Fatalf("expected unknown query param to be stripped, got %v", gotQuery["evil"])
	}

	if got := resp.Header.Get("electric-handle"); got != "h-123" {
		t.Fatalf("expected electric-handle=h-123, got %q", got)
	}
	if got := resp.Header.Get("electric-offset"); got != "0_0" {
		t.Fatalf("expected electric-offset=0_0, got %q", got)
	}
	if got := resp.Header.Get("electric-schema"); got != `{"id":{"type":"uuid"}}` {
		t.Fatalf("expected electric-schema header, got %q", got)
	}
	if got := resp.Header.Get("electric-cursor"); got != "c-9" {
		t.Fatalf("expected electric-cursor=c-9, got %q", got)
	}
	if _, hasUpToDate := resp.Header["Electric-Up-To-Date"]; !hasUpToDate {
		t.Fatalf("expected electric-up-to-date header to be forwarded")
	}
	if expose := resp.Header.Get("Access-Control-Expose-Headers"); !strings.Contains(expose, "electric-handle") {
		t.Fatalf("expected Access-Control-Expose-Headers to include electric-handle, got %q", expose)
	}
	if origins := resp.Header.Values("Access-Control-Allow-Origin"); len(origins) != 1 {
		t.Fatalf("expected single Access-Control-Allow-Origin header, got %v", origins)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}
	if !strings.Contains(string(body), `"control":"up-to-date"`) {
		t.Fatalf("unexpected body: %s", string(body))
	}
}

func TestHandleShapesAllAllowlistedTablesAccepted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer upstream.Close()

	srv := &Server{ElectricURL: upstream.URL}
	h := srv.Handler()

	tables := []string{
		"actors.agents",
		"actors.threads",
		"actors.runs",
		"actors.messages",
		"actors.boards",
		"actors.board_members",
		"actors.board_posts",
		"work.issues",
		"work.comments",
		"work.decisions",
	}

	for _, table := range tables {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/shapes?table="+table+"&offset=-1", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for allowlisted table %s, got %d (%s)", table, rec.Code, rec.Body.String())
		}
	}
}
