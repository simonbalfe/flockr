package skillfork

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type doc struct {
	Path    string `json:"path"`
	Body    string `json:"body"`
	Version int    `json:"version"`
	Storage string `json:"storage"`
}

type revision struct {
	Version   int       `json:"version"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type client struct {
	base string
	docs []doc
}

func connect() (*client, error) {
	base := strings.TrimRight(os.Getenv("FLOCKR_URL"), "/")
	if base == "" {
		base = "http://127.0.0.1:8788"
	}
	c := &client{base: base}
	var out struct {
		Docs []doc `json:"docs"`
	}
	if err := c.call(http.MethodGet, "/api/v1/docs", nil, &out); err != nil {
		return nil, err
	}
	c.docs = out.Docs
	return c, nil
}

func (c *client) call(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach Flockr at %s: %w", c.base, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var fail struct {
			Error  string `json:"error"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(raw, &fail)
		return fmt.Errorf("flockr refused (%d): %s%s", res.StatusCode, fail.Error, fail.Detail)
	}
	return json.Unmarshal(raw, out)
}

func (c *client) find(name string) (doc, bool, error) {
	var found []doc
	for _, d := range c.docs {
		if parts := strings.Split(d.Path, "/"); len(parts) == 4 && parts[0] == "skills" && parts[2] == name && parts[3] == "SKILL.md" {
			found = append(found, d)
		}
	}
	switch len(found) {
	case 0:
		return doc{}, false, nil
	case 1:
		return found[0], true, nil
	}
	return doc{}, false, fmt.Errorf("more than one Flockr skill is named %q", name)
}

func (c *client) copiedFrom(body string) (string, bool) {
	for _, d := range c.docs {
		parts := strings.Split(d.Path, "/")
		if len(parts) == 4 && parts[0] == "skills" && parts[3] == "SKILL.md" && nearlyIdentical(body, d.Body) {
			return parts[2], true
		}
	}
	return "", false
}

func (c *client) revision(path string, version int, before time.Time) (revision, bool, error) {
	q := url.Values{"path": {path}}
	if version > 0 {
		q.Set("version", strconv.Itoa(version))
	}
	if !before.IsZero() {
		q.Set("before", before.Format(time.RFC3339Nano))
	}
	var out struct {
		Revisions []revision `json:"revisions"`
	}
	if err := c.call(http.MethodGet, "/api/v1/docs/revisions?"+q.Encode(), nil, &out); err != nil {
		return revision{}, false, err
	}
	slices.SortFunc(out.Revisions, func(a, b revision) int { return b.Version - a.Version })
	for _, r := range out.Revisions {
		if (version == 0 || r.Version == version) && (before.IsZero() || !r.CreatedAt.After(before)) {
			return r, true, nil
		}
	}
	return revision{}, false, nil
}

func (c *client) snapshot(skillPath string, version int) (map[string]string, error) {
	head, ok, err := c.revision(skillPath, version, time.Time{})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("version v%d of %s does not exist in Flockr", version, skillPath)
	}
	dir := strings.TrimSuffix(skillPath, "SKILL.md")
	files := map[string]string{"SKILL.md": head.Body}
	for _, d := range c.docs {
		rel, under := strings.CutPrefix(d.Path, dir)
		if !under || rel == "SKILL.md" {
			continue
		}
		if !filepath.IsLocal(rel) || (d.Storage != "" && d.Storage != "postgres") {
			return nil, fmt.Errorf("cannot copy %s", d.Path)
		}
		r, ok, err := c.revision(d.Path, 0, head.CreatedAt)
		if err != nil {
			return nil, err
		}
		if ok {
			files[rel] = r.Body
		}
	}
	return files, nil
}
