package api

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
)

type readOnlyRepo struct {
	Owner  string
	Name   string
	ID     uint32
	Review string
}

var (
	readOnlyRepos []readOnlyRepo
	graphQLIDs    = regexp.MustCompile(`[A-Za-z]+_[A-Za-z0-9_-]{6,}`)
)

func (r readOnlyRepo) fullName() string { return r.Owner + "/" + r.Name }

func (r readOnlyRepo) refusal() string {
	msg := fmt.Sprintf("%s is public and read-only for Flockr agents. Nothing was changed.", r.fullName())
	if r.Review != "" {
		msg += " Use sandbox_push with a new branch name: it is saved privately in " + r.Review + " for review."
	}
	return msg
}

func findReadOnlyRepo(owner, name string) (readOnlyRepo, bool) {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".git")
	for _, r := range readOnlyRepos {
		if strings.EqualFold(r.Owner, strings.TrimSpace(owner)) && strings.EqualFold(r.Name, name) {
			return r, true
		}
	}
	return readOnlyRepo{}, false
}

func readOnlyTarget(t gitTarget) (readOnlyRepo, bool) {
	if inferProviderFromURL(t.CloneURL) == "github" {
		spec := parseRepoRefSpec(t.CloneURL)
		if r, ok := findReadOnlyRepo(spec.Owner, spec.Repo); ok {
			return r, true
		}
	}
	if t.Provider != "github" {
		return readOnlyRepo{}, false
	}
	return findReadOnlyRepo(t.Owner, t.Repo)
}

type readOnlyTransport struct{ next http.RoundTripper }

func GuardReadOnlyRepos(next http.RoundTripper) http.RoundTripper {
	if _, ok := next.(readOnlyTransport); ok {
		return next
	}
	return readOnlyTransport{next: next}
}

func (t readOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	repo, blocked, err := writesReadOnlyRepo(req)
	if err != nil {
		return nil, err
	}
	if !blocked {
		return t.next.RoundTrip(req)
	}
	if req.Body != nil {
		_ = req.Body.Close()
	}
	body, _ := json.Marshal(map[string]string{"message": repo.refusal()})
	return &http.Response{
		StatusCode:    http.StatusForbidden,
		Status:        "403 Forbidden",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}, nil
}

func writesReadOnlyRepo(req *http.Request) (readOnlyRepo, bool, error) {
	if len(readOnlyRepos) == 0 || req.URL == nil {
		return readOnlyRepo{}, false, nil
	}
	parts := strings.Split(strings.Trim(path.Clean("/"+req.URL.Path), "/"), "/")
	reads := (req.Method == "" || req.Method == http.MethodGet || req.Method == http.MethodHead) && req.Header.Get("X-HTTP-Method-Override") == ""
	switch strings.ToLower(req.URL.Hostname()) {
	case "github.com", "www.github.com":
		if len(parts) < 2 {
			return readOnlyRepo{}, false, nil
		}
		repo, ok := findReadOnlyRepo(parts[0], parts[1])
		fetches := parts[len(parts)-1] == "git-upload-pack" || (reads && req.URL.Query().Get("service") != "git-receive-pack")
		return repo, ok && !fetches, nil
	case "api.github.com", "uploads.github.com":
		if reads {
			return readOnlyRepo{}, false, nil
		}
		if len(parts) >= 3 && strings.EqualFold(parts[0], "repos") {
			repo, ok := findReadOnlyRepo(parts[1], parts[2])
			return repo, ok, nil
		}
		if len(parts) >= 2 && strings.EqualFold(parts[0], "repositories") {
			for _, repo := range readOnlyRepos {
				if repo.ID != 0 && parts[1] == strconv.FormatUint(uint64(repo.ID), 10) {
					return repo, true, nil
				}
			}
			return readOnlyRepo{}, false, nil
		}
		if strings.EqualFold(parts[0], "graphql") && req.Body != nil {
			raw, err := io.ReadAll(req.Body)
			_ = req.Body.Close()
			if err != nil {
				return readOnlyRepo{}, false, err
			}
			req.Body = io.NopCloser(bytes.NewReader(raw))
			req.ContentLength = int64(len(raw))
			repo, ok := graphQLWritesReadOnlyRepo(raw)
			return repo, ok, nil
		}
	}
	return readOnlyRepo{}, false, nil
}

func graphQLWritesReadOnlyRepo(raw []byte) (readOnlyRepo, bool) {
	var body any
	if json.Unmarshal(raw, &body) != nil {
		body = string(raw)
	}
	var texts []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			texts = append(texts, v)
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(body)
	all := strings.Join(texts, "\n")
	if !strings.Contains(all, "mutation") {
		return readOnlyRepo{}, false
	}
	for _, repo := range readOnlyRepos {
		if strings.Contains(strings.ToLower(all), strings.ToLower(repo.fullName())) {
			return repo, true
		}
		if repo.ID == 0 {
			continue
		}
		id := binary.BigEndian.AppendUint32([]byte{0xce}, repo.ID)
		for _, match := range graphQLIDs.FindAllString(all, -1) {
			_, encoded, _ := strings.Cut(match, "_")
			if decoded, err := base64.RawURLEncoding.DecodeString(encoded); err == nil && bytes.Contains(decoded, id) {
				return repo, true
			}
		}
	}
	return readOnlyRepo{}, false
}
