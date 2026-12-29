package api

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	const maxBytes = 25 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+1024)
	if err := r.ParseMultipartForm(maxBytes); err != nil {
		http.Error(w, "file too large or invalid multipart form", http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing form field 'file'", http.StatusBadRequest)
		return
	}
	defer file.Close()

	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		http.Error(w, "failed to read upload", http.StatusInternalServerError)
		return
	}
	if int64(len(raw)) > maxBytes {
		http.Error(w, "file exceeds 25 MB limit", http.StatusRequestEntityTooLarge)
		return
	}

	origName := filepath.Base(strings.TrimSpace(header.Filename))
	if origName == "" || origName == "." {
		origName = "upload.bin"
	}
	safeName := reSafeFilename.ReplaceAllString(origName, "_")
	if len(safeName) > 80 {
		safeName = safeName[len(safeName)-80:]
	}

	mimeType := strings.TrimSpace(header.Header.Get("Content-Type"))
	if mimeType == "" || mimeType == "application/octet-stream" {
		if extMime := mime.TypeByExtension(filepath.Ext(origName)); extMime != "" {
			mimeType = extMime
		} else {
			mimeType = http.DetectContentType(raw)
		}
	}

	dir := uploadBaseDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		http.Error(w, "failed to create upload directory", http.StatusInternalServerError)
		return
	}

	id := uuid.NewString()[:12] + "-" + safeName
	fullPath := filepath.Join(dir, id)
	if err := os.WriteFile(fullPath, raw, 0o644); err != nil {
		http.Error(w, "failed to save upload", http.StatusInternalServerError)
		return
	}

	resp := uploadResponse{
		ID:        id,
		Name:      origName,
		MimeType:  mimeType,
		SizeBytes: int64(len(raw)),
		URL:       "/api/v1/uploads/" + id,
		Path:      fullPath,
		IsImage:   strings.HasPrefix(strings.ToLower(mimeType), "image/"),
	}
	if !resp.IsImage && isTextLikeUpload(mimeType, origName) && len(raw) <= 40_000 {
		resp.TextBody = string(raw)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleGetUpload(w http.ResponseWriter, r *http.Request) {
	id := filepath.Base(strings.TrimSpace(r.PathValue("id")))
	if id == "" || id == "." || strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) {
		http.Error(w, "invalid upload id", http.StatusBadRequest)
		return
	}
	fullPath := filepath.Join(uploadBaseDir(), id)
	data, err := os.ReadFile(fullPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("upload not found: %s", id), http.StatusNotFound)
		return
	}
	ct := mime.TypeByExtension(filepath.Ext(id))
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(data)
}
