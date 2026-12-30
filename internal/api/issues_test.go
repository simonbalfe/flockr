package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type fakeIssueDB struct {
	issues map[string]sqlcgen.WorkIssue
}

type fakeIssueRow struct {
	issue *sqlcgen.WorkIssue
	err   error
}

func (r fakeIssueRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	i := r.issue
	*dest[0].(*string) = i.ID
	*dest[1].(*string) = i.Key
	*dest[2].(*string) = i.ProjectID
	*dest[3].(*string) = i.Title
	*dest[4].(*string) = i.Body
	*dest[5].(*string) = i.Kind
	*dest[6].(*string) = i.State
	*dest[7].(*string) = i.Priority
	*dest[8].(*string) = i.Branch
	*dest[9].(**string) = i.AssigneeAgentID
	*dest[10].(*string) = i.PrUrl
	*dest[11].(*time.Time) = i.CreatedAt
	*dest[12].(*time.Time) = i.UpdatedAt
	*dest[13].(**int32) = i.EstimateMinutes
	*dest[14].(**string) = i.ParentID
	return nil
}

func (d *fakeIssueDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *fakeIssueDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return emptyRows{}, nil
}

func (d *fakeIssueDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if !strings.Contains(sql, "UPDATE work.issues") {
		return fakeIssueRow{err: pgx.ErrNoRows}
	}
	target, _ := args[8].(string)
	state, _ := args[0].(*string)
	prURL, _ := args[1].(*string)
	for k, iss := range d.issues {
		if iss.Key == target || iss.ID == target {
			if state != nil {
				iss.State = *state
			}
			if prURL != nil && *prURL != "" {
				iss.PrUrl = *prURL
			}
			iss.UpdatedAt = time.Now().UTC()
			d.issues[k] = iss
			cp := iss
			return fakeIssueRow{issue: &cp}
		}
	}
	return fakeIssueRow{err: pgx.ErrNoRows}
}

func TestPatchIssueState(t *testing.T) {
	const issueID = "11111111-1111-1111-1111-111111111111"
	db := &fakeIssueDB{
		issues: map[string]sqlcgen.WorkIssue{
			"MAE-4195": {
				ID:        issueID,
				Key:       "MAE-4195",
				ProjectID: "8f3ca1b6-adfd-41d8-94c3-0d7b1d4d7f90",
				Title:     "Fix something",
				Kind:      "bug",
				State:     "todo",
				Priority:  "high",
			},
		},
	}
	srv := &Server{PG: sqlcgen.New(db)}
	mux := http.NewServeMux()
	srv.NewHumaAPI(mux)

	t.Run("update by key", func(t *testing.T) {
		body := bytes.NewBufferString(`{"state":"done","pr_url":"https://github.com/org/repo/pull/1"}`)
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/MAE-4195", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var got sqlcgen.WorkIssue
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.State != "done" || got.PrUrl != "https://github.com/org/repo/pull/1" {
			t.Fatalf("got state=%q pr_url=%q", got.State, got.PrUrl)
		}
	})

	t.Run("update by uuid", func(t *testing.T) {
		body := bytes.NewBufferString(`{"state":"in_progress"}`)
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+issueID, body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var got sqlcgen.WorkIssue
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.State != "in_progress" || got.PrUrl != "https://github.com/org/repo/pull/1" {
			t.Fatalf("got state=%q pr_url=%q", got.State, got.PrUrl)
		}
	})

	t.Run("invalid state rejected", func(t *testing.T) {
		body := bytes.NewBufferString(`{"state":"bogus"}`)
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/MAE-4195", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("not found returns 404", func(t *testing.T) {
		body := bytes.NewBufferString(`{"state":"done"}`)
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/MAE-9999", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	})
}
