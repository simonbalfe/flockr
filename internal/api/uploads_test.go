package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type repeatedByte byte

func (b repeatedByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func uploadFile(t *testing.T, s *Server, name string, content io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	pipeReader, pipeWriter := io.Pipe()
	form := multipart.NewWriter(pipeWriter)
	go func() {
		part, err := form.CreateFormFile("file", name)
		if err == nil {
			_, err = io.Copy(part, content)
		}
		if err == nil {
			err = form.Close()
		}
		pipeWriter.CloseWithError(err)
	}()
	defer pipeReader.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/uploads", pipeReader)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	s.handleUpload(rec, req)
	return rec
}

func uploadDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FLOCKR_UPLOAD_DIR", dir)
	return dir
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no files left, found %d", len(entries))
	}
}

func decodeUpload(t *testing.T, rec *httptest.ResponseRecorder) uploadResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestUploadOver25MBIsStoredAndServed(t *testing.T) {
	uploadDir(t)
	const size = 25<<20 + 1
	resp := decodeUpload(t, uploadFile(t, &Server{}, "big.bin", io.LimitReader(repeatedByte('a'), size)))
	if resp.SizeBytes != size || resp.TextBody != "" {
		t.Fatalf("size %d, text body length %d", resp.SizeBytes, len(resp.TextBody))
	}
	stored, err := os.ReadFile(resp.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, bytes.Repeat([]byte("a"), size)) {
		t.Fatal("stored content differs from upload")
	}

	req := httptest.NewRequest(http.MethodGet, resp.URL, nil)
	req.SetPathValue("id", resp.ID)
	rec := httptest.NewRecorder()
	(&Server{}).handleGetUpload(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != size {
		t.Fatalf("download status %d, length %d", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("cache header %q", got)
	}
}

func TestUploadOverLimitIsRejected(t *testing.T) {
	for name, size := range map[string]int64{"just over the file limit": 1025, "past the request cap": 3 << 20} {
		t.Run(name, func(t *testing.T) {
			dir := uploadDir(t)
			rec := uploadFile(t, &Server{MaxUploadBytes: 1024}, "big.bin", io.LimitReader(repeatedByte('a'), size))
			if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "upload limit") {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			assertEmptyDir(t, dir)
		})
	}
}

func TestUploadAtLimitSucceeds(t *testing.T) {
	uploadDir(t)
	resp := decodeUpload(t, uploadFile(t, &Server{MaxUploadBytes: 1024}, "exact.bin", io.LimitReader(repeatedByte('a'), 1024)))
	if resp.SizeBytes != 1024 {
		t.Fatalf("size %d", resp.SizeBytes)
	}
}

func TestDefaultUploadLimitIsOneGB(t *testing.T) {
	if got := (&Server{}).uploadLimit(); got != 1<<30 || formatUploadLimit(got) != "1 GB" {
		t.Fatalf("limit %d (%s)", got, formatUploadLimit(got))
	}
}

func TestMalformedUploadIsRejected(t *testing.T) {
	for name, body := range map[string]string{
		"not multipart": "hello",
		"truncated":     "--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.txt\"\r\n\r\nhalf",
		"empty":         "",
	} {
		t.Run(name, func(t *testing.T) {
			dir := uploadDir(t)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/uploads", strings.NewReader(body))
			req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
			rec := httptest.NewRecorder()
			(&Server{}).handleUpload(rec, req)
			if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "limit") {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			assertEmptyDir(t, dir)
		})
	}
}

func TestSmallTextUploadReturnsTextBody(t *testing.T) {
	dir := uploadDir(t)
	abandoned := filepath.Join(dir, partialUploadPrefix+"old")
	if err := os.WriteFile(abandoned, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * abandonedUploadAge)
	if err := os.Chtimes(abandoned, old, old); err != nil {
		t.Fatal(err)
	}

	resp := decodeUpload(t, uploadFile(t, &Server{}, "my notes.md", strings.NewReader("# hi\n")))
	if resp.TextBody != "# hi\n" || resp.Name != "my notes.md" || !strings.HasSuffix(resp.ID, "-my_notes.md") {
		t.Fatalf("unexpected response %+v", resp)
	}
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatal("abandoned partial upload was not removed")
	}
	st, err := os.Stat(resp.Path)
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("stored file: %v %v", st, err)
	}
}

func TestPartialUploadIsNotServed(t *testing.T) {
	dir := uploadDir(t)
	if err := os.WriteFile(filepath.Join(dir, partialUploadPrefix+"1"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/uploads/x", nil)
	req.SetPathValue("id", partialUploadPrefix+"1")
	rec := httptest.NewRecorder()
	(&Server{}).handleGetUpload(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
}
