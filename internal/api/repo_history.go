package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

const (
	historyDepth   = 1000
	maxPatchBytes  = 200_000
	maxCommitBytes = 1_000_000
	maxCommitFiles = 300
)

var commitSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

var (
	errBadRepoInput  = errors.New("invalid request")
	errRepoMissing   = errors.New("not found")
	errRepoUnreached = errors.New("could not read repository")
)

type RepoCommit struct {
	SHA     string `json:"sha"`
	Author  string `json:"author"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}

type RepoCommitFile struct {
	Path      string `json:"path"`
	OldPath   string `json:"old_path,omitempty"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary"`
	Truncated bool   `json:"truncated"`
	Patch     string `json:"patch"`
}

type RepoCommitsInput struct {
	Owner  string `path:"owner"`
	Repo   string `path:"repo"`
	Branch string `query:"branch"`
	Path   string `query:"path"`
	Skip   int    `query:"skip" minimum:"0" maximum:"10000"`
	Limit  int    `query:"limit" minimum:"1" maximum:"100" default:"30"`
}

type RepoCommitsResponse struct {
	Body struct {
		Commits []RepoCommit `json:"commits"`
		HasMore bool         `json:"has_more"`
	}
}

type RepoCommitInput struct {
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
	SHA   string `path:"sha"`
}

type RepoCommitResponse struct {
	Body struct {
		RepoCommit
		Body         string           `json:"body"`
		Files        []RepoCommitFile `json:"files"`
		HiddenFiles  int              `json:"hidden_files"`
		HistoryStart bool             `json:"history_start"`
	}
}

func (s *Server) ensureHistoryCache(ctx context.Context, owner, repo string) (string, error) {
	target, err := s.resolveGitTarget(ctx, "", owner, repo, "")
	if err != nil {
		return "", fmt.Errorf("%w: %v", errRepoMissing, err)
	}
	root := s.repoCacheDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	key := sanitizeSlug(target.Provider+"-"+target.Owner+"-"+target.Repo) + "-history"
	dir := filepath.Join(root, key+".git")
	mu := s.sandboxKeyMutex("bare-cache-" + key)
	mu.Lock()
	defer mu.Unlock()

	proxyURL := s.gitProxyURL(target.Provider, target.Owner, target.Repo)
	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	stamp := filepath.Join(dir, "HEAD")

	info, statErr := os.Stat(stamp)
	if statErr != nil {
		tmp := dir + ".new"
		_ = os.RemoveAll(tmp)
		_ = os.RemoveAll(dir)
		args := []string{"clone", "--bare", "--no-single-branch", "--no-tags"}
		if !s.isConfigRepo(target) {
			args = append(args, "--depth", strconv.Itoa(historyDepth))
		}
		if _, stderr, err := runHostGit(runCtx, "", append(args, proxyURL, tmp)...); err != nil {
			_ = os.RemoveAll(tmp)
			return "", fmt.Errorf("%w: git clone: %v (%s)", errRepoUnreached, err, strings.TrimSpace(stderr))
		}
		_, _, _ = runHostGit(runCtx, tmp, "remote", "set-url", "origin", target.OriginURL)
		return dir, os.Rename(tmp, dir)
	}
	if time.Since(info.ModTime()) > 30*time.Second {
		if _, stderr, err := runHostGit(runCtx, dir, "fetch", "--prune", "--no-tags", proxyURL, "+refs/heads/*:refs/heads/*"); err != nil {
			return "", fmt.Errorf("%w: git fetch: %v (%s)", errRepoUnreached, err, strings.TrimSpace(stderr))
		}
		now := time.Now()
		_ = os.Chtimes(stamp, now, now)
	}
	return dir, nil
}

func (s *Server) listRepoCommits(ctx context.Context, owner, repo, branch, rawPath string, skip, limit int) ([]RepoCommit, bool, error) {
	cleanPath, err := validateRepoRelPath(rawPath)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", errBadRepoInput, err)
	}
	dir, err := s.ensureHistoryCache(ctx, owner, repo)
	if err != nil {
		return nil, false, err
	}
	ref := strings.TrimSpace(branch)
	if ref == "" {
		ref = "HEAD"
	}
	resolved, _, err := runHostGit(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		if refs, _, _ := runHostGit(ctx, dir, "show-ref"); ref == "HEAD" && strings.TrimSpace(refs) == "" {
			return []RepoCommit{}, false, nil
		}
		return nil, false, fmt.Errorf("%w: branch %q", errRepoMissing, ref)
	}
	tip := strings.TrimSpace(resolved)

	args := []string{"--literal-pathspecs", "log", "-z", "--format=%H%x00%an%x00%aI%x00%s", "--max-count=" + strconv.Itoa(skip+limit+1)}
	if cleanPath != "" {
		if kind, _, _ := runHostGit(ctx, dir, "cat-file", "-t", tip+":"+cleanPath); strings.TrimSpace(kind) == "blob" {
			args = append(args, "--follow")
		}
	}
	args = append(args, tip, "--")
	if cleanPath != "" {
		args = append(args, cleanPath)
	}
	out, stderr, err := runHostGit(ctx, dir, args...)
	if err != nil {
		return nil, false, fmt.Errorf("git log: %w (%s)", err, strings.TrimSpace(stderr))
	}
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	all := []RepoCommit{}
	for i := 0; i+3 < len(fields); i += 4 {
		all = append(all, RepoCommit{SHA: fields[i], Author: fields[i+1], Date: fields[i+2], Subject: fields[i+3]})
	}
	if skip >= len(all) {
		return []RepoCommit{}, false, nil
	}
	all = all[skip:]
	if len(all) > limit {
		return all[:limit], true, nil
	}
	return all, false, nil
}

func (s *Server) readRepoCommit(ctx context.Context, owner, repo, sha string) (*RepoCommitResponse, error) {
	if !commitSHAPattern.MatchString(sha) {
		return nil, fmt.Errorf("%w: commit id must be hexadecimal", errBadRepoInput)
	}
	dir, err := s.ensureHistoryCache(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	meta, _, err := runHostGit(ctx, dir, "show", "-s", "--format=%H%x00%an%x00%aI%x00%s%x00%b", sha+"^{commit}", "--")
	if err != nil {
		return nil, fmt.Errorf("%w: commit %s", errRepoMissing, sha)
	}
	fields := strings.SplitN(meta, "\x00", 5)
	if len(fields) < 5 {
		return nil, fmt.Errorf("git show: unexpected output")
	}
	out := &RepoCommitResponse{}
	out.Body.RepoCommit = RepoCommit{SHA: fields[0], Author: fields[1], Date: fields[2], Subject: fields[3]}
	out.Body.Body = strings.TrimSpace(fields[4])
	out.Body.Files = []RepoCommitFile{}

	if shallow, err := os.ReadFile(filepath.Join(dir, "shallow")); err == nil && strings.Contains(string(shallow), out.Body.SHA) {
		out.Body.HistoryStart = true
		return out, nil
	}

	show := func(extra ...string) (string, error) {
		args := append([]string{"-c", "core.quotePath=false", "show", "--format=", "-M", "--diff-merges=first-parent", "--no-ext-diff", "--no-textconv", "--no-color"}, extra...)
		text, stderr, err := runHostGit(ctx, dir, append(args, out.Body.SHA, "--")...)
		if err != nil {
			return "", fmt.Errorf("git show: %w (%s)", err, strings.TrimSpace(stderr))
		}
		return text, nil
	}
	stats, err := show("--numstat", "-z")
	if err != nil {
		return nil, err
	}
	patch, err := show("--patch")
	if err != nil {
		return nil, err
	}
	files := parseNumstat(stats)
	patches := splitPatches(patch)
	total := 0
	for i := range files {
		if i >= len(patches) || files[i].Binary {
			continue
		}
		body := patches[i]
		if len(body) > maxPatchBytes || total+len(body) > maxCommitBytes {
			files[i].Truncated = true
			continue
		}
		total += len(body)
		files[i].Patch = body
	}
	if len(files) > maxCommitFiles {
		out.Body.HiddenFiles = len(files) - maxCommitFiles
		files = files[:maxCommitFiles]
	}
	out.Body.Files = files
	return out, nil
}

func parseNumstat(raw string) []RepoCommitFile {
	parts := strings.Split(strings.TrimLeft(raw, "\n"), "\x00")
	files := []RepoCommitFile{}
	for i := 0; i < len(parts); i++ {
		cols := strings.SplitN(parts[i], "\t", 3)
		if len(cols) != 3 {
			continue
		}
		file := RepoCommitFile{Path: cols[2], Binary: cols[0] == "-"}
		file.Additions, _ = strconv.Atoi(cols[0])
		file.Deletions, _ = strconv.Atoi(cols[1])
		if cols[2] == "" && i+2 < len(parts) {
			file.OldPath, file.Path = parts[i+1], parts[i+2]
			i += 2
		}
		files = append(files, file)
	}
	return files
}

func splitPatches(raw string) []string {
	patches := []string{}
	var current strings.Builder
	inHunk, started := false, false
	flush := func() {
		if started {
			patches = append(patches, strings.TrimSuffix(current.String(), "\n"))
		}
		current.Reset()
	}
	for _, line := range strings.SplitAfter(raw, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			started, inHunk = true, false
			continue
		}
		if strings.HasPrefix(line, "@@") {
			inHunk = true
		}
		if inHunk {
			current.WriteString(line)
		}
	}
	flush()
	return patches
}

func repoReadError(err error) error {
	switch {
	case errors.Is(err, errBadRepoInput):
		return huma.Error400BadRequest(err.Error())
	case errors.Is(err, errRepoMissing):
		return huma.Error404NotFound(err.Error())
	default:
		return huma.Error502BadGateway(err.Error())
	}
}

func (s *Server) registerRepoHistory(api huma.API) {
	huma.Get(api, "/api/v1/repos/{owner}/{repo}/commits", func(ctx context.Context, in *RepoCommitsInput) (*RepoCommitsResponse, error) {
		limit := in.Limit
		if limit == 0 {
			limit = 30
		}
		commits, more, err := s.listRepoCommits(ctx, in.Owner, in.Repo, in.Branch, in.Path, in.Skip, limit)
		if err != nil {
			return nil, repoReadError(err)
		}
		out := &RepoCommitsResponse{}
		out.Body.Commits, out.Body.HasMore = commits, more
		return out, nil
	})

	huma.Get(api, "/api/v1/repos/{owner}/{repo}/commits/{sha}", func(ctx context.Context, in *RepoCommitInput) (*RepoCommitResponse, error) {
		out, err := s.readRepoCommit(ctx, in.Owner, in.Repo, in.SHA)
		if err != nil {
			return nil, repoReadError(err)
		}
		return out, nil
	})
}
