package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
)

type gitStore interface {
	GetGitOrg(ctx context.Context, owner string) (sqlcgen.GitOrg, error)
	ListGitOrgs(ctx context.Context) ([]sqlcgen.GitOrg, error)
	GetRepositoryByOwnerName(ctx context.Context, arg sqlcgen.GetRepositoryByOwnerNameParams) (sqlcgen.GitRepository, error)
	GetRepositoryByRef(ctx context.Context, ref string) (sqlcgen.GitRepository, error)
	ListRepositories(ctx context.Context) ([]sqlcgen.GitRepository, error)
}

type repoRefSpec struct {
	Provider string
	Owner    string
	Repo     string
	Branch   string
	RawURL   string
}

type gitTarget struct {
	Provider      string
	Owner         string
	Repo          string
	CloneURL      string
	OriginURL     string
	SecretName    string
	DefaultBranch string
	Registered    bool
}

func (s *Server) getGitStore() gitStore {
	if s.gitStoreOverride != nil {
		return s.gitStoreOverride
	}
	if s.PG != nil {
		return s.PG
	}
	return nil
}

func (s *Server) localServerPort() string {
	if p := strings.TrimSpace(os.Getenv("PORT")); p != "" {
		return p
	}
	return "8787"
}

func (s *Server) localProxyBase() string {
	if u := strings.TrimSpace(s.localProxyBaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "http://127.0.0.1:" + s.localServerPort()
}

func (s *Server) gitProxyURL(provider, owner, repo string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "github" || p == "artifacts" || p == "git" {
		return fmt.Sprintf("%s/git/_/%s/%s/%s.git", s.localProxyBase(), url.PathEscape(p), url.PathEscape(owner), url.PathEscape(repo))
	}
	return fmt.Sprintf("%s/git/%s/%s.git", s.localProxyBase(), url.PathEscape(owner), url.PathEscape(repo))
}

func (s *Server) resolveCloudflareAccountID() string {
	if v := s.resolveSecretValue("CLOUDFLARE_ACCOUNT_ID"); v != "" {
		return v
	}
	return s.resolveSecretValue("R2_ACCOUNT_ID")
}

func (s *Server) newArtifactsClient(accountID, secretName string) *sandbox.ArtifactsClient {
	acct := strings.TrimSpace(accountID)
	if acct == "" {
		acct = s.resolveCloudflareAccountID()
	}
	var ac *sandbox.ArtifactsClient
	if s.artifactsClientFactory != nil {
		ac = s.artifactsClientFactory(acct)
	} else {
		ac = sandbox.NewArtifacts(acct)
	}
	if ac.AccountID == "" {
		ac.AccountID = acct
	}
	if tok := s.resolveSecretValue(secretName); tok != "" {
		ac.APIToken = tok
	}
	if ac.APIToken == "" {
		if tok := s.resolveSecretValue("CLOUDFLARE_API_TOKEN"); tok != "" {
			ac.APIToken = tok
		}
	}
	if ac.APIToken == "" && ac.APIKey == "" {
		if key := s.resolveSecretValue("CLOUDFLARE_API_KEY"); key != "" {
			ac.APIKey = key
		}
		if email := s.resolveSecretValue("CLOUDFLARE_EMAIL"); email != "" {
			ac.Email = email
		}
	}
	return ac
}

func sanitizeGitURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.User = nil
	return u.String()
}

func inferProviderFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "git"
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "github.com":
		return "github"
	case strings.HasSuffix(host, ".artifacts.cloudflare.net"):
		return "artifacts"
	default:
		return "git"
	}
}

func extractAccountIDFromArtifactsURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	const suffix = ".artifacts.cloudflare.net"
	if strings.HasSuffix(host, suffix) {
		return strings.TrimSuffix(host, suffix)
	}
	return ""
}

func parseRepoRefSpec(rawRef string) repoRefSpec {
	s := strings.TrimSpace(rawRef)
	if s == "" {
		return repoRefSpec{}
	}
	var out repoRefSpec
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") {
		schemeIdx := strings.Index(s, "://")
		pathIdx := strings.Index(s[schemeIdx+3:], "/")
		if pathIdx >= 0 {
			absPathStart := schemeIdx + 3 + pathIdx
			if atRel := strings.Index(s[absPathStart:], "@"); atRel >= 0 {
				out.Branch = strings.TrimSpace(s[absPathStart+atRel+1:])
				s = strings.TrimSpace(s[:absPathStart+atRel])
			}
		}
		out.RawURL = s
		out.Provider = inferProviderFromURL(s)
		if u, err := url.Parse(s); err == nil {
			p := strings.Trim(u.Path, "/")
			p = strings.TrimSuffix(p, ".git")
			if out.Provider == "artifacts" && strings.HasPrefix(p, "git/") {
				p = strings.TrimPrefix(p, "git/")
			}
			parts := strings.Split(p, "/")
			if len(parts) >= 2 {
				out.Owner = strings.TrimSpace(parts[len(parts)-2])
				out.Repo = strings.TrimSpace(parts[len(parts)-1])
			} else if len(parts) == 1 {
				out.Repo = strings.TrimSpace(parts[0])
			}
		}
		return out
	}

	if idx := strings.LastIndex(s, "@"); idx > 0 {
		out.Branch = strings.TrimSpace(s[idx+1:])
		s = strings.TrimSpace(s[:idx])
	}
	lower = strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "github:"):
		out.Provider = "github"
		s = s[len("github:"):]
	case strings.HasPrefix(lower, "artifacts:"):
		out.Provider = "artifacts"
		s = s[len("artifacts:"):]
	case strings.HasPrefix(lower, "cf:"):
		out.Provider = "artifacts"
		s = s[len("cf:"):]
	case strings.HasPrefix(lower, "git:"):
		out.Provider = "git"
		s = s[len("git:"):]
	}
	s = strings.Trim(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if s == "" {
		return out
	}
	parts := strings.Split(s, "/")
	if len(parts) >= 2 {
		out.Owner = strings.TrimSpace(parts[len(parts)-2])
		out.Repo = strings.TrimSpace(parts[len(parts)-1])
	} else {
		out.Repo = strings.TrimSpace(parts[0])
	}
	return out
}

func (s *Server) resolveGitTarget(ctx context.Context, providerHint, owner, repoName, rawURL string) (gitTarget, error) {
	provHint := strings.ToLower(strings.TrimSpace(providerHint))
	owner = strings.TrimSpace(owner)
	repoName = strings.TrimSuffix(strings.TrimSpace(repoName), ".git")
	rawURL = strings.TrimSpace(rawURL)

	var (
		repoRow  sqlcgen.GitRepository
		hasRepo  bool
		orgRow   sqlcgen.GitOrg
		hasOrg   bool
	)

	if gs := s.getGitStore(); gs != nil {
		if provHint != "" && owner != "" && repoName != "" {
			if r, err := gs.GetRepositoryByRef(ctx, fmt.Sprintf("%s:%s/%s", provHint, owner, repoName)); err == nil {
				repoRow = r
				hasRepo = true
			}
		}
		if !hasRepo && rawURL != "" {
			cleanRaw := strings.TrimSuffix(strings.TrimRight(sanitizeGitURL(rawURL), "/"), ".git")
			if all, err := gs.ListRepositories(ctx); err == nil {
				for _, r := range all {
					candidate := strings.TrimSuffix(strings.TrimRight(sanitizeGitURL(r.CloneUrl), "/"), ".git")
					if strings.EqualFold(candidate, cleanRaw) {
						repoRow = r
						hasRepo = true
						break
					}
				}
			}
		}
		if !hasRepo && owner != "" && repoName != "" {
			if r, err := gs.GetRepositoryByOwnerName(ctx, sqlcgen.GetRepositoryByOwnerNameParams{
				Owner: owner,
				Name:  repoName,
			}); err == nil {
				if provHint == "" || strings.EqualFold(r.Provider, provHint) {
					repoRow = r
					hasRepo = true
				}
			}
		}
		lookupOwner := owner
		if lookupOwner == "" && hasRepo {
			lookupOwner = repoRow.Owner
		}
		if lookupOwner != "" {
			if o, err := gs.GetGitOrg(ctx, lookupOwner); err == nil {
				orgRow = o
				hasOrg = true
			}
		}
	}

	if hasRepo {
		prov := strings.ToLower(strings.TrimSpace(repoRow.Provider))
		if prov == "" {
			prov = "git"
		}
		sec := strings.TrimSpace(repoRow.SecretName)
		if sec == "" && hasOrg && (strings.EqualFold(orgRow.Provider, prov) || orgRow.SecretName != "") {
			sec = strings.TrimSpace(orgRow.SecretName)
		}
		cloneURL := strings.TrimSpace(repoRow.CloneUrl)
		if cloneURL == "" {
			cloneURL = s.defaultCloneURL(prov, repoRow.Owner, repoRow.Name, orgRow.BaseUrl)
		}
		defBranch := strings.TrimSpace(repoRow.DefaultBranch)
		if defBranch == "" {
			defBranch = "main"
		}
		return gitTarget{
			Provider:      prov,
			Owner:         repoRow.Owner,
			Repo:          repoRow.Name,
			CloneURL:      cloneURL,
			OriginURL:     sanitizeGitURL(cloneURL),
			SecretName:    sec,
			DefaultBranch: defBranch,
			Registered:    true,
		}, nil
	}

	if hasOrg {
		prov := strings.ToLower(strings.TrimSpace(orgRow.Provider))
		if prov == "" {
			prov = "github"
		}
		if provHint != "" && provHint != prov {
			return gitTarget{}, fmt.Errorf("org %q is configured as provider %q, not %q", owner, prov, provHint)
		}
		cloneURL := s.defaultCloneURL(prov, orgRow.Owner, repoName, orgRow.BaseUrl)
		if cloneURL == "" && rawURL != "" {
			cloneURL = rawURL
		}
		if cloneURL == "" {
			return gitTarget{}, fmt.Errorf("git org %q has no base_url configured", orgRow.Owner)
		}
		return gitTarget{
			Provider:      prov,
			Owner:         orgRow.Owner,
			Repo:          repoName,
			CloneURL:      cloneURL,
			OriginURL:     sanitizeGitURL(cloneURL),
			SecretName:    strings.TrimSpace(orgRow.SecretName),
			DefaultBranch: "main",
			Registered:    true,
		}, nil
	}

	if rawURL != "" {
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return gitTarget{}, fmt.Errorf("invalid git remote URL %q", rawURL)
		}
		prov := provHint
		if prov == "" {
			prov = inferProviderFromURL(rawURL)
		}
		return gitTarget{
			Provider:      prov,
			Owner:         owner,
			Repo:          repoName,
			CloneURL:      rawURL,
			OriginURL:     sanitizeGitURL(rawURL),
			DefaultBranch: "main",
			Registered:    false,
		}, nil
	}

	return gitTarget{}, fmt.Errorf("git org or repo %q/%q is not connected in Repos & Orgs", owner, repoName)
}

func (s *Server) defaultCloneURL(provider, owner, repoName, baseURL string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "github":
		return fmt.Sprintf("https://github.com/%s/%s.git", owner, repoName)
	case "artifacts":
		acct := s.resolveCloudflareAccountID()
		if acct == "" {
			return ""
		}
		return fmt.Sprintf("https://%s.artifacts.cloudflare.net/git/%s/%s.git", acct, owner, repoName)
	case "git":
		b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if b == "" {
			return ""
		}
		return fmt.Sprintf("%s/%s/%s.git", b, owner, repoName)
	default:
		return ""
	}
}

func parseGitProxyPath(urlPath, queryProvider string) (providerHint, owner, repoName, suffix string, ok bool) {
	trimmed := strings.TrimPrefix(urlPath, "/git/")
	if trimmed == "" || trimmed == urlPath {
		return "", "", "", "", false
	}
	if strings.HasPrefix(trimmed, "_/") {
		rest := strings.TrimPrefix(trimmed, "_/")
		parts := strings.SplitN(rest, "/", 4)
		if len(parts) < 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return "", "", "", "", false
		}
		providerHint = strings.ToLower(parts[0])
		owner = parts[1]
		repoName = strings.TrimSuffix(parts[2], ".git")
		if len(parts) == 4 {
			suffix = parts[3]
		}
		return providerHint, owner, repoName, suffix, true
	}
	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", "", false
	}
	providerHint = strings.ToLower(strings.TrimSpace(queryProvider))
	owner = parts[0]
	repoName = strings.TrimSuffix(parts[1], ".git")
	if len(parts) == 3 {
		suffix = parts[2]
	}
	return providerHint, owner, repoName, suffix, true
}

func formatGitAuthHeader(provider, token string) string {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return ""
	}
	if strings.HasPrefix(tok, "Bearer ") || strings.HasPrefix(tok, "Basic ") {
		return tok
	}
	if strings.Contains(tok, ":") {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(tok))
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "github":
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	default:
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("oauth2:"+tok))
	}
}

func (s *Server) handleGitProxy(w http.ResponseWriter, r *http.Request) {
	if s.getGitStore() == nil {
		http.Error(w, "database not configured", http.StatusServiceUnavailable)
		return
	}
	providerHint, owner, repoName, suffix, ok := parseGitProxyPath(r.URL.Path, r.URL.Query().Get("provider"))
	if !ok {
		http.Error(w, "invalid git path", http.StatusBadRequest)
		return
	}
	target, err := s.resolveGitTarget(r.Context(), providerHint, owner, repoName, "")
	if err != nil || !target.Registered {
		http.Error(w, "repo or org not connected in Flockr Repos & Orgs", http.StatusForbidden)
		return
	}

	writes := r.URL.Query().Get("service") == "git-receive-pack" || strings.HasSuffix(strings.TrimRight(suffix, "/"), "git-receive-pack")
	if repo, ok := readOnlyTarget(target); ok && writes {
		http.Error(w, repo.refusal(), http.StatusForbidden)
		return
	}

	var upstreamBase string
	var authHeader string

	switch target.Provider {
	case "artifacts":
		acctID := extractAccountIDFromArtifactsURL(target.CloneURL)
		if acctID == "" {
			acctID = s.resolveCloudflareAccountID()
		}
		if acctID == "" {
			http.Error(w, "CLOUDFLARE_ACCOUNT_ID is not configured", http.StatusServiceUnavailable)
			return
		}
		ac := s.newArtifactsClient(acctID, target.SecretName)
		scope := "read"
		if writes {
			scope = "write"
		}
		tok, terr := ac.IssueToken(r.Context(), target.Owner, target.Repo, scope, 900)
		if terr != nil {
			http.Error(w, fmt.Sprintf("artifacts token error: %v", terr), http.StatusBadGateway)
			return
		}
		if strings.TrimSpace(s.artifactsGitBaseURL) != "" {
			upstreamBase = fmt.Sprintf("%s/git/%s/%s.git", strings.TrimRight(s.artifactsGitBaseURL, "/"), target.Owner, target.Repo)
		} else if target.CloneURL != "" {
			upstreamBase = strings.TrimRight(target.CloneURL, "/")
		} else {
			upstreamBase = ac.RemoteURL(target.Owner, target.Repo)
		}
		authHeader = "Bearer " + tok.Plaintext

	case "github":
		if strings.TrimSpace(s.githubGitBaseURL) != "" {
			upstreamBase = fmt.Sprintf("%s/%s/%s.git", strings.TrimRight(s.githubGitBaseURL, "/"), target.Owner, target.Repo)
		} else if target.CloneURL != "" {
			upstreamBase = strings.TrimRight(target.CloneURL, "/")
		} else {
			upstreamBase = fmt.Sprintf("https://github.com/%s/%s.git", target.Owner, target.Repo)
		}
		authHeader = formatGitAuthHeader("github", s.resolveSecretValue(target.SecretName))

	default:
		if strings.TrimSpace(target.CloneURL) == "" {
			http.Error(w, "git remote has no clone_url or base_url", http.StatusBadGateway)
			return
		}
		upstreamBase = strings.TrimRight(target.CloneURL, "/")
		authHeader = formatGitAuthHeader("git", s.resolveSecretValue(target.SecretName))
	}

	upstreamURL, err := url.Parse(upstreamBase)
	if err != nil || upstreamURL.Scheme == "" || upstreamURL.Host == "" {
		http.Error(w, "invalid upstream git URL", http.StatusBadGateway)
		return
	}
	upstreamPath := strings.TrimRight(upstreamURL.Path, "/")
	if suffix != "" {
		upstreamPath = upstreamPath + "/" + strings.TrimLeft(suffix, "/")
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = upstreamURL.Scheme
			pr.Out.URL.Host = upstreamURL.Host
			pr.Out.URL.Path = upstreamPath
			pr.Out.URL.RawPath = ""
			q := pr.In.URL.Query()
			q.Del("provider")
			pr.Out.URL.RawQuery = q.Encode()
			pr.Out.Host = upstreamURL.Host
			pr.Out.Header.Del("Authorization")
			if authHeader != "" {
				pr.Out.Header.Set("Authorization", authHeader)
			}
		},
	}
	proxy.ServeHTTP(w, r)
}

func runHostGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	fullArgs := []string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
	if dir != "" {
		fullArgs = append(fullArgs, "-C", dir)
	}
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (s *Server) listRemoteBranches(ctx context.Context, owner, repo string) (string, []string, error) {
	target, err := s.resolveGitTarget(ctx, "", owner, repo, "")
	if err != nil {
		return "", nil, err
	}
	proxyURL := s.gitProxyURL(target.Provider, target.Owner, target.Repo)
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, stderr, gerr := runHostGit(runCtx, "", "ls-remote", "--symref", "--heads", proxyURL)
	if gerr != nil {
		return "", nil, fmt.Errorf("git ls-remote failed: %w (%s)", gerr, strings.TrimSpace(stderr+out))
	}
	defaultBranch := target.DefaultBranch
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	seen := map[string]bool{}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "ref: refs/heads/") {
			rest := strings.TrimPrefix(line, "ref: refs/heads/")
			if fields := strings.Fields(rest); len(fields) >= 2 && fields[1] == "HEAD" {
				defaultBranch = fields[0]
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.HasPrefix(fields[1], "refs/heads/") {
			name := strings.TrimPrefix(fields[1], "refs/heads/")
			if name != "" && !seen[name] {
				seen[name] = true
				branches = append(branches, name)
			}
		}
	}
	sort.Strings(branches)
	if !seen[defaultBranch] {
		branches = append([]string{defaultBranch}, branches...)
	}
	return defaultBranch, branches, nil
}

func (s *Server) repoCacheDir() string {
	if strings.TrimSpace(s.repoCacheRoot) != "" {
		return s.repoCacheRoot
	}
	return filepath.Join(os.TempDir(), "flockr-repo-cache")
}

func (s *Server) ensureBareRepoCache(ctx context.Context, target gitTarget, ref string) (string, error) {
	root := s.repoCacheDir()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	cacheKey := sanitizeSlug(target.Provider + "-" + target.Owner + "-" + target.Repo)
	cacheDir := filepath.Join(root, cacheKey+".git")
	mu := s.sandboxKeyMutex("bare-cache-" + cacheKey)
	mu.Lock()
	defer mu.Unlock()

	proxyURL := s.gitProxyURL(target.Provider, target.Owner, target.Repo)
	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	headFile := filepath.Join(cacheDir, "HEAD")
	info, statErr := os.Stat(headFile)
	needsClone := statErr != nil
	if needsClone {
		_ = os.RemoveAll(cacheDir)
		cloneArgs := []string{"clone", "--bare", "--depth", "1"}
		if ref != "" && ref != "HEAD" {
			cloneArgs = append(cloneArgs, "--branch", ref)
		}
		cloneArgs = append(cloneArgs, proxyURL, cacheDir)
		if out, stderr, err := runHostGit(runCtx, "", cloneArgs...); err != nil {
			if ref != "" && ref != "HEAD" {
				_ = os.RemoveAll(cacheDir)
				if out2, stderr2, err2 := runHostGit(runCtx, "", "clone", "--bare", "--depth", "1", proxyURL, cacheDir); err2 != nil {
					return "", fmt.Errorf("git clone --bare failed: %w (%s)", err2, strings.TrimSpace(stderr2+out2))
				}
			} else {
				return "", fmt.Errorf("git clone --bare failed: %w (%s)", err, strings.TrimSpace(stderr+out))
			}
		}
		_, _, _ = runHostGit(runCtx, cacheDir, "remote", "set-url", "origin", target.OriginURL)
		return cacheDir, nil
	}

	stale := time.Since(info.ModTime()) > 30*time.Second
	missingRef := false
	if ref != "" && ref != "HEAD" {
		if _, _, err := runHostGit(runCtx, cacheDir, "rev-parse", "--verify", "--quiet", ref); err != nil {
			missingRef = true
		}
	}
	if stale || missingRef {
		fetchSpec := "+refs/heads/*:refs/heads/*"
		if ref != "" && ref != "HEAD" {
			fetchSpec = fmt.Sprintf("+refs/heads/%s:refs/heads/%s", ref, ref)
		}
		if _, _, err := runHostGit(runCtx, cacheDir, "fetch", "--depth", "1", proxyURL, fetchSpec); err == nil {
			now := time.Now()
			_ = os.Chtimes(headFile, now, now)
		}
		_, _, _ = runHostGit(runCtx, cacheDir, "remote", "set-url", "origin", target.OriginURL)
	}
	return cacheDir, nil
}

func sanitizeSlug(raw string) string {
	var sb strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(raw) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			prevDash = false
		} else if !prevDash && sb.Len() > 0 {
			sb.WriteByte('-')
			prevDash = true
		}
	}
	res := strings.Trim(sb.String(), "-")
	if res == "" {
		return "repo"
	}
	return res
}

func validateRepoRelPath(rawPath string) (string, error) {
	if strings.ContainsRune(rawPath, 0) {
		return "", fmt.Errorf("invalid path")
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", nil
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, "\\", "/"), "/") {
		if seg == ".." {
			return "", fmt.Errorf("path traversal is not allowed")
		}
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(trimmed, "\\", "/")), "/")
	if cleaned == "." {
		return "", nil
	}
	if strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("path traversal is not allowed")
	}
	return cleaned, nil
}

func parseGitLsTreeOutput(raw, subPath string) []RepoTreeEntry {
	entries := []RepoTreeEntry{}
	prefix := ""
	if subPath != "" {
		prefix = strings.Trim(subPath, "/") + "/"
	}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			continue
		}
		meta, filePath, ok := strings.Cut(line, "\t")
		if !ok || filePath == "" {
			continue
		}
		if prefix != "" && !strings.HasPrefix(filePath, prefix) {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 4 {
			continue
		}
		objType := fields[1]
		sizeVal := int64(0)
		if fields[3] != "-" {
			if n, err := strconv.ParseInt(fields[3], 10, 64); err == nil {
				sizeVal = n
			}
		}
		kind := "file"
		if objType == "tree" {
			kind = "dir"
		}
		parts := strings.Split(filePath, "/")
		entries = append(entries, RepoTreeEntry{
			Name: parts[len(parts)-1],
			Path: filePath,
			Type: kind,
			Size: sizeVal,
		})
	}
	return entries
}

func quotePOSIXArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func (s *Server) readRepoTree(ctx context.Context, owner, repo, ref, subPath string) ([]RepoTreeEntry, error) {
	cleanSub, err := validateRepoRelPath(subPath)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveGitTarget(ctx, "", owner, repo, "")
	if err != nil {
		return nil, err
	}
	gitRef := strings.TrimSpace(ref)
	if gitRef == "" {
		gitRef = "HEAD"
	}

	if s.Sandbox != nil && !s.isConfigRepo(target) {
		sbxKey := sandboxKeyForAgent(sqlcgen.ActorsAgent{
			ID:      target.Owner + "-" + target.Repo,
			RepoRef: fmt.Sprintf("%s:%s/%s", target.Provider, target.Owner, target.Repo),
		})
		mu := s.sandboxKeyMutex(sbxKey)
		mu.Lock()
		checkRes, cerr := s.Sandbox.Exec(ctx, sbxKey, "", fmt.Sprintf("test -d %s", quotePOSIXArg("/workspace/"+target.Repo+"/.git")), 15*time.Second)
		ready := cerr == nil && checkRes.ExitCode == 0
		if !ready && cerr == nil {
			if _, cloneErr := s.cloneRepoIntoSandbox(ctx, sbxKey, fmt.Sprintf("%s:%s/%s", target.Provider, target.Owner, target.Repo), target.Owner, target.Repo, ""); cloneErr == nil {
				ready = true
			}
		}
		mu.Unlock()
		if ready {
			cmd := fmt.Sprintf("git -C %s ls-tree -r -t -l %s", quotePOSIXArg("/workspace/"+target.Repo), quotePOSIXArg(gitRef))
			if res, rerr := s.Sandbox.Exec(ctx, sbxKey, "", cmd, 20*time.Second); rerr == nil && res.ExitCode == 0 {
				return parseGitLsTreeOutput(res.Stdout, cleanSub), nil
			}
		}
	}

	cacheDir, err := s.ensureBareRepoCache(ctx, target, gitRef)
	if err != nil {
		return nil, err
	}
	out, stderr, gerr := runHostGit(ctx, cacheDir, "ls-tree", "-r", "-t", "-l", gitRef)
	if gerr != nil {
		if gitRef == "HEAD" {
			if refOut, _, _ := runHostGit(ctx, cacheDir, "show-ref"); strings.TrimSpace(refOut) == "" {
				return []RepoTreeEntry{}, nil
			}
		}
		return nil, fmt.Errorf("git ls-tree failed: %w (%s)", gerr, strings.TrimSpace(stderr+out))
	}
	return parseGitLsTreeOutput(out, cleanSub), nil
}

func (s *Server) readRepoFile(ctx context.Context, owner, repo, ref, rawPath string) (string, string, int64, error) {
	cleanPath, err := validateRepoRelPath(rawPath)
	if err != nil {
		return "", "", 0, err
	}
	if cleanPath == "" {
		return "", "", 0, fmt.Errorf("path is required")
	}
	target, err := s.resolveGitTarget(ctx, "", owner, repo, "")
	if err != nil {
		return "", "", 0, err
	}
	gitRef := strings.TrimSpace(ref)
	if gitRef == "" {
		gitRef = "HEAD"
	}

	if s.Sandbox != nil && !s.isConfigRepo(target) {
		sbxKey := sandboxKeyForAgent(sqlcgen.ActorsAgent{
			ID:      target.Owner + "-" + target.Repo,
			RepoRef: fmt.Sprintf("%s:%s/%s", target.Provider, target.Owner, target.Repo),
		})
		mu := s.sandboxKeyMutex(sbxKey)
		mu.Lock()
		checkRes, cerr := s.Sandbox.Exec(ctx, sbxKey, "", fmt.Sprintf("test -d %s", quotePOSIXArg("/workspace/"+target.Repo+"/.git")), 15*time.Second)
		ready := cerr == nil && checkRes.ExitCode == 0
		if !ready && cerr == nil {
			if _, cloneErr := s.cloneRepoIntoSandbox(ctx, sbxKey, fmt.Sprintf("%s:%s/%s", target.Provider, target.Owner, target.Repo), target.Owner, target.Repo, ""); cloneErr == nil {
				ready = true
			}
		}
		mu.Unlock()
		if ready {
			cmd := fmt.Sprintf("git -C %s show %s", quotePOSIXArg("/workspace/"+target.Repo), quotePOSIXArg(gitRef+":"+cleanPath))
			if res, rerr := s.Sandbox.Exec(ctx, sbxKey, "", cmd, 20*time.Second); rerr == nil && res.ExitCode == 0 {
				return cleanPath, res.Stdout, int64(len(res.Stdout)), nil
			}
		}
	}

	cacheDir, err := s.ensureBareRepoCache(ctx, target, gitRef)
	if err != nil {
		return "", "", 0, err
	}
	out, stderr, gerr := runHostGit(ctx, cacheDir, "show", gitRef+":"+cleanPath)
	if gerr != nil {
		return "", "", 0, fmt.Errorf("file %q not found: %w (%s)", cleanPath, gerr, strings.TrimSpace(stderr))
	}
	return cleanPath, out, int64(len(out)), nil
}
