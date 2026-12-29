package llm

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simonbalfe/flockr/internal/llm/llmtest"
)

type fakeOpenAI struct {
	*llmtest.Fake
	t *testing.T
}

func newFakeOpenAI(t *testing.T) *fakeOpenAI {
	return &fakeOpenAI{Fake: llmtest.New(t), t: t}
}

func (f *fakeOpenAI) client() *CodexClient {
	c := NewCodexClient(filepath.Join(f.t.TempDir(), "chatgpt-auth.json"))
	c.Issuer = f.URL
	c.APIBase = f.URL + "/v1"
	c.RetryDelay = time.Millisecond
	return c
}

func (f *fakeOpenAI) start(c *CodexClient) url.Values {
	return f.startWith(c, false)
}

func (f *fakeOpenAI) startWith(c *CodexClient, newAccount bool) url.Values {
	raw, err := c.StartSignIn(newAccount)
	if err != nil {
		f.t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Path != "/api/accounts/authorize" {
		f.t.Fatalf("unexpected authorize URL path %q", u.Path)
	}
	f.SetNonce(u.Query().Get("nonce"))
	return u.Query()
}

func callback(q url.Values) string {
	return chatGPTRedirectURI + "?" + q.Encode()
}

func (f *fakeOpenAI) signIn(c *CodexClient) {
	q := f.start(c)
	if _, err := c.CompleteSignIn(context.Background(), callback(url.Values{"code": {"code-1"}, "state": {q.Get("state")}, "client_id": {"oaiapp_1"}})); err != nil {
		f.t.Fatal(err)
	}
}

func stored(t *testing.T, c *CodexClient) chatGPTCredentials {
	creds, err := c.load()
	if err != nil {
		t.Fatal(err)
	}
	return creds
}

func expire(t *testing.T, c *CodexClient) {
	creds := stored(t, c)
	creds.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	if err := c.save(creds); err != nil {
		t.Fatal(err)
	}
}

var sse = llmtest.SSE

func TestSignInRegistrationAndReturning(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()

	q := f.start(c)
	want := map[string]string{
		"client_id": "dynamic_agent_client", "agent_name_hint": "Flockr", "response_type": "code",
		"redirect_uri": "http://127.0.0.1:1455/auth/callback", "resource": "https://api.openai.com/v1",
		"scope":                 "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct",
		"code_challenge_method": "S256",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Fatalf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	host := q.Get("ext_agent_host_id")
	if !strings.HasPrefix(host, "urn:uuid:") || stored(t, c).HostID != host || q.Get("state") == "" || q.Get("nonce") == "" {
		t.Fatal("host ID, state or nonce not set up before first sign-in")
	}

	first, err := c.CompleteSignIn(context.Background(), callback(url.Values{"code": {"code-1"}, "state": {q.Get("state")}, "client_id": {"oaiapp_1"}}))
	if err != nil || !first {
		t.Fatalf("first=%v err=%v", first, err)
	}
	form := f.Forms[0]
	challenge := sha256.Sum256([]byte(form.Get("code_verifier")))
	if form.Get("grant_type") != "authorization_code" || form.Get("client_id") != "oaiapp_1" || form.Get("code") != "code-1" ||
		form.Get("redirect_uri") != chatGPTRedirectURI || form.Get("resource") != chatGPTResource ||
		base64.RawURLEncoding.EncodeToString(challenge[:]) != q.Get("code_challenge") {
		t.Fatal("unexpected code exchange form")
	}
	info, err := os.Stat(c.AuthPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode: %v %v", info, err)
	}
	if !c.Status().Connected {
		t.Fatal("expected connected")
	}

	again := f.start(c)
	if again.Get("client_id") != "oaiapp_1" || again.Has("agent_name_hint") || again.Has("id_token_hint") ||
		again.Get("ext_agent_host_id") != host || again.Get("state") == q.Get("state") {
		t.Fatal("returning sign-in did not reuse the registration")
	}
	first, err = c.CompleteSignIn(context.Background(), callback(url.Values{"code": {"code-2"}, "state": {again.Get("state")}}))
	if err != nil || first {
		t.Fatalf("returning first=%v err=%v", first, err)
	}
}

func TestSignInRejections(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	ctx := context.Background()
	complete := func(raw string) string {
		_, err := c.CompleteSignIn(ctx, raw)
		if err == nil {
			t.Fatal("expected an error")
		}
		return err.Error()
	}

	q := f.start(c)
	good := url.Values{"code": {"secret-code"}, "state": {q.Get("state")}, "client_id": {"oaiapp_1"}}
	for _, bad := range []string{"http://localhost:1455/auth/callback?" + good.Encode(), "http://127.0.0.1:1455/callback?" + good.Encode(), "%zz secret-code"} {
		if msg := complete(bad); strings.Contains(msg, "secret-code") {
			t.Fatal("error leaks the callback")
		}
	}
	if msg := complete(callback(url.Values{"code": {"c"}, "state": {"other"}, "client_id": {"oaiapp_1"}})); !strings.Contains(msg, "state does not match") {
		t.Fatal(msg)
	}
	if msg := complete(callback(url.Values{"error": {"access_denied"}, "state": {q.Get("state")}})); !strings.Contains(msg, "declined") {
		t.Fatal(msg)
	}
	if msg := complete(callback(good)); !strings.Contains(msg, "already used") {
		t.Fatal(msg)
	}

	q = f.start(c)
	c.Now = func() time.Time { return time.Now().Add(chatGPTPendingTTL + time.Second) }
	if msg := complete(callback(url.Values{"code": {"c"}, "state": {q.Get("state")}, "client_id": {"oaiapp_1"}})); !strings.Contains(msg, "expired") {
		t.Fatal(msg)
	}
	c.Now = nil

	q = f.start(c)
	if msg := complete(callback(url.Values{"code": {"c"}, "state": {q.Get("state")}})); !strings.Contains(msg, "incomplete") {
		t.Fatal(msg)
	}
	if len(f.Forms) != 0 {
		t.Fatal("no rejected callback may reach the token endpoint")
	}

	q = f.start(c)
	f.Nonce = "wrong"
	if msg := complete(callback(url.Values{"code": {"c"}, "state": {q.Get("state")}, "client_id": {"oaiapp_1"}})); !strings.Contains(msg, "wrong nonce") {
		t.Fatal(msg)
	}
	if c.Status().Connected || stored(t, c).ClientID != "oaiapp_1" {
		t.Fatal("issued client ID should be retained without a connection")
	}
}

func TestSignInMissingPlanScope(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.Scope = "openid profile email offline_access resource.invoke"
	q := f.start(c)
	_, err := c.CompleteSignIn(context.Background(), callback(url.Values{"code": {"c"}, "state": {q.Get("state")}, "client_id": {"oaiapp_1"}}))
	if !errors.Is(err, ErrChatGPTPlanDisabled) {
		t.Fatal(err)
	}
	creds := stored(t, c)
	if st := c.Status(); st.Connected || st.Message == "" || creds.AccessToken != "" || creds.RefreshToken != "" {
		t.Fatal("plan must be disabled without tokens")
	}
	again := f.start(c)
	if again.Get("client_id") != "oaiapp_1" || again.Get("prompt") != "consent" || !strings.Contains(again.Get("scope"), chatGPTDirectScope) {
		t.Fatal("expected consent with the saved client ID and full scopes")
	}
}

func TestRefreshIsSerialized(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	expire(t, c)

	var wg sync.WaitGroup
	tokens := make([]string, 20)
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tokens[i], _ = c.accessToken(context.Background(), "")
		}()
	}
	wg.Wait()
	for _, token := range tokens {
		if token != "access-2" {
			t.Fatalf("got %q", token)
		}
	}
	if len(f.Forms) != 2 {
		t.Fatalf("expected one refresh, got %d token requests", len(f.Forms))
	}
	form := f.Forms[1]
	if form.Get("grant_type") != "refresh_token" || form.Get("client_id") != "oaiapp_1" || form.Get("refresh_token") != "refresh-1" || form.Get("resource") != chatGPTResource || form.Has("scope") {
		t.Fatal("unexpected refresh form")
	}
	if stored(t, c).RefreshToken != "refresh-2" {
		t.Fatal("replacement refresh token not saved")
	}
}

func TestUnusableRefreshToken(t *testing.T) {
	for _, code := range []string{"invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused"} {
		f := newFakeOpenAI(t)
		c := f.client()
		f.signIn(c)
		expire(t, c)
		f.RefreshError = code
		_, err := c.Chat(context.Background(), ChatRequest{})
		if !errors.Is(err, ErrChatGPTNotSignedIn) || IsTransientPiError(err) {
			t.Fatalf("%s: %v", code, err)
		}
		creds := stored(t, c)
		if c.Status().Connected || creds.RefreshToken != "" || creds.AccessToken != "" || creds.ClientID != "oaiapp_1" || creds.HostID == "" {
			t.Fatalf("%s: tokens must be cleared and registration kept", code)
		}
	}
}

func TestSignOut(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		f := newFakeOpenAI(t)
		c := f.client()
		f.signIn(c)
		host := stored(t, c).HostID
		f.RevokeStatus = status
		confirmed, err := c.SignOut(context.Background())
		if err != nil || confirmed != (status == http.StatusOK) {
			t.Fatalf("status %d: confirmed=%v err=%v", status, confirmed, err)
		}
		r := f.Revocations[0]
		if r.Get("token") != "refresh-1" || r.Get("token_type_hint") != "refresh_token" || r.Get("client_id") != "oaiapp_1" {
			t.Fatal("unexpected revocation form")
		}
		creds := stored(t, c)
		if c.Status().Connected || creds.RefreshToken != "" || creds.AccessToken != "" || creds.ClientID != "oaiapp_1" || creds.HostID != host {
			t.Fatal("sign-out must clear tokens and keep client and host IDs")
		}
	}
}

func TestSignedOutAndOldLoginIgnored(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	old := filepath.Join(filepath.Dir(c.AuthPath), "codex-auth.json")
	if err := os.WriteFile(old, []byte(`{"access_token":"old","refresh_token":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := c.Chat(context.Background(), ChatRequest{})
	if !errors.Is(err, ErrChatGPTNotSignedIn) || !strings.Contains(err.Error(), "Sign in with ChatGPT in Integrations") {
		t.Fatal(err)
	}
	if len(f.Requests) != 0 || c.Status().Connected {
		t.Fatal("old sign-in must not be used")
	}
}

func TestChatStreamsTextAndToolCalls(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	f.Default.Body = sse(
		`{"type":"response.output_text.delta","delta":"Hel"}`,
		`{"type":"response.output_text.delta","delta":"lo"}`,
		`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","namespace":"flockr","call_id":"call_1","name":"docs_read","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"path\":"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"\"a\"}"}`,
		`{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","namespace":"flockr","call_id":"call_1","name":"docs_read","arguments":"{\"path\":\"a\"}"}}`,
		`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
	)
	var streamed strings.Builder
	out, err := c.Chat(context.Background(), ChatRequest{
		Model: "openai-codex/gpt-6.3-astra",
		Messages: []ChatMessage{
			{Role: "system", Content: "rules"},
			{Role: "user", Content: "hi"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_0", Function: ToolFunction{Name: "docs_list"}}}},
			{Role: "tool", ToolCallID: "call_0", Content: "none"},
		},
		Tools:   []ToolSpec{{Type: "function", Function: ToolSpecFunc{Name: "docs_read", Description: "read"}}},
		OnDelta: func(d string) { streamed.WriteString(d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "Hello" || streamed.String() != "Hello" || out.TotalTokens != 5 {
		t.Fatalf("unexpected response %+v", out)
	}
	if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "call_1" || out.ToolCalls[0].Function.Name != "docs_read" || out.ToolCalls[0].Function.Arguments != `{"path":"a"}` {
		t.Fatalf("unexpected tool calls %+v", out.ToolCalls)
	}

	body, _ := json.Marshal(f.Requests[0])
	want := `{"input":[{"content":"hi","role":"user"},{"arguments":"{}","call_id":"call_0","name":"docs_list","namespace":"flockr","type":"function_call"},{"call_id":"call_0","output":"none","type":"function_call_output"}],"instructions":"rules","model":"gpt-6.3-astra","store":false,"stream":true,"tools":[{"description":"Flockr agent tools.","name":"flockr","tools":[{"description":"read","name":"docs_read","parameters":{"properties":{},"type":"object"},"strict":false,"type":"function"}],"type":"namespace"}]}`
	if string(body) != want {
		t.Fatalf("request body:\n%s\nwant:\n%s", body, want)
	}
	h := f.Headers[0]
	if h.Get("Authorization") != "Bearer access-1" || h.Get("User-Agent") != "Flockr/1.0" || h.Get("Originator") != "" || h.Get("ChatGPT-Account-Id") != "" {
		t.Fatal("unexpected request headers")
	}
}

func TestChatFailures(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		contains  string
		transient bool
	}{
		{"usage limit mid-stream", 200, sse(`{"type":"response.output_text.delta","delta":"x"}`, `{"type":"response.failed","response":{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"limit"}}}`), "usage limit reached", false},
		{"usage limit before stream", 429, `{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"limit"}}`, "chatgpt.com/settings/usage", false},
		{"usage unavailable", 503, `{"error":{"code":"subscription_sharing_usage_unavailable","message":"later"}}`, "usage_unavailable", true},
		{"admission detail", 403, `{"detail":"region not permitted"}`, "region not permitted", false},
		{"error event", 200, sse(`{"type":"error","code":"server_error","message":"boom"}`), "boom", true},
		{"incomplete", 200, sse(`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`), "incomplete: max_output_tokens", false},
		{"interrupted", 200, sse(`{"type":"response.output_text.delta","delta":"par"}`), "interrupted before response.completed", false},
		{"done without completed", 200, sse(`[DONE]`), "interrupted before response.completed", false},
	}
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	for _, tc := range cases {
		f.Default = llmtest.Reply{Status: tc.status, Body: tc.body}
		before := len(f.Requests)
		_, err := c.Chat(context.Background(), ChatRequest{})
		if err == nil || !strings.Contains(err.Error(), tc.contains) {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if IsTransientPiError(err) != tc.transient {
			t.Fatalf("%s: transient = %v", tc.name, !tc.transient)
		}
		if len(f.Requests) != before+1 {
			t.Fatalf("%s: client retried", tc.name)
		}
	}
}

func TestUnauthorizedRefreshesOnce(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	f.Default = llmtest.Reply{Status: http.StatusUnauthorized, Body: `{"detail":"no"}`}
	if _, err := c.Chat(context.Background(), ChatRequest{}); err == nil {
		t.Fatal("expected error")
	}
	if len(f.Requests) != 2 || f.Headers[1].Get("Authorization") != "Bearer access-2" {
		t.Fatalf("expected one retry with a refreshed token, got %d requests", len(f.Requests))
	}
}

func TestListModels(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	models, err := c.ListModels(context.Background())
	if err != nil || len(models) != 2 || models[0].Slug != "b-model" || models[1].DisplayName != "GPT-6.3 Astra" {
		t.Fatalf("%+v %v", models, err)
	}
}
