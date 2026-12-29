package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/simonbalfe/flockr/internal/llm/llmtest"
)

func (f *fakeOpenAI) finish(c *CodexClient, newAccount bool, clientID string) error {
	q := f.startWith(c, newAccount)
	raw := callback(map[string][]string{"code": {"code"}, "state": {q.Get("state")}, "client_id": {clientID}})
	_, err := c.CompleteSignIn(context.Background(), raw)
	return err
}

func TestIDTokenValidation(t *testing.T) {
	cases := map[string]struct {
		setup func(*fakeOpenAI)
		want  string
	}{
		"signature": {func(f *fakeOpenAI) { f.ForgeToken = true }, "signature does not verify"},
		"issuer":    {func(f *fakeOpenAI) { f.Claims = map[string]any{"iss": "https://evil.example"} }, "wrong issuer"},
		"audience":  {func(f *fakeOpenAI) { f.Claims = map[string]any{"aud": "oaiapp_other"} }, "wrong audience"},
		"expiry":    {func(f *fakeOpenAI) { f.Claims = map[string]any{"exp": time.Now().Add(-time.Minute).Unix()} }, "token expired"},
		"subject":   {func(f *fakeOpenAI) { f.Claims = map[string]any{"sub": ""} }, "missing subject"},
	}
	for name, tc := range cases {
		f := newFakeOpenAI(t)
		c := f.client()
		tc.setup(f)
		err := f.finish(c, false, "oaiapp_1")
		if err == nil || !strings.Contains(err.Error(), tc.want) || c.Status().Connected {
			t.Fatalf("%s: %v", name, err)
		}
	}

	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	f.Subject = "someone-else"
	if err := f.finish(c, false, "oaiapp_1"); err == nil || !strings.Contains(err.Error(), "different ChatGPT account") {
		t.Fatal(err)
	}
	if !c.Status().Connected || stored(t, c).Subject != "subject-1" {
		t.Fatal("working registration must survive")
	}
}

func TestNewAccountRegistration(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	before := stored(t, c)

	q := f.startWith(c, true)
	if q.Get("client_id") != "dynamic_agent_client" || q.Get("agent_name_hint") != "Flockr" || q.Has("login_hint") || q.Get("ext_agent_host_id") != before.HostID {
		t.Fatal("expected a fresh registration on the same host")
	}
	unchanged := func(step string) {
		now := stored(t, c)
		if !c.Status().Connected || now.ClientID != before.ClientID || now.RefreshToken != before.RefreshToken || now.Subject != before.Subject {
			t.Fatalf("%s replaced the working registration", step)
		}
	}
	unchanged("starting")
	f.Subject = "subject-2"
	f.Claims = map[string]any{"iss": "https://evil.example"}
	if f.finish(c, true, "oaiapp_2") == nil {
		t.Fatal("expected a failure")
	}
	unchanged("a failed ID token")
	f.Claims = nil
	f.Scope = "openid"
	if !errors.Is(f.finish(c, true, "oaiapp_2"), ErrChatGPTPlanDisabled) {
		t.Fatal("expected plan disabled")
	}
	unchanged("a missing scope")
	f.Scope = chatGPTScope
	if err := f.finish(c, true, "oaiapp_2"); err != nil {
		t.Fatal(err)
	}
	after := stored(t, c)
	if after.ClientID != "oaiapp_2" || after.Subject != "subject-2" || after.HostID != before.HostID {
		t.Fatalf("new registration not saved: %s %s", after.ClientID, after.Subject)
	}
}

func TestExchangeAndRevokeTimeOut(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	c.CallTimeout = 200 * time.Millisecond

	f.SetHang("/api/accounts/oauth/token")
	start := time.Now()
	if f.finish(c, false, "oaiapp_1") == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("exchange did not time out: %s", time.Since(start))
	}
	f.SetHang("/revoke")
	start = time.Now()
	confirmed, err := c.SignOut(context.Background())
	if err != nil || confirmed || time.Since(start) > 2*time.Second {
		t.Fatalf("revoke did not time out: %v %v %s", confirmed, err, time.Since(start))
	}
}

func TestRetryableChatGPTErrors(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	cases := []struct {
		name  string
		reply llmtest.Reply
		retry bool
	}{
		{"bare 429", llmtest.Reply{Status: 429, Body: `{"detail":"slow"}`}, true},
		{"rate limit", llmtest.Reply{Body: sse(`{"type":"response.failed","response":{"error":{"code":"rate_limit_exceeded"}}}`)}, true},
		{"slow down", llmtest.Reply{Body: sse(`{"type":"error","code":"slow_down"}`)}, true},
		{"overloaded", llmtest.Reply{Body: sse(`{"type":"response.failed","response":{"error":{"code":"server_is_overloaded"}}}`)}, true},
		{"usage limit 429", llmtest.Reply{Status: 429, Body: `{"error":{"code":"usage_limit_reached"}}`}, false},
		{"usage limit 503", llmtest.Reply{Status: 503, Body: `{"error":{"code":"subscription_sharing_workplace_individual_usage_limit_exceeded"}}`}, false},
	}
	for _, tc := range cases {
		f.Default = tc.reply
		_, err := c.Chat(context.Background(), ChatRequest{})
		if err == nil || IsTransientPiError(err) != tc.retry {
			t.Fatalf("%s: retry = %v, %v", tc.name, !tc.retry, err)
		}
	}
}

func TestCodexSendsUploadedImages(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLOCKR_UPLOAD_DIR", dir)
	for _, name := range []string{"shot.png", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	f.Default.Body = sse(`{"type":"response.completed","response":{}}`)
	_, err := c.Chat(context.Background(), ChatRequest{Messages: []ChatMessage{
		{Role: "user", Content: "look ![a](/api/v1/uploads/shot.png) (Uploaded image path: `/x/shot.png`)"},
		{Role: "user", Content: "![a](/api/v1/uploads/shot.png)"},
		{Role: "user", Content: "![a](/api/v1/uploads/notes.txt) ![b](/api/v1/uploads/..) ![c](/api/v1/uploads/../../etc/hosts.png)"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(f.Requests[0]["input"])
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("bytes"))
	want := `[{"content":[{"text":"look","type":"input_text"},{"image_url":"` + url + `","type":"input_image"}],"role":"user"},` +
		`{"content":[{"text":"Please inspect the attached image(s).","type":"input_text"},{"image_url":"` + url + `","type":"input_image"}],"role":"user"},` +
		`{"content":"![a](/api/v1/uploads/notes.txt) ![b](/api/v1/uploads/..) ![c](/api/v1/uploads/../../etc/hosts.png)","role":"user"}]`
	if string(got) != want {
		t.Fatalf("got %s", got)
	}
}

func TestReasoningReplayedInOrder(t *testing.T) {
	f := newFakeOpenAI(t)
	c := f.client()
	f.signIn(c)
	f.Default.Body = sse(
		`{"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"ENC1"}}`,
		`{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","namespace":"flockr","call_id":"c1","name":"docs_list","arguments":"{}"}}`,
		`{"type":"response.output_item.done","item":{"id":"rs_2","type":"reasoning","summary":[],"encrypted_content":"ENC2"}}`,
		`{"type":"response.output_item.done","item":{"id":"fc_2","type":"function_call","namespace":"flockr","call_id":"c2","name":"docs_list","arguments":"{}"}}`,
		`{"type":"response.completed","response":{}}`,
	)
	first, err := c.Chat(context.Background(), ChatRequest{})
	if err != nil || len(first.Reasoning) != 2 {
		t.Fatalf("%+v %v", first.Reasoning, err)
	}
	stored, _ := json.Marshal(ChatMessage{Role: "assistant", ToolCalls: first.ToolCalls, Reasoning: first.Reasoning})
	var message ChatMessage
	if err := json.Unmarshal(stored, &message); err != nil {
		t.Fatal(err)
	}
	f.Default.Body = sse(`{"type":"response.completed","response":{}}`)
	history := []ChatMessage{{Role: "user", Content: "go"}, message, {Role: "tool", ToolCallID: "c1", Content: "a"}, {Role: "tool", ToolCallID: "c2", Content: "b"}}
	if _, err := c.Chat(context.Background(), ChatRequest{Messages: history}); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, entry := range f.Requests[1]["input"].([]any) {
		item := entry.(map[string]any)
		for _, key := range []string{"encrypted_content", "call_id"} {
			if v, ok := item[key].(string); ok {
				order = append(order, v)
				break
			}
		}
	}
	if got := strings.Join(order, ","); got != "ENC1,c1,ENC2,c2,c1,c2" {
		t.Fatal(got)
	}
}

func TestReasoningStaysOffOtherProviders(t *testing.T) {
	message := ChatMessage{Role: "assistant", Reasoning: []ReasoningItem{{Item: json.RawMessage(`{"encrypted_content":"ENC"}`)}}}
	pi, _ := json.Marshal(buildInferRequest("1", "m", ChatRequest{Messages: []ChatMessage{message}}))
	router, _ := json.Marshal(ChatRequest{Messages: withoutReasoning([]ChatMessage{message})})
	if strings.Contains(string(pi), "ENC") || strings.Contains(string(router), "ENC") || len(message.Reasoning) != 1 {
		t.Fatal("reasoning leaked")
	}
	var old ChatResponse
	if err := json.Unmarshal([]byte(`{"Content":"hi","ToolCalls":null,"InputTokens":1}`), &old); err != nil || old.Content != "hi" || old.Reasoning != nil {
		t.Fatalf("old record: %+v %v", old, err)
	}
	var oldMessage ChatMessage
	if err := json.Unmarshal([]byte(`{"role":"assistant","content":"hi"}`), &oldMessage); err != nil || oldMessage.Reasoning != nil {
		t.Fatal(err)
	}
}

func TestOpenRouterRequestOmitsReasoning(t *testing.T) {
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer server.Close()
	client := NewOpenRouter("k")
	client.BaseURL = server.URL
	messages := []ChatMessage{{Role: "assistant", Content: "x", Reasoning: []ReasoningItem{{Item: json.RawMessage(`{"encrypted_content":"ENC"}`)}}}}
	if _, err := client.Chat(context.Background(), ChatRequest{Messages: messages}); err != nil || strings.Contains(sent, "ENC") || len(messages[0].Reasoning) != 1 {
		t.Fatalf("%v %s", err, sent)
	}
}
