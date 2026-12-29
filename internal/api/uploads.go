package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

type uploadResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MimeType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	URL       string `json:"url"`
	Path      string `json:"path"`
	IsImage   bool   `json:"is_image"`
	TextBody  string `json:"text_body,omitempty"`
}

const (
	defaultMaxUploadBytes   int64 = 1 << 30
	uploadMultipartOverhead int64 = 1 << 20
	maxUploadTextBody       int64 = 40_000
	partialUploadPrefix           = ".upload-"
	abandonedUploadAge            = 24 * time.Hour
)

var (
	errUploadTooLarge    = errors.New("upload too large")
	errMissingUploadFile = errors.New("upload has no file")
)

var reSafeFilename = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func uploadBaseDir() string {
	if v := strings.TrimSpace(os.Getenv("FLOCKR_UPLOAD_DIR")); v != "" {
		return v
	}
	if st, err := os.Stat("/app/data"); err == nil && st.IsDir() {
		return "/app/data/uploads"
	}
	return filepath.Join("data", "uploads")
}

func isTextLikeUpload(mimeType, name string) bool {
	if strings.HasPrefix(mimeType, "text/") {
		return true
	}
	switch mimeType {
	case "application/json", "application/xml", "application/javascript", "application/x-yaml", "application/yaml":
		return true
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".md", ".txt", ".json", ".yaml", ".yml", ".toml", ".csv", ".tsv", ".sql", ".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".sh", ".html", ".css", ".xml", ".log":
		return true
	}
	return false
}

func (s *Server) uploadLimit() int64 {
	if s.MaxUploadBytes > 0 {
		return s.MaxUploadBytes
	}
	return defaultMaxUploadBytes
}

func writeUploadError(w http.ResponseWriter, err error, limit int64) {
	var tooLarge *http.MaxBytesError
	var diskErr *fs.PathError
	switch {
	case errors.As(err, &tooLarge), errors.Is(err, errUploadTooLarge):
		http.Error(w, "file exceeds the "+formatUploadLimit(limit)+" upload limit", http.StatusRequestEntityTooLarge)
	case errors.As(err, &diskErr):
		log.Printf("upload: %v", err)
		http.Error(w, "failed to save upload", http.StatusInternalServerError)
	default:
		log.Printf("upload: invalid request: %v", err)
		http.Error(w, "invalid or incomplete upload request", http.StatusBadRequest)
	}
}

func formatUploadLimit(limit int64) string {
	switch {
	case limit >= 1<<30:
		return fmt.Sprintf("%d GB", limit>>30)
	case limit >= 1<<20:
		return fmt.Sprintf("%d MB", limit>>20)
	}
	return fmt.Sprintf("%d byte", limit)
}

func nextUploadPart(r *http.Request) (*multipart.Part, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, errMissingUploadFile
		}
		if err != nil {
			return nil, err
		}
		if part.FormName() == "file" && part.FileName() != "" {
			return part, nil
		}
	}
}

func removeAbandonedUploads(dir string) {
	partials, err := filepath.Glob(filepath.Join(dir, partialUploadPrefix+"*"))
	if err != nil {
		return
	}
	for _, partial := range partials {
		if st, err := os.Stat(partial); err == nil && time.Since(st.ModTime()) > abandonedUploadAge {
			_ = os.Remove(partial)
		}
	}
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	limit := s.uploadLimit()
	r.Body = http.MaxBytesReader(w, r.Body, limit+uploadMultipartOverhead)
	part, err := nextUploadPart(r)
	if errors.Is(err, errMissingUploadFile) {
		http.Error(w, "missing form field 'file'", http.StatusBadRequest)
		return
	}
	if err != nil {
		writeUploadError(w, err, limit)
		return
	}

	origName := filepath.Base(strings.TrimSpace(part.FileName()))
	if origName == "" || origName == "." {
		origName = "upload.bin"
	}
	safeName := reSafeFilename.ReplaceAllString(origName, "_")
	if len(safeName) > 80 {
		safeName = safeName[len(safeName)-80:]
	}

	dir := uploadBaseDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		http.Error(w, "failed to create upload directory", http.StatusInternalServerError)
		return
	}
	removeAbandonedUploads(dir)

	partial, err := os.CreateTemp(dir, partialUploadPrefix+"*")
	if err != nil {
		writeUploadError(w, err, limit)
		return
	}
	defer func() {
		_ = partial.Close()
		_ = os.Remove(partial.Name())
	}()

	size, err := io.Copy(partial, io.LimitReader(part, limit+1))
	if err == nil && size > limit {
		err = errUploadTooLarge
	}
	if err != nil {
		writeUploadError(w, err, limit)
		return
	}

	mimeType := strings.TrimSpace(part.Header.Get("Content-Type"))
	if mimeType == "" || mimeType == "application/octet-stream" {
		if extMime := mime.TypeByExtension(filepath.Ext(origName)); extMime != "" {
			mimeType = extMime
		} else {
			sniff := make([]byte, 512)
			n, err := partial.ReadAt(sniff, 0)
			if err != nil && !errors.Is(err, io.EOF) {
				writeUploadError(w, err, limit)
				return
			}
			mimeType = http.DetectContentType(sniff[:n])
		}
	}

	id := uuid.NewString()[:12] + "-" + safeName
	fullPath := filepath.Join(dir, id)
	resp := uploadResponse{
		ID:        id,
		Name:      origName,
		MimeType:  mimeType,
		SizeBytes: size,
		URL:       "/api/v1/uploads/" + id,
		Path:      fullPath,
		IsImage:   strings.HasPrefix(strings.ToLower(mimeType), "image/"),
	}
	if !resp.IsImage && isTextLikeUpload(mimeType, origName) && size <= maxUploadTextBody {
		body, err := os.ReadFile(partial.Name())
		if err != nil {
			writeUploadError(w, err, limit)
			return
		}
		resp.TextBody = string(body)
	}

	err = partial.Chmod(0o644)
	if err == nil {
		err = partial.Close()
	}
	if err == nil {
		err = os.Rename(partial.Name(), fullPath)
	}
	if err != nil {
		log.Printf("upload: %v", err)
		http.Error(w, "failed to save upload", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleGetUpload(w http.ResponseWriter, r *http.Request) {
	id := filepath.Base(strings.TrimSpace(r.PathValue("id")))
	if id == "" || id == "." || strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) || strings.HasPrefix(id, partialUploadPrefix) {
		http.Error(w, "invalid upload id", http.StatusBadRequest)
		return
	}
	file, err := os.Open(filepath.Join(uploadBaseDir(), id))
	if err != nil {
		http.Error(w, fmt.Sprintf("upload not found: %s", id), http.StatusNotFound)
		return
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil || st.IsDir() {
		http.Error(w, fmt.Sprintf("upload not found: %s", id), http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, id, st.ModTime(), file)
}
