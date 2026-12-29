package llm

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	uploadImagePattern = regexp.MustCompile(`!\[[^\]]*\]\(/api/v1/uploads/([^)\s]+)\)`)
	uploadPathPattern  = regexp.MustCompile("\\(Uploaded image path: `[^`]+`\\)")
)

const maxInlineImageBytes = 25 << 20

func resolveUploadPath(id string) string {
	safe := filepath.Base(id)
	if safe == "." || safe == string(filepath.Separator) || strings.Contains(safe, "..") {
		return ""
	}
	for _, dir := range []string{strings.TrimSpace(os.Getenv("FLOCKR_UPLOAD_DIR")), "/app/data/uploads", filepath.Join("data", "uploads")} {
		if dir == "" {
			continue
		}
		full := filepath.Join(dir, safe)
		if _, err := os.Stat(full); err == nil {
			return full
		}
	}
	return ""
}

func imageMimeFromPath(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	}
	return ""
}

func codexUserContent(raw string) any {
	var images []map[string]string
	remaining := uploadImagePattern.ReplaceAllStringFunc(raw, func(ref string) string {
		full := resolveUploadPath(uploadImagePattern.FindStringSubmatch(ref)[1])
		mimeType := imageMimeFromPath(full)
		if mimeType == "" {
			return ref
		}
		if st, err := os.Stat(full); err != nil || st.Size() > maxInlineImageBytes {
			return ref
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return ref
		}
		images = append(images, map[string]string{"type": "input_image", "image_url": "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)})
		return ""
	})
	if len(images) == 0 {
		return raw
	}
	text := strings.TrimSpace(uploadPathPattern.ReplaceAllString(remaining, ""))
	if text == "" {
		text = "Please inspect the attached image(s)."
	}
	return append([]map[string]string{{"type": "input_text", "text": text}}, images...)
}
