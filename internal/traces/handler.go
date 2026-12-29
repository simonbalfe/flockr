package traces

import (
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

const (
	Path          = "/v1/traces"
	MachineHeader = "X-Flockr-Machine"
	maxSent       = 8 << 20
	maxUnpacked   = 32 << 20
)

var errTooLarge = errors.New("trace batch is too large")

type Handler struct {
	Store Store
	Token func() string
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := ""
	if h.Token != nil {
		token = strings.TrimSpace(h.Token())
	}
	if token == "" || h.Store.Pool == nil {
		fail(w, http.StatusServiceUnavailable, "trace intake is not configured")
		return
	}
	if !authorised(r, token) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, http.StatusUnauthorized, "a valid trace token is required")
		return
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	asJSON := mediaType == "application/json"
	if !asJSON && mediaType != "application/x-protobuf" {
		fail(w, http.StatusUnsupportedMediaType, "send application/x-protobuf or application/json")
		return
	}
	body, err := read(w, r)
	if errors.Is(err, errTooLarge) {
		fail(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	batch, err := Decode(body, asJSON)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid trace data")
		return
	}
	spans, rejected := Convert(batch, clean(strings.TrimSpace(r.Header.Get(MachineHeader))))
	if err := h.Store.Save(r.Context(), spans); err != nil {
		log.Printf("trace intake: %v", err)
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusServiceUnavailable, "could not store traces")
		return
	}
	accept(w, asJSON, rejected)
}

func authorised(r *http.Request, token string) bool {
	scheme, given, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	want, got := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(strings.TrimSpace(given)))
	return subtle.ConstantTimeCompare(want[:], got[:]) == 1
}

func read(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	var source io.Reader = http.MaxBytesReader(w, r.Body, maxSent)
	switch encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); encoding {
	case "", "identity":
	case "gzip":
		unzipped, err := gzip.NewReader(source)
		if err != nil {
			return nil, readError(err)
		}
		defer unzipped.Close()
		source = unzipped
	default:
		return nil, fmt.Errorf("unsupported encoding %q", encoding)
	}
	body, err := io.ReadAll(io.LimitReader(source, maxUnpacked+1))
	if err != nil {
		return nil, readError(err)
	}
	if len(body) > maxUnpacked {
		return nil, errTooLarge
	}
	return body, nil
}

func readError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return errTooLarge
	}
	return errors.New("could not read the request body")
}

func accept(w http.ResponseWriter, asJSON bool, rejected int) {
	message := "spans need a trace id, span id and start time"
	if asJSON {
		reply := map[string]any{}
		if rejected > 0 {
			reply["partialSuccess"] = map[string]any{"rejectedSpans": fmt.Sprint(rejected), "errorMessage": message}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	if rejected == 0 {
		return
	}
	var partial []byte
	partial = protowire.AppendTag(partial, 1, protowire.VarintType)
	partial = protowire.AppendVarint(partial, uint64(rejected))
	partial = protowire.AppendTag(partial, 2, protowire.BytesType)
	partial = protowire.AppendString(partial, message)
	_, _ = w.Write(protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), partial))
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
