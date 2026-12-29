package llmtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type Reply struct {
	Status int
	Body   string
	Hang   bool
}

type Fake struct {
	URL string

	mu           sync.Mutex
	t            testing.TB
	key          *rsa.PrivateKey
	Nonce        string
	Scope        string
	Subject      string
	Claims       map[string]any
	ForgeToken   bool
	RefreshError string
	RevokeStatus int
	HangPath     string
	Queue        []Reply
	Default      Reply
	Forms        []url.Values
	Revocations  []url.Values
	Requests     []map[string]any
	Headers      []http.Header
	Rejected     []string
	issued       int
	reasoning    map[string][]string
	release      chan struct{}
}

func New(t testing.TB) *Fake {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &Fake{
		t: t, key: key, Subject: "subject-1", RevokeStatus: http.StatusOK, Default: Reply{Status: http.StatusOK},
		Scope:     "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct",
		reasoning: map[string][]string{}, release: make(chan struct{}),
	}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	f.URL = server.URL
	t.Cleanup(func() {
		close(f.release)
		server.Close()
	})
	return f
}

func SSE(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString("data: " + e + "\n\n")
	}
	return b.String()
}

func (f *Fake) SetNonce(nonce string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Nonce = nonce
}

func (f *Fake) idToken(clientID string) string {
	encode := func(v any) string {
		data, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	claims := map[string]any{
		"iss": f.URL, "aud": clientID, "exp": time.Now().Add(time.Hour).Unix(),
		"nonce": f.Nonce, "sub": f.Subject, "email": "user@example.com",
	}
	for k, v := range f.Claims {
		claims[k] = v
	}
	signing := encode(map[string]string{"alg": "RS256", "kid": "k1"}) + "." + encode(claims)
	key := f.key
	if f.ForgeToken {
		key, _ = rsa.GenerateKey(rand.Reader, 2048)
	}
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		f.t.Error(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	hang := f.HangPath != "" && r.URL.Path == f.HangPath
	f.mu.Unlock()
	if hang {
		select {
		case <-f.release:
		case <-time.After(5 * time.Second):
		}
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/api/accounts/oauth/token":
		_ = r.ParseForm()
		f.Forms = append(f.Forms, r.PostForm)
		if r.PostForm.Get("grant_type") == "refresh_token" && f.RefreshError != "" {
			reply(http.StatusBadRequest, map[string]string{"error": f.RefreshError})
			return
		}
		f.issued++
		n := strconv.Itoa(f.issued)
		reply(http.StatusOK, map[string]any{
			"access_token": "access-" + n, "refresh_token": "refresh-" + n, "token_type": "Bearer",
			"expires_in": 3600, "scope": f.Scope, "id_token": f.idToken(r.PostForm.Get("client_id")),
		})
	case "/.well-known/jwks.json":
		reply(http.StatusOK, map[string]any{"keys": []map[string]string{{
			"kid": "k1", "kty": "RSA", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(f.key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(f.key.E)).Bytes()),
		}}})
	case "/.well-known/openid-configuration":
		reply(http.StatusOK, map[string]string{"revocation_endpoint": f.URL + "/revoke"})
	case "/revoke":
		_ = r.ParseForm()
		f.Revocations = append(f.Revocations, r.PostForm)
		w.WriteHeader(f.RevokeStatus)
	case "/v1/models":
		reply(http.StatusOK, map[string]any{"models": []map[string]string{
			{"slug": "b-model", "display_name": "B", "visibility": "list"},
			{"slug": "hidden", "display_name": "Hidden", "visibility": "hide"},
			{"slug": "gpt-6.3-astra", "display_name": "GPT-6.3 Astra", "visibility": "list"},
		}})
	case "/v1/responses":
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if r.Method != http.MethodPost || json.Unmarshal(raw, &body) != nil {
			reply(http.StatusBadRequest, map[string]string{"detail": "bad request"})
			return
		}
		f.Requests = append(f.Requests, body)
		f.Headers = append(f.Headers, r.Header.Clone())
		if reason := f.validate(body); reason != "" {
			f.Rejected = append(f.Rejected, reason)
			reply(http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "fake_validation", "message": reason}})
			return
		}
		next := f.Default
		if len(f.Queue) > 0 {
			next, f.Queue = f.Queue[0], f.Queue[1:]
		}
		if next.Status == 0 {
			next.Status = http.StatusOK
		}
		f.remember(next)
		w.WriteHeader(next.Status)
		_, _ = io.WriteString(w, next.Body)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *Fake) remember(reply Reply) {
	var pending []string
	for _, line := range strings.Split(reply.Body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event struct {
			Type string         `json:"type"`
			Item map[string]any `json:"item"`
		}
		if json.Unmarshal([]byte(data), &event) != nil || event.Type != "response.output_item.done" {
			continue
		}
		switch event.Item["type"] {
		case "reasoning":
			item, _ := json.Marshal(event.Item)
			pending = append(pending, string(item))
		case "function_call":
			callID, _ := event.Item["call_id"].(string)
			f.reasoning[callID] = slices.Clone(pending)
		}
	}
}

func (f *Fake) validate(body map[string]any) string {
	for key := range body {
		if !slices.Contains([]string{"model", "input", "instructions", "tools", "store", "stream"}, key) {
			return "unsupported field " + key
		}
	}
	if body["store"] != false {
		return "store must be false"
	}
	if body["stream"] != true {
		return "stream must be true"
	}
	input, ok := body["input"].([]any)
	if !ok || len(input) == 0 {
		return "input must be a non-empty array"
	}
	if tools, present := body["tools"]; present {
		list, ok := tools.([]any)
		if !ok {
			return "tools must be an array"
		}
		for _, tool := range list {
			if m, _ := tool.(map[string]any); m["type"] != "namespace" {
				return "tools must be grouped in namespaces"
			}
		}
	}
	var seen []string
	for _, entry := range input {
		item, ok := entry.(map[string]any)
		if !ok {
			return "input item must be an object"
		}
		if item["role"] == "system" {
			return "system messages are rejected"
		}
		switch item["type"] {
		case "reasoning":
			encoded, _ := json.Marshal(item)
			seen = append(seen, string(encoded))
		case "function_call":
			callID, _ := item["call_id"].(string)
			if item["namespace"] == nil {
				return "replayed call without namespace " + callID
			}
			position := 0
			for _, want := range f.reasoning[callID] {
				index := slices.Index(seen[position:], want)
				if index < 0 {
					return fmt.Sprintf("replayed call %s without its reasoning items", callID)
				}
				position += index + 1
			}
		}
	}
	return ""
}

func (f *Fake) SetHang(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HangPath = path
}
