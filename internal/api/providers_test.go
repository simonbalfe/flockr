package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simonbalfe/flockr/internal/auth"
	"github.com/simonbalfe/flockr/internal/llm"
)

func TestChatGPTSignInRoutes(t *testing.T) {
	client := llm.NewCodexClient(filepath.Join(t.TempDir(), "chatgpt-auth.json"))
	srv := &Server{Auth: &auth.Manager{Codex: client}}
	handler := srv.Handler()
	post := func(h http.Handler, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		h.ServeHTTP(rec, req)
		return rec
	}

	start := post(handler, "/api/providers/openai-codex/login", `{"new_account":false}`)
	if start.Code != http.StatusOK || !strings.Contains(start.Body.String(), "https://auth.openai.com/api/accounts/authorize?") {
		t.Fatalf("login: %d", start.Code)
	}
	bad := post(handler, "/api/providers/openai-codex/complete", `{"callback_url":"http://127.0.0.1:1455/auth/callback?code=secret-code&state=nope"}`)
	if bad.Code != http.StatusBadRequest || strings.Contains(bad.Body.String(), "secret-code") || !strings.Contains(bad.Body.String(), "state does not match") {
		t.Fatalf("complete: %d %s", bad.Code, bad.Body.String())
	}
	out := post(handler, "/api/providers/openai-codex/logout", "")
	if out.Code != http.StatusOK {
		t.Fatalf("logout: %d %s", out.Code, out.Body.String())
	}
	webhooks := srv.WebhookOnlyHandler()
	for _, action := range []string{"login", "complete", "logout"} {
		if rec := post(webhooks, "/api/providers/openai-codex/"+action, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("webhook listener serves %s: %d", action, rec.Code)
		}
	}

	models := srv.fetchCodexModels(context.Background())
	if len(models) == 0 || models[0].ID != llm.DefaultModel {
		t.Fatalf("signed-out models: %+v", models)
	}
}
