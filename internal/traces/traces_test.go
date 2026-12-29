package traces

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/simonbalfe/flockr/pkg/db"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

const testToken = "test-token"

func testID(size int) string {
	id := uuid.New()
	return hex.EncodeToString(id[:size])
}

func payload(service, traceID, spanID, attributes string) string {
	return fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":%q}}]},
"scopeSpans":[{"scope":{"name":"test"},"spans":[{"traceId":%q,"spanId":%q,"name":"step","kind":3,
"startTimeUnixNano":"1798498800000000000","endTimeUnixNano":"1798498801500000000","attributes":[%s]}]}]}]}`,
		service, traceID, spanID, attributes)
}

func post(h http.Handler, token, contentType, encoding string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, Path, bytes.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	r.Header.Set(MachineHeader, "box-1")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if encoding != "" {
		r.Header.Set("Content-Encoding", encoding)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func zipped(t *testing.T, body []byte) []byte {
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestNormalise(t *testing.T) {
	for name, tc := range map[string]struct {
		service string
		attrs   map[string]any
		want    Fields
	}{
		"official names": {"new-agent", map[string]any{"gen_ai.request.model": "m", "gen_ai.usage.input_tokens": int64(5), "gen_ai.usage.output_tokens": int64(2), "gen_ai.conversation.id": "s"},
			Fields{Harness: "new-agent", Model: "m", InputTokens: 5, OutputTokens: 2, SessionID: "s"}},
		"own names add cached tokens": {"claude-code", map[string]any{"model": "m", "input_tokens": int64(3), "cache_read_tokens": int64(10), "cache_creation_tokens": int64(4), "output_tokens": int64(2), "session.id": "s"},
			Fields{Harness: "claude-code", Model: "m", InputTokens: 17, OutputTokens: 2, SessionID: "s"}},
		"thread number is not a session": {"codex_exec", map[string]any{"thread.id": int64(7), "tool_name": "exec"},
			Fields{Harness: "codex", ToolName: "exec"}},
		"no service": {"", nil, Fields{Harness: "unknown"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Normalise(map[string]any{"service.name": tc.service}, tc.attrs); got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestIntake(t *testing.T) {
	url := os.Getenv("FLOCKR_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("FLOCKR_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.OpenAndMigrate(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := Store{Pool: pool, Machine: "server"}
	h := Handler{Store: store, Token: func() string { return testToken }}
	traceID, spanID := testID(16), testID(8)
	defer pool.Exec(ctx, "DELETE FROM actors.spans WHERE trace_id = $1", traceID)
	body := []byte(payload("brand-new-agent", traceID, spanID,
		`{"key":"custom.key","value":{"stringValue":"kept\u0000"}},{"key":"gen_ai.request.model","value":{"stringValue":"m-1"}}`))

	for name, tc := range map[string]struct {
		handler                      Handler
		token, contentType, encoding string
		body                         []byte
		want                         int
	}{
		"no token":      {h, "", "application/json", "", body, 401},
		"wrong token":   {h, "nope", "application/json", "", body, 401},
		"no token set":  {Handler{Store: store}, testToken, "application/json", "", body, 503},
		"wrong type":    {h, testToken, "text/plain", "", body, 415},
		"broken body":   {h, testToken, "application/x-protobuf", "", []byte("nonsense"), 400},
		"sent too big":  {h, testToken, "application/json", "", bytes.Repeat([]byte(" "), maxSent+1), 413},
		"unpacks big":   {h, testToken, "application/json", "gzip", zipped(t, bytes.Repeat([]byte(" "), maxUnpacked+1)), 413},
		"odd encoding":  {h, testToken, "application/json", "br", body, 400},
		"empty is fine": {h, testToken, "application/json", "", []byte("{}"), 200},
	} {
		t.Run(name, func(t *testing.T) {
			if got := post(tc.handler, tc.token, tc.contentType, tc.encoding, tc.body); got.Code != tc.want {
				t.Fatalf("got %d %s want %d", got.Code, got.Body, tc.want)
			}
		})
	}

	batch, err := Decode(body, true)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(batch)
	if err != nil {
		t.Fatal(err)
	}
	for _, send := range []*httptest.ResponseRecorder{
		post(h, testToken, "application/json", "", body),
		post(h, testToken, "application/json; charset=utf-8", "gzip", zipped(t, body)),
		post(h, testToken, "application/x-protobuf", "", binary),
		post(h, testToken, "application/x-protobuf", "gzip", zipped(t, binary)),
	} {
		if send.Code != 200 {
			t.Fatalf("got %d %s", send.Code, send.Body)
		}
	}
	spans, err := store.List(ctx, Filter{Harness: "brand-new-agent", Machine: "box-1"})
	if err != nil || len(spans) != 1 {
		t.Fatalf("got %d spans, %v", len(spans), err)
	}
	got := spans[0]
	if got.TraceID != traceID || got.SpanID != spanID || got.Model != "m-1" || got.DurationMs != 1500 ||
		!got.StartedAt.Equal(time.Unix(1798498800, 0)) || !strings.Contains(string(got.Attributes), `"custom.key": "kept"`) {
		t.Fatalf("got %+v %s", got, got.Attributes)
	}

	partial := post(h, testToken, "application/json", "", []byte(payload("brand-new-agent", traceID, "", "")))
	if partial.Code != 200 || !strings.Contains(partial.Body.String(), `"rejectedSpans":"1"`) {
		t.Fatalf("got %d %s", partial.Code, partial.Body)
	}
}
