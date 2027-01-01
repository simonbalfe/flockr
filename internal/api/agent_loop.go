package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/google/uuid"
	"github.com/simonbalfe/flockr/internal/compact"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/codemode"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/docs"
	"github.com/simonbalfe/flockr/pkg/sandbox"
)

const (
	toolOutputHeadLimit          = 3000
	toolOutputTailLimit          = 9000
	batchReadOutputHeadLimit     = 24000
	batchReadOutputTailLimit     = 24000
	defaultSandboxExecTimeoutSec = 60
	maxSandboxExecTimeoutSec     = 300
	maxGrepContextLines          = 10
	maxSpanMsgContentChars       = 1500
	maxHistoryLoadMessages       = 200
)

func truncateHeadTail(s string, headLimit, tailLimit int) string {
	if headLimit < 0 {
		headLimit = 0
	}
	if tailLimit < 0 {
		tailLimit = 0
	}
	totalLimit := headLimit + tailLimit
	if totalLimit <= 0 || len(s) <= totalLimit {
		return s
	}
	headEnd := headLimit
	if headEnd > len(s) {
		headEnd = len(s)
	}
	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}
	tailStart := len(s) - tailLimit
	if tailStart < headEnd {
		tailStart = headEnd
	}
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	omitted := tailStart - headEnd
	if omitted <= 0 {
		return s
	}
	return s[:headEnd] + fmt.Sprintf("\n...[truncated %d chars]...\n", omitted) + s[tailStart:]
}

func truncateToolOutput(s string) string {
	return truncateHeadTail(s, toolOutputHeadLimit, toolOutputTailLimit)
}

func truncateToolOutputForTool(toolName, s string) string {
	if toolName == "sandbox_read_files" {
		return truncateHeadTail(s, batchReadOutputHeadLimit, batchReadOutputTailLimit)
	}
	return truncateToolOutput(s)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func isValidBackgroundJobID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func buildBackgroundCommand(jobID, workdir, command string) string {
	jobDir := "/tmp/.flockr-bg/" + jobID
	logFile := jobDir + "/output.log"
	pidFile := jobDir + "/pid"
	exitFile := jobDir + "/exit_code"
	return fmt.Sprintf(
		"mkdir -p %s; echo $$ > %s; ( %s && cd %s && sh -c %s ) > %s 2>&1; printf '%%s\\n' $? > %s",
		shellQuote(jobDir),
		shellQuote(pidFile),
		sandboxNPMPathExport,
		shellQuote(workdir),
		shellQuote(command),
		shellQuote(logFile),
		shellQuote(exitFile),
	)
}

func buildSandboxGrepCommand(baseDir, dir, pattern, glob string, caseInsensitive bool, contextLines int) string {
	if contextLines < 0 {
		contextLines = 0
	}
	if contextLines > maxGrepContextLines {
		contextLines = maxGrepContextLines
	}
	lineLimit := 60
	if contextLines > 0 {
		lineLimit = 60 * (1 + contextLines)
		if lineLimit > 200 {
			lineLimit = 200
		}
	}
	rgFlags := []string{"-n", "--max-count", "5", "--glob", "'!node_modules/**'", "--glob", "'!.git/**'", "--glob", "'!dist/**'"}
	grepFlags := []string{"-rn", "--exclude-dir=node_modules", "--exclude-dir=.git", "--exclude-dir=dist"}
	if caseInsensitive {
		rgFlags = append(rgFlags, "-i")
		grepFlags = append(grepFlags, "-i")
	}
	if contextLines > 0 {
		cFlag := fmt.Sprintf("-C %d", contextLines)
		rgFlags = append(rgFlags, cFlag)
		grepFlags = append(grepFlags, cFlag)
	}
	if strings.TrimSpace(glob) != "" {
		g := strings.TrimSpace(glob)
		rgFlags = append(rgFlags, "--glob", shellQuote(g))
		if strings.HasPrefix(g, "!") {
			grepFlags = append(grepFlags, "--exclude="+shellQuote(strings.TrimPrefix(g, "!")))
		} else {
			grepFlags = append(grepFlags, "--include="+shellQuote(g))
		}
	}
	qPat := shellQuote(pattern)
	qDir := shellQuote(dir)
	return fmt.Sprintf(
		"cd %s && if command -v rg >/dev/null 2>&1; then rg %s -- %s %s | head -n %d; else grep %s -- %s %s | head -n %d; fi",
		shellQuote(baseDir),
		strings.Join(rgFlags, " "),
		qPat,
		qDir,
		lineLimit,
		strings.Join(grepFlags, " "),
		qPat,
		qDir,
		lineLimit,
	)
}

type fileEditOp struct {
	OldText    string
	NewText    string
	ReplaceAll bool
}

func applyFileEdits(path, content string, ops []fileEditOp) (string, int, error) {
	if len(ops) == 0 {
		return "", 0, fmt.Errorf("old_text or edits is required")
	}
	working := content
	totalReplacements := 0
	multi := len(ops) > 1
	for i, op := range ops {
		prefix := ""
		if multi {
			prefix = fmt.Sprintf("edit %d/%d: ", i+1, len(ops))
		}
		if op.OldText == "" {
			return "", 0, fmt.Errorf("%sold_text is required", prefix)
		}
		count := strings.Count(working, op.OldText)
		if count == 0 {
			return "", 0, fmt.Errorf("%sold_text not found in %s (re-read the exact lines with sandbox_read_file)", prefix, path)
		}
		if count > 1 && !op.ReplaceAll {
			return "", 0, fmt.Errorf("%sold_text matched %d places in %s (include more surrounding lines to make it unique, or set replace_all=true)", prefix, count, path)
		}
		if op.ReplaceAll {
			working = strings.ReplaceAll(working, op.OldText, op.NewText)
			totalReplacements += count
		} else {
			working = strings.Replace(working, op.OldText, op.NewText, 1)
			totalReplacements++
		}
	}
	return working, totalReplacements, nil
}

type toolCallBatch struct {
	parallel bool
	startIdx int
	calls    []llm.ToolCall
}

func partitionToolCallBatches(calls []llm.ToolCall, isParallel func(string) bool) []toolCallBatch {
	if len(calls) == 0 {
		return nil
	}
	var batches []toolCallBatch
	i := 0
	for i < len(calls) {
		if isParallel(calls[i].Function.Name) {
			j := i + 1
			for j < len(calls) && isParallel(calls[j].Function.Name) {
				j++
			}
			batches = append(batches, toolCallBatch{
				parallel: j-i > 1,
				startIdx: i,
				calls:    calls[i:j],
			})
			i = j
			continue
		}
		batches = append(batches, toolCallBatch{
			parallel: false,
			startIdx: i,
			calls:    calls[i : i+1],
		})
		i++
	}
	return batches
}

func assistantToolTurn(resp llm.ChatResponse) llm.ChatMessage {
	msg := llm.ChatMessage{Role: "assistant", ToolCalls: resp.ToolCalls, Reasoning: resp.Reasoning}
	if len(resp.Reasoning) > 0 {
		msg.Content = resp.Content
	}
	return msg
}

func buildSpanMessagesSnapshot(chatMsgs []llm.ChatMessage, prevIdx int) []llm.ChatMessage {
	if prevIdx < 0 || prevIdx > len(chatMsgs) {
		prevIdx = 0
	}
	capLen := len(chatMsgs) - prevIdx
	if prevIdx > 0 {
		capLen++
	}
	out := make([]llm.ChatMessage, 0, capLen)
	if prevIdx > 0 {
		out = append(out, llm.ChatMessage{
			Role:    "system",
			Content: fmt.Sprintf("[%d earlier messages omitted; see previous step spans]", prevIdx),
		})
	}
	for _, m := range chatMsgs[prevIdx:] {
		cp := m
		cp.Reasoning = nil
		if len(cp.Content) > maxSpanMsgContentChars {
			cp.Content = truncateHeadTail(cp.Content, 500, 1000)
		}
		out = append(out, cp)
	}
	return out
}

func shouldInvalidateSandboxOnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"sbx exec failed",
		"sbx create failed",
		"sbx detached exec failed",
		"404",
		"502",
		"503",
		"no such file or directory",
		"connection refused",
		"sandbox",
		"container",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func parseRepoRefWithBranch(repoRef string) (string, string, string) {
	spec := parseRepoRefSpec(repoRef)
	return spec.Owner, spec.Repo, spec.Branch
}

func parseRepoRef(repoRef string) (string, string) {
	owner, repo, _ := parseRepoRefWithBranch(repoRef)
	return owner, repo
}

func repoNameForAgent(agent sqlcgen.ActorsAgent) string {
	_, repo := parseRepoRef(agent.RepoRef)
	return repo
}

func gitAuthorEmail() string {
	if v := strings.TrimSpace(os.Getenv("FLOCKR_GIT_AUTHOR_EMAIL")); v != "" {
		return v
	}
	return "flockr-agent@local"
}

func sandboxKeyForAgent(agent sqlcgen.ActorsAgent) string {
	ref := strings.TrimSpace(agent.RepoRef)
	if ref == "" {
		return agent.ID
	}
	lower := strings.ToLower(ref)
	switch {
	case strings.HasPrefix(lower, "github:"):
		lower = lower[len("github:"):]
	case strings.HasPrefix(lower, "artifacts:"):
		lower = lower[len("artifacts:"):]
	case strings.HasPrefix(lower, "cf:"):
		lower = lower[len("cf:"):]
	case strings.HasPrefix(lower, "git:"):
		lower = lower[len("git:"):]
	case strings.HasPrefix(lower, "https://"):
		lower = lower[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		lower = lower[len("http://"):]
	}
	lower = strings.TrimSuffix(lower, ".git")
	var sb strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			prevDash = false
		} else if !prevDash && sb.Len() > 0 {
			sb.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(sb.String(), "-")
	if slug == "" {
		return agent.ID
	}
	const maxSlugLen = 35
	if len(slug) > maxSlugLen {
		slug = strings.TrimRight(slug[:maxSlugLen], "-")
	}
	if slug == "" {
		return agent.ID
	}
	return "repo-" + slug
}

func resolveSandboxPath(agent sqlcgen.ActorsAgent, rawPath string) string {
	repoName := repoNameForAgent(agent)
	p := strings.TrimSpace(rawPath)
	if repoName == "" {
		p = strings.TrimPrefix(p, "/")
		p = strings.TrimPrefix(p, "workspace/")
		return p
	}
	if p == "" || p == "." {
		return repoName
	}
	if strings.HasPrefix(p, "/workspace/") || p == "/workspace" || strings.HasPrefix(p, "/tmp/") || strings.HasPrefix(p, "/root/") {
		return filepath.Clean(p)
	}
	clean := strings.TrimPrefix(filepath.Clean("/"+p), "/")
	clean = strings.TrimPrefix(clean, "workspace/")
	if clean == "" || clean == "." || clean == "workspace" {
		return repoName
	}
	if clean == repoName || strings.HasPrefix(clean, repoName+"/") {
		return clean
	}
	return repoName + "/" + clean
}

func sandboxBaseAndRelDir(agent sqlcgen.ActorsAgent, rawPath string) (string, string) {
	repoName := repoNameForAgent(agent)
	p := strings.TrimSpace(rawPath)
	if repoName == "" {
		dir := strings.TrimPrefix(p, "/")
		dir = strings.TrimPrefix(dir, "workspace/")
		if dir == "" || dir == "workspace" {
			dir = "."
		}
		return "/workspace", dir
	}
	base := "/workspace/" + repoName
	if p == "" || p == "." {
		return base, "."
	}
	if strings.HasPrefix(p, "/workspace/") {
		rel := strings.TrimPrefix(filepath.Clean(p), "/workspace/")
		if rel == repoName {
			return base, "."
		}
		if strings.HasPrefix(rel, repoName+"/") {
			return base, strings.TrimPrefix(rel, repoName+"/")
		}
		return "/workspace", rel
	}
	if p == "/workspace" {
		return "/workspace", "."
	}
	if strings.HasPrefix(p, "/") {
		return "/workspace", filepath.Clean(p)
	}
	clean := strings.TrimPrefix(filepath.Clean("/"+p), "/")
	clean = strings.TrimPrefix(clean, "workspace/")
	if clean == "" || clean == "." || clean == repoName {
		return base, "."
	}
	if strings.HasPrefix(clean, repoName+"/") {
		return base, strings.TrimPrefix(clean, repoName+"/")
	}
	return base, clean
}

type hostDirSyncer interface {
	CopyDirIn(ctx context.Context, botID, localDir, remoteRelPath string) error
	CopyDirOut(ctx context.Context, botID, remoteRelPath, localDir string) error
}

func (s *Server) copyDirIntoSandbox(ctx context.Context, sbxKey, localDir, repo string) (string, error) {
	if syncer, ok := s.Sandbox.(hostDirSyncer); ok {
		if err := syncer.CopyDirIn(ctx, sbxKey, localDir, repo); err != nil {
			return "", err
		}
		return sbxKey, nil
	}
	if sbxProv, ok := s.Sandbox.(*sandbox.SBXProvider); ok {
		sbxName, serr := sbxProv.EnsureSandboxName(ctx, sbxKey)
		if serr != nil {
			return "", serr
		}
		_, _ = s.Sandbox.Exec(ctx, sbxKey, "", fmt.Sprintf("mkdir -p /workspace && rm -rf %s", quotePOSIXArg("/workspace/"+repo)), 30*time.Second)
		cpCmd := exec.CommandContext(ctx, "sbx", "cp", localDir, fmt.Sprintf("%s:/workspace/%s", sbxName, repo))
		if out, cerr := cpCmd.CombinedOutput(); cerr != nil {
			return "", fmt.Errorf("sbx cp failed: %w (%s)", cerr, strings.TrimSpace(string(out)))
		}
		return sbxName, nil
	}
	return "", nil
}

func (s *Server) copyDirOutOfSandbox(ctx context.Context, sbxKey, repo, localDir string) error {
	if syncer, ok := s.Sandbox.(hostDirSyncer); ok {
		return syncer.CopyDirOut(ctx, sbxKey, repo, localDir)
	}
	if sbxProv, ok := s.Sandbox.(*sandbox.SBXProvider); ok {
		sbxName, serr := sbxProv.EnsureSandboxName(ctx, sbxKey)
		if serr != nil {
			return serr
		}
		cpCmd := exec.CommandContext(ctx, "sbx", "cp", fmt.Sprintf("%s:/workspace/%s", sbxName, repo), localDir)
		if out, cerr := cpCmd.CombinedOutput(); cerr != nil {
			return fmt.Errorf("sbx cp out failed: %w (%s)", cerr, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return fmt.Errorf("host-brokered git sync requires sbx or hostDirSyncer provider")
}

func (s *Server) resolveTargetFromToolArgs(ctx context.Context, rawRef, owner, repo, fallbackRef string) (gitTarget, string, error) {
	ref := strings.TrimSpace(rawRef)
	owner = strings.TrimSpace(owner)
	repo = strings.TrimSuffix(strings.TrimSpace(repo), ".git")
	if ref == "" && owner == "" && repo == "" {
		ref = strings.TrimSpace(fallbackRef)
	}
	spec := parseRepoRefSpec(ref)
	if owner == "" {
		owner = spec.Owner
	}
	if repo == "" {
		repo = spec.Repo
	}
	if repo == "" {
		return gitTarget{}, "", fmt.Errorf("ref (e.g. artifacts:private/flockr, github:owner/repo, or https://...) or owner and repo are required")
	}
	target, err := s.resolveGitTarget(ctx, spec.Provider, owner, repo, spec.RawURL)
	if err != nil {
		return gitTarget{}, "", err
	}
	return target, spec.Branch, nil
}

func (s *Server) hostTransportURL(target gitTarget) string {
	if target.Registered {
		return s.gitProxyURL(target.Provider, target.Owner, target.Repo)
	}
	return target.CloneURL
}

func (s *Server) dockerTransportURL(target gitTarget) string {
	if !target.Registered {
		return target.CloneURL
	}
	proxyHost := strings.TrimSpace(os.Getenv("FLOCKR_GIT_PROXY_HOST"))
	if proxyHost == "" {
		proxyHost = "host.docker.internal:" + s.localServerPort()
	}
	if target.Provider == "github" || target.Provider == "artifacts" || target.Provider == "git" {
		return fmt.Sprintf("http://%s/git/_/%s/%s/%s.git", proxyHost, target.Provider, target.Owner, target.Repo)
	}
	return fmt.Sprintf("http://%s/git/%s/%s.git", proxyHost, target.Owner, target.Repo)
}

func stripLeadingYAMLFrontmatter(content string) string {
	trimmed := strings.TrimPrefix(content, "\xef\xbb\xbf")
	if !strings.HasPrefix(trimmed, "---\n") && !strings.HasPrefix(trimmed, "---\r\n") {
		return content
	}
	rest := strings.TrimPrefix(trimmed, "---\r\n")
	if rest == trimmed {
		rest = strings.TrimPrefix(trimmed, "---\n")
	}
	lines := strings.Split(rest, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			return strings.TrimLeft(strings.Join(lines[i+1:], "\n"), "\r\n")
		}
	}
	return content
}

func materializeRulesyncAgentsMD(repoDir string) {
	agentsPath := filepath.Join(repoDir, "AGENTS.md")
	if _, err := os.Stat(agentsPath); err == nil {
		return
	}
	overviewPath := filepath.Join(repoDir, ".rulesync", "rules", "overview.md")
	raw, err := os.ReadFile(overviewPath)
	if err != nil {
		return
	}
	body := stripLeadingYAMLFrontmatter(string(raw))
	if strings.TrimSpace(body) == "" {
		return
	}
	_ = os.WriteFile(agentsPath, []byte(body), 0o644)
}

func (s *Server) cloneRepoIntoSandbox(ctx context.Context, sbxKey, rawRef, owner, repo, branch string) (string, error) {
	return s.cloneRepoIntoSandboxWithOpts(ctx, sbxKey, rawRef, owner, repo, branch, depsCacheOptions{})
}

func (s *Server) cloneRepoIntoSandboxWithOpts(ctx context.Context, sbxKey, rawRef, owner, repo, branch string, opts depsCacheOptions) (string, error) {
	if s.Sandbox == nil {
		return "", fmt.Errorf("sandbox provider is not configured")
	}
	target, refBranch, err := s.resolveTargetFromToolArgs(ctx, rawRef, owner, repo, "")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(branch) == "" {
		branch = refBranch
	}
	branch = strings.TrimSpace(branch)

	tmpDir, err := os.MkdirTemp("", "flockr-clone-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	localRepoDir := filepath.Join(tmpDir, target.Repo)
	transportURL := s.hostTransportURL(target)

	cloneArgs := []string{"clone", "--depth", "1"}
	if branch != "" {
		cloneArgs = append(cloneArgs, "--branch", branch)
	}
	cloneArgs = append(cloneArgs, transportURL, localRepoDir)
	if out, stderr, gerr := runHostGit(ctx, "", cloneArgs...); gerr != nil {
		if branch != "" {
			_ = os.RemoveAll(localRepoDir)
			if out2, stderr2, gerr2 := runHostGit(ctx, "", "clone", "--depth", "1", transportURL, localRepoDir); gerr2 != nil {
				return "", fmt.Errorf("host git clone failed: %w (%s)", gerr2, strings.TrimSpace(stderr2+out2))
			}
			_, _, _ = runHostGit(ctx, localRepoDir, "checkout", "-B", branch)
		} else {
			return "", fmt.Errorf("host git clone failed: %w (%s)", gerr, strings.TrimSpace(stderr+out))
		}
	}
	_, _, _ = runHostGit(ctx, localRepoDir, "remote", "set-url", "origin", target.OriginURL)
	_, _, _ = runHostGit(ctx, localRepoDir, "config", "user.name", "Flockr Agent")
	_, _, _ = runHostGit(ctx, localRepoDir, "config", "user.email", gitAuthorEmail())
	materializeRulesyncAgentsMD(localRepoDir)

	if sbxName, err := s.copyDirIntoSandbox(ctx, sbxKey, localRepoDir, target.Repo); err != nil {
		return "", err
	} else if sbxName != "" {
		toolsSuffix := s.ensureBaseToolsInSandbox(ctx, sbxKey)
		goSuffix := s.ensureGoToolchainInSandbox(ctx, sbxKey, localRepoDir)
		cacheRes := s.restoreOrBootstrapNodeDeps(ctx, sbxKey, target, localRepoDir, opts)
		return fmt.Sprintf("cloned %s:%s/%s into /workspace/%s in %s (zero tokens in sandbox%s%s%s)", target.Provider, target.Owner, target.Repo, target.Repo, sbxName, toolsSuffix, goSuffix, formatDepsCacheSuffix(cacheRes)), nil
	}

	cloneURL := s.dockerTransportURL(target)
	branchFlag := ""
	if branch != "" {
		branchFlag = fmt.Sprintf("--branch %s ", quotePOSIXArg(branch))
	}
	cloneCmd := fmt.Sprintf("rm -rf %s && (git clone --depth 1 %s%s %s || (git clone --depth 1 %s %s && git -C %s checkout -B %s)) && git -C %s remote set-url origin %s && git -C %s config user.name 'Flockr Agent' && git -C %s config user.email %s",
		quotePOSIXArg(target.Repo),
		branchFlag,
		quotePOSIXArg(cloneURL),
		quotePOSIXArg(target.Repo),
		quotePOSIXArg(cloneURL),
		quotePOSIXArg(target.Repo),
		quotePOSIXArg(target.Repo),
		quotePOSIXArg(branch),
		quotePOSIXArg(target.Repo),
		quotePOSIXArg(target.OriginURL),
		quotePOSIXArg(target.Repo),
		quotePOSIXArg(target.Repo),
		quotePOSIXArg(gitAuthorEmail()),
	)
	if branch == "" {
		cloneCmd = fmt.Sprintf("rm -rf %s && git clone --depth 1 %s %s && git -C %s remote set-url origin %s && git -C %s config user.name 'Flockr Agent' && git -C %s config user.email %s",
			quotePOSIXArg(target.Repo),
			quotePOSIXArg(cloneURL),
			quotePOSIXArg(target.Repo),
			quotePOSIXArg(target.Repo),
			quotePOSIXArg(target.OriginURL),
			quotePOSIXArg(target.Repo),
			quotePOSIXArg(target.Repo),
			quotePOSIXArg(gitAuthorEmail()),
		)
	}
	res, err := s.Sandbox.Exec(ctx, sbxKey, "", cloneCmd, 90*time.Second)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("git clone failed (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	toolsSuffix := s.ensureBaseToolsInSandbox(ctx, sbxKey)
	goSuffix := s.ensureGoToolchainInSandbox(ctx, sbxKey, localRepoDir)
	cacheRes := s.restoreOrBootstrapNodeDeps(ctx, sbxKey, target, localRepoDir, opts)
	return fmt.Sprintf("cloned %s:%s/%s into /workspace/%s (zero tokens in sandbox%s%s%s)", target.Provider, target.Owner, target.Repo, target.Repo, toolsSuffix, goSuffix, formatDepsCacheSuffix(cacheRes)), nil
}

func (s *Server) fetchRepoInSandbox(ctx context.Context, sbxKey, rawRef, owner, repo, branch string, checkout, rebase bool) (string, error) {
	if s.Sandbox == nil {
		return "", fmt.Errorf("sandbox provider is not configured")
	}
	target, refBranch, err := s.resolveTargetFromToolArgs(ctx, rawRef, owner, repo, "")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(branch) == "" {
		branch = refBranch
	}
	branch = strings.TrimSpace(branch)

	tmpDir, err := os.MkdirTemp("", "flockr-fetch-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	localRepoDir := filepath.Join(tmpDir, target.Repo)
	stashID := s.preserveNodeModules(ctx, sbxKey, target.Repo)
	defer s.restoreNodeModules(ctx, sbxKey, target.Repo, stashID)
	if err := s.copyDirOutOfSandbox(ctx, sbxKey, target.Repo, localRepoDir); err != nil {
		return "", err
	}

	transportURL := s.hostTransportURL(target)
	_, _, _ = runHostGit(ctx, localRepoDir, "remote", "set-url", "origin", transportURL)
	defer func() {
		_, _, _ = runHostGit(ctx, localRepoDir, "remote", "set-url", "origin", target.OriginURL)
	}()

	if branch != "" {
		spec := fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", branch, branch)
		if out, stderr, ferr := runHostGit(ctx, localRepoDir, "fetch", "--depth", "1", "origin", spec); ferr != nil {
			return "", fmt.Errorf("git fetch %s failed: %w (%s)", branch, ferr, strings.TrimSpace(stderr+out))
		}
		if checkout {
			if out, stderr, cerr := runHostGit(ctx, localRepoDir, "checkout", "-B", branch, "origin/"+branch); cerr != nil {
				return "", fmt.Errorf("git checkout %s failed: %w (%s)", branch, cerr, strings.TrimSpace(stderr+out))
			}
		} else if rebase {
			if out, stderr, rerr := runHostGit(ctx, localRepoDir, "rebase", "origin/"+branch); rerr != nil {
				return "", fmt.Errorf("git rebase origin/%s failed: %w (%s)", branch, rerr, strings.TrimSpace(stderr+out))
			}
		}
	} else {
		if out, stderr, ferr := runHostGit(ctx, localRepoDir, "fetch", "--depth", "1", "origin"); ferr != nil {
			return "", fmt.Errorf("git fetch origin failed: %w (%s)", ferr, strings.TrimSpace(stderr+out))
		}
		if rebase {
			curOut, _, _ := runHostGit(ctx, localRepoDir, "rev-parse", "--abbrev-ref", "HEAD")
			curBranch := strings.TrimSpace(curOut)
			if curBranch != "" && curBranch != "HEAD" {
				if out, stderr, rerr := runHostGit(ctx, localRepoDir, "rebase", "origin/"+curBranch); rerr != nil {
					return "", fmt.Errorf("git rebase origin/%s failed: %w (%s)", curBranch, rerr, strings.TrimSpace(stderr+out))
				}
			}
		}
	}

	_, _, _ = runHostGit(ctx, localRepoDir, "remote", "set-url", "origin", target.OriginURL)
	if _, err := s.copyDirIntoSandbox(ctx, sbxKey, localRepoDir, target.Repo); err != nil {
		return "", err
	}
	headOut, _, _ := runHostGit(ctx, localRepoDir, "rev-parse", "--short", "HEAD")
	brOut, _, _ := runHostGit(ctx, localRepoDir, "rev-parse", "--abbrev-ref", "HEAD")
	return fmt.Sprintf("fetched %s:%s/%s (branch=%s, head=%s, zero tokens in sandbox)", target.Provider, target.Owner, target.Repo, strings.TrimSpace(brOut), strings.TrimSpace(headOut)), nil
}

func (s *Server) pushRepoFromSandbox(ctx context.Context, sbxKey, rawRef, owner, repo, branch, commitMessage string, force bool) (gitTarget, string, string, string, error) {
	if s.Sandbox == nil {
		return gitTarget{}, "", "", "", fmt.Errorf("sandbox provider is not configured")
	}
	target, refBranch, err := s.resolveTargetFromToolArgs(ctx, rawRef, owner, repo, "")
	if err != nil {
		return gitTarget{}, "", "", "", err
	}
	if strings.TrimSpace(branch) == "" {
		branch = refBranch
	}
	branch = strings.TrimSpace(branch)

	tmpDir, err := os.MkdirTemp("", "flockr-push-*")
	if err != nil {
		return gitTarget{}, "", "", "", err
	}
	defer os.RemoveAll(tmpDir)
	localRepoDir := filepath.Join(tmpDir, target.Repo)
	stashID := s.preserveNodeModules(ctx, sbxKey, target.Repo)
	defer s.restoreNodeModules(ctx, sbxKey, target.Repo, stashID)
	if err := s.copyDirOutOfSandbox(ctx, sbxKey, target.Repo, localRepoDir); err != nil {
		return gitTarget{}, "", "", "", err
	}

	_, _, _ = runHostGit(ctx, localRepoDir, "config", "user.name", "Flockr Agent")
	_, _, _ = runHostGit(ctx, localRepoDir, "config", "user.email", gitAuthorEmail())

	if branch == "" {
		brOut, _, berr := runHostGit(ctx, localRepoDir, "rev-parse", "--abbrev-ref", "HEAD")
		if berr != nil || strings.TrimSpace(brOut) == "" || strings.TrimSpace(brOut) == "HEAD" {
			return gitTarget{}, "", "", "", fmt.Errorf("branch is required (sandbox repo is in detached HEAD state)")
		}
		branch = strings.TrimSpace(brOut)
	} else {
		curOut, _, _ := runHostGit(ctx, localRepoDir, "rev-parse", "--abbrev-ref", "HEAD")
		if strings.TrimSpace(curOut) != branch {
			if out, stderr, cerr := runHostGit(ctx, localRepoDir, "checkout", "-B", branch); cerr != nil {
				return gitTarget{}, "", "", "", fmt.Errorf("git checkout -B %s failed: %w (%s)", branch, cerr, strings.TrimSpace(stderr+out))
			}
		}
	}

	committed := false
	note := ""
	statusOut, _, _ := runHostGit(ctx, localRepoDir, "status", "--porcelain")
	if strings.TrimSpace(statusOut) != "" {
		if strings.TrimSpace(commitMessage) != "" {
			if out, stderr, aerr := runHostGit(ctx, localRepoDir, "add", "-A"); aerr != nil {
				return gitTarget{}, "", "", "", fmt.Errorf("git add failed: %w (%s)", aerr, strings.TrimSpace(stderr+out))
			}
			if out, stderr, cerr := runHostGit(ctx, localRepoDir, "commit", "-m", strings.TrimSpace(commitMessage)); cerr != nil {
				return gitTarget{}, "", "", "", fmt.Errorf("git commit failed: %w (%s)", cerr, strings.TrimSpace(stderr+out))
			}
			committed = true
		} else {
			note = " (uncommitted working tree changes were left unstaged; pass commit_message or commit in sandbox first)"
		}
	}

	dest := target
	if repo, ok := readOnlyTarget(target); ok {
		if dest, err = s.reviewTarget(ctx, repo, target, localRepoDir, branch); err != nil {
			return gitTarget{}, "", "", "", err
		}
	}
	transportURL := s.hostTransportURL(dest)
	_, _, _ = runHostGit(ctx, localRepoDir, "remote", "set-url", "origin", transportURL)
	_, _, _ = runHostGit(ctx, localRepoDir, "fetch", "origin", branch)

	pushArgs := []string{"push", "-u", "origin", branch}
	if force {
		pushArgs = append(pushArgs, "--force-with-lease")
	}
	if out, stderr, perr := runHostGit(ctx, localRepoDir, pushArgs...); perr != nil {
		if force {
			if out2, stderr2, perr2 := runHostGit(ctx, localRepoDir, "push", "-u", "origin", branch, "--force"); perr2 != nil {
				return gitTarget{}, "", "", "", fmt.Errorf("git push failed: %w (%s / %s)", perr2, strings.TrimSpace(stderr+out), strings.TrimSpace(stderr2+out2))
			}
		} else {
			return gitTarget{}, "", "", "", fmt.Errorf("git push failed: %w (%s)", perr, strings.TrimSpace(stderr+out))
		}
	}

	_, _, _ = runHostGit(ctx, localRepoDir, "remote", "set-url", "origin", target.OriginURL)
	if committed {
		_, _ = s.copyDirIntoSandbox(ctx, sbxKey, localRepoDir, target.Repo)
	}
	shaOut, _, _ := runHostGit(ctx, localRepoDir, "rev-parse", "--short", "HEAD")
	return dest, branch, strings.TrimSpace(shaOut), note, nil
}

func (s *Server) reviewTarget(ctx context.Context, repo readOnlyRepo, source gitTarget, dir, branch string) (gitTarget, error) {
	if repo.Review == "" || branch == source.DefaultBranch {
		return gitTarget{}, errors.New(repo.refusal())
	}
	dest, _, err := s.resolveTargetFromToolArgs(ctx, repo.Review, "", "", "")
	if err != nil {
		return gitTarget{}, fmt.Errorf("private review repo %s: %w", repo.Review, err)
	}
	if _, public := readOnlyTarget(dest); public || !dest.Registered {
		return gitTarget{}, errors.New(repo.refusal())
	}
	fetch := []string{"fetch", s.hostTransportURL(source), "+refs/heads/" + source.DefaultBranch + ":refs/flockr/base"}
	if shallow, _, _ := runHostGit(ctx, dir, "rev-parse", "--is-shallow-repository"); strings.TrimSpace(shallow) == "true" {
		fetch = append([]string{"fetch", "--unshallow"}, fetch[1:]...)
	}
	if out, stderr, err := runHostGit(ctx, dir, fetch...); err != nil {
		return gitTarget{}, fmt.Errorf("read %s before saving the branch: %w (%s)", repo.fullName(), err, strings.TrimSpace(stderr+out))
	}
	_, _, _ = runHostGit(ctx, dir, "push", s.hostTransportURL(dest), "refs/flockr/base:refs/heads/"+source.DefaultBranch)
	return dest, nil
}

func (s *Server) ensureAgentSandboxReady(ctx context.Context, agent sqlcgen.ActorsAgent) (string, error) {
	if s.Sandbox == nil {
		return "", fmt.Errorf("sandbox provider is not configured")
	}
	sbxKey := sandboxKeyForAgent(agent)
	owner, repo, branch := parseRepoRefWithBranch(agent.RepoRef)
	if s.isSandboxReadyCached(sbxKey, owner, repo, branch) {
		return sbxKey, nil
	}
	mu := s.sandboxKeyMutex(sbxKey)
	mu.Lock()
	defer mu.Unlock()

	if s.isSandboxReadyCached(sbxKey, owner, repo, branch) {
		return sbxKey, nil
	}
	if repo == "" {
		_ = s.ensureBaseToolsInSandbox(ctx, sbxKey)
		s.markSandboxReady(sbxKey, owner, repo, branch)
		return sbxKey, nil
	}

	checkRes, err := s.Sandbox.Exec(ctx, sbxKey, "", fmt.Sprintf("test -d %s", quotePOSIXArg("/workspace/"+repo+"/.git")), 20*time.Second)
	if err != nil {
		s.invalidateSandboxReady(sbxKey)
		return "", err
	}
	if checkRes.ExitCode != 0 {
		if _, err := s.cloneRepoIntoSandbox(ctx, sbxKey, agent.RepoRef, owner, repo, branch); err != nil {
			s.invalidateSandboxReady(sbxKey)
			return "", err
		}
		s.markSandboxReady(sbxKey, owner, repo, branch)
		return sbxKey, nil
	}
	if branch != "" {
		curRes, cerr := s.Sandbox.Exec(ctx, sbxKey, "", fmt.Sprintf("git -C %s rev-parse --abbrev-ref HEAD", quotePOSIXArg("/workspace/"+repo)), 15*time.Second)
		if cerr == nil && curRes.ExitCode == 0 && strings.TrimSpace(curRes.Stdout) == branch {
			s.markSandboxReady(sbxKey, owner, repo, branch)
			return sbxKey, nil
		}
		localCheckout := fmt.Sprintf("git -C %s checkout %s", quotePOSIXArg("/workspace/"+repo), quotePOSIXArg(branch))
		if coRes, coErr := s.Sandbox.Exec(ctx, sbxKey, "", localCheckout, 15*time.Second); coErr != nil || coRes.ExitCode != 0 {
			_, _ = s.fetchRepoInSandbox(ctx, sbxKey, agent.RepoRef, owner, repo, branch, true, false)
		}
	}
	s.markSandboxReady(sbxKey, owner, repo, branch)
	return sbxKey, nil
}

func parseSkillFrontmatter(body, fallbackName string) (string, string) {
	name := fallbackName
	desc := ""
	trimmed := strings.TrimSpace(body)
	if strings.HasPrefix(trimmed, "---") {
		rest := strings.TrimPrefix(trimmed, "---")
		rest = strings.TrimPrefix(rest, "\r")
		rest = strings.TrimPrefix(rest, "\n")
		if end := strings.Index(rest, "\n---"); end >= 0 {
			fm := rest[:end]
			for _, line := range strings.Split(fm, "\n") {
				line = strings.TrimSpace(line)
				if k, v, ok := strings.Cut(line, ":"); ok {
					k = strings.ToLower(strings.TrimSpace(k))
					v = strings.Trim(strings.TrimSpace(v), `"'`)
					switch k {
					case "name":
						if v != "" {
							name = v
						}
					case "description":
						if v != "" {
							desc = v
						}
					}
				}
			}
		}
	}
	if desc == "" {
		for _, line := range strings.Split(trimmed, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line == "---" || strings.HasPrefix(line, "#") {
				continue
			}
			desc = line
			break
		}
	}
	if len(desc) > 180 {
		desc = strings.TrimSpace(desc[:177]) + "..."
	}
	return name, desc
}

func parseSelectedSkills(raw []byte) map[string]bool {
	var list []string
	_ = json.Unmarshal(raw, &list)
	out := map[string]bool{}
	for _, s := range list {
		k := strings.ToLower(strings.TrimSpace(s))
		if strings.HasPrefix(k, "skill:") {
			name := strings.TrimSpace(strings.TrimPrefix(k, "skill:"))
			if name != "" {
				out[name] = true
			}
		}
	}
	return out
}

func buildSkillIndex(docs []sqlcgen.CoreDoc, selectedSkills map[string]bool) string {
	type entry struct {
		category string
		name     string
		path     string
		desc     string
	}
	var entries []entry
	for _, d := range docs {
		if !strings.HasPrefix(d.Path, "skills/") || !strings.HasSuffix(d.Path, "/SKILL.md") {
			continue
		}
		parts := strings.Split(d.Path, "/")
		if len(parts) < 3 {
			continue
		}
		dir := parts[len(parts)-2]
		category := ""
		if len(parts) >= 4 {
			category = parts[1]
		}
		name, desc := parseSkillFrontmatter(d.Body, dir)
		if len(selectedSkills) > 0 &&
			!selectedSkills[strings.ToLower(name)] &&
			!selectedSkills[strings.ToLower(dir)] &&
			(category == "" || !selectedSkills[strings.ToLower(category)]) {
			continue
		}
		entries = append(entries, entry{category: category, name: name, path: d.Path, desc: desc})
	}
	if len(entries) == 0 {
		return ""
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if c := strings.Compare(strings.ToLower(a.category), strings.ToLower(b.category)); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	var sb strings.Builder
	sb.WriteString("Available skills in core.docs (when a skill matches the task, read it via docs_read before proceeding):")
	for _, e := range entries {
		sb.WriteString("\n- ")
		if e.category != "" {
			sb.WriteString("[")
			sb.WriteString(e.category)
			sb.WriteString("] ")
		}
		sb.WriteString(e.name)
		sb.WriteString(" (`")
		sb.WriteString(e.path)
		sb.WriteString("`)")
		if e.desc != "" {
			sb.WriteString(": ")
			sb.WriteString(e.desc)
		}
	}
	return sb.String()
}

func isReadOnlyFlockrTool(name string) bool {
	switch name {
	case "sandbox_read_file", "sandbox_read_files", "sandbox_grep", "sandbox_find", "sandbox_list_files", "sandbox_read_background",
		"docs_read", "docs_list", "codemode_search", "issue_list", "agent_list", "agent_read_messages",
		"github_list_prs", "github_get_pr", "github_list_workflow_runs", "ssh_hosts":
		return true
	default:
		return false
	}
}

func isParallelSafeFlockrTool(name string) bool {
	return isReadOnlyFlockrTool(name) || name == "subagent"
}

func (s *Server) readSandboxFileFormatted(sbxKey string, agent sqlcgen.ActorsAgent, rawPath string, startLine, endLine int) (string, error) {
	p := resolveSandboxPath(agent, rawPath)
	raw, err := s.Sandbox.ReadFile(sbxKey, "", p)
	if err != nil {
		if shouldInvalidateSandboxOnErr(err) {
			s.invalidateSandboxReady(sbxKey)
		}
		return "", err
	}
	lines := strings.Split(raw, "\n")
	if startLine <= 0 {
		startLine = 1
	}
	if endLine <= 0 {
		endLine = len(lines)
	}
	if startLine > len(lines) {
		return fmt.Sprintf("file %s has only %d lines", p, len(lines)), nil
	}
	if endLine > len(lines) {
		endLine = len(lines)
	}
	if endLine-startLine > 500 {
		endLine = startLine + 500
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("FILE: %s (lines %d-%d of %d)\n", p, startLine, endLine, len(lines)))
	for i := startLine; i <= endLine; i++ {
		sb.WriteString(fmt.Sprintf("%d: %s\n", i, lines[i-1]))
	}
	return sb.String(), nil
}

func defaultAllowedIntegrations(sandboxMode, repoRef string, raw []string) []string {
	seen := map[string]bool{}
	excluded := map[string]bool{}
	var out []string
	for _, s := range raw {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if strings.HasPrefix(k, "-") {
			excluded[strings.TrimPrefix(k, "-")] = true
			continue
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		for _, def := range []string{"docs", "inbox"} {
			if !excluded[def] && !seen[def] {
				seen[def] = true
				out = append(out, def)
			}
		}
	}
	for _, def := range []string{"agents", "github"} {
		if !excluded[def] && !seen[def] {
			seen[def] = true
			out = append(out, def)
		}
	}
	needsSandbox := strings.EqualFold(strings.TrimSpace(sandboxMode), "lazy") || strings.TrimSpace(repoRef) != ""
	if needsSandbox && !excluded["sandbox"] && !seen["sandbox"] {
		seen["sandbox"] = true
		out = append(out, "sandbox")
	}
	if out == nil {
		return []string{}
	}
	return out
}

func parseExcludedSet(raw []byte) map[string]bool {
	var list []string
	_ = json.Unmarshal(raw, &list)
	out := map[string]bool{}
	for _, s := range list {
		k := strings.ToLower(strings.TrimSpace(s))
		if strings.HasPrefix(k, "-") {
			out[strings.TrimPrefix(k, "-")] = true
		}
	}
	return out
}

func parseAllowedSet(raw []byte) map[string]bool {
	var list []string
	_ = json.Unmarshal(raw, &list)
	excluded := map[string]bool{}
	out := map[string]bool{}
	for _, s := range list {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if strings.HasPrefix(k, "-") {
			excluded[strings.TrimPrefix(k, "-")] = true
			continue
		}
		out[k] = true
	}
	if len(out) == 0 {
		out["docs"] = true
		out["inbox"] = true
		out["agents"] = true
	}
	if !excluded["github"] {
		out["github"] = true
	}
	return out
}

func flockrToolSpecsForAgent(allowed map[string]bool) []llm.ToolSpec {
	var specs []llm.ToolSpec
	specs = append(specs, llm.ToolSpec{
		Type: "function",
		Function: llm.ToolSpecFunc{
			Name:        "codemode_search",
			Description: "Search only the tools, integrations, and docs enabled for this agent by keyword. Returns tool names, descriptions, and parameter schemas for use in codemode_exec.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
				},
				"required": []string{"query"},
			},
		},
	})
	specs = append(specs, llm.ToolSpec{
		Type: "function",
		Function: llm.ToolSpecFunc{
			Name:        "codemode_exec",
			Description: "Execute an async JavaScript (ES2023) snippet inside an isolated Cloudflare workerd V8 isolate (zero host files, zero outbound network, zero secrets). Call connectors directly via `await <connector>.<method>(args)` (e.g. `await exa.search(...)`, `await github.merge_pr(...)`), discover methods with `await codemode.search(q)` (returns `{results: [...], total: N}` — iterate `res.results`, not `res` directly), `await codemode.describe(path)`, `await codemode.connectors()`, manage integrations with `await integrations.add/list/remove(...)`, or call Flockr tools via `await tools.<tool_name>(args)`.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code": map[string]any{
						"type":        "string",
						"description": "Async JS body or arrow function that calls connector globals or `tools.<name>(args)`, logs with `console.log(...)`, and returns a JSON value.",
					},
				},
				"required": []string{"code"},
			},
		},
	})
	specs = append(specs, integrationsManagementToolSpecs()...)
	all := flockrToolSpecs()
	for _, t := range all {
		name := t.Function.Name
		switch {
		case strings.HasPrefix(name, "docs_"):
			if allowed["docs"] {
				specs = append(specs, t)
			}
		case strings.HasPrefix(name, "agent_"):
			if allowed["agents"] {
				specs = append(specs, t)
			}
		case strings.HasPrefix(name, "sandbox_"):
			if allowed["sandbox"] {
				specs = append(specs, t)
			}
		case strings.HasPrefix(name, "decision_"):
			if allowed["inbox"] {
				specs = append(specs, t)
			}
		case strings.HasPrefix(name, "issue_"):
			if allowed["issues"] {
				specs = append(specs, t)
			}
		}
	}
	if allowed["github"] {
		specs = append(specs, githubToolSpecs()...)
	}
	if allowed["ssh"] {
		specs = append(specs, sshToolSpecs()...)
	}
	return specs
}

func boardToolSpecs(isCoordinator bool) []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "board_post",
				Description: "Post a message to your shared Swarm Board. Mention @member or @all to wake waiting board members.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"body": map[string]any{"type": "string"},
					},
					"required": []string{"body"},
				},
			},
		},
	}
	if isCoordinator {
		specs = append(specs, llm.ToolSpec{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "swarm_manage",
				Description: "Manage your Swarm Board roster as @coordinator: add a spawn_per_key worker and post its initial @name brief, inspect status, kill a worker (tears down its sandbox), or mark the board done.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"action": map[string]any{"type": "string", "enum": []string{"add", "status", "kill", "done"}},
						"name":   map[string]any{"type": "string"},
						"brief":  map[string]any{"type": "string"},
						"model":  map[string]any{"type": "string"},
					},
					"required": []string{"action"},
				},
			},
		})
	}
	return specs
}

func flockrToolSpecs() []llm.ToolSpec {
	return []llm.ToolSpec{
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "docs_list",
				Description: "List file paths stored in Flockr core.docs filtered by an optional prefix (e.g. skills/, rules/, memory/).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"prefix": map[string]any{"type": "string"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "docs_read",
				Description: "Read the full Markdown content of a file in Flockr core.docs by exact path.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "docs_write",
				Description: "Create or update a Markdown file in Flockr core.docs and append a versioned revision. Writing to skills/<category>/<name>/SKILL.md or side files under it directly creates a new skill version (v1, v2, ...) while preserving all older versions in revision history; side-file writes also bump SKILL.md.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string"},
						"body":    map[string]any{"type": "string"},
						"message": map[string]any{"type": "string"},
					},
					"required": []string{"path", "body"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "agent_list",
				Description: "List all agents registered in Flockr.",
				Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "agent_create",
				Description: "Create a new Flockr agent in Postgres (defaults to pi inference, lazy sandbox, Global Base skills).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":      map[string]any{"type": "string"},
						"role":      map[string]any{"type": "string"},
						"lifecycle": map[string]any{"type": "string", "enum": []string{"always_on", "spawn_per_key"}},
						"model":     map[string]any{"type": "string"},
						"repo_ref":  map[string]any{"type": "string"},
					},
					"required": []string{"name", "role"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "agent_send",
				Description: "Send a message to another Flockr agent by name to delegate or coordinate work.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"agent_name": map[string]any{"type": "string"},
						"content":    map[string]any{"type": "string"},
					},
					"required": []string{"agent_name", "content"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "agent_read_messages",
				Description: "Read recent messages from another Flockr agent's active thread by agent_id or name (case-insensitive).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"agent_id": map[string]any{"type": "string"},
						"name":     map[string]any{"type": "string"},
						"limit":    map[string]any{"type": "integer"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "agent_delete",
				Description: "Delete or close a Flockr agent by agent_id or name and stop/destroy its sandbox.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"agent_id": map[string]any{"type": "string"},
						"name":     map[string]any{"type": "string"},
						"force":    map[string]any{"type": "boolean"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_exec",
				Description: "Run a shell command inside this agent's isolated lazy sandbox workspace (boots on first call). Supports optional timeout_seconds (default 60, max 300).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command":         map[string]any{"type": "string"},
						"timeout_seconds": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 60, max 300)."},
					},
					"required": []string{"command"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_exec_background",
				Description: "Start a long-running shell command detached in the background (e.g. dev server or full test suite) and return a job_id handle without blocking. Inspect output with sandbox_read_background and stop with sandbox_stop_background.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{"type": "string"},
					},
					"required": []string{"command"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_read_background",
				Description: "Read the status (running/exited), exit code, and recent log output of a background job started with sandbox_exec_background.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"job_id":     map[string]any{"type": "string"},
						"tail_lines": map[string]any{"type": "integer", "description": "Number of trailing log lines to return (default 200, max 1000)."},
					},
					"required": []string{"job_id"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_stop_background",
				Description: "Terminate a background job started with sandbox_exec_background.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"job_id": map[string]any{"type": "string"},
					},
					"required": []string{"job_id"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_list_files",
				Description: "List files in this agent's isolated sandbox workspace.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_find",
				Description: "Find files by name pattern inside /workspace (excludes node_modules and .git).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "Directory under /workspace (e.g. example-app/apps/api)"},
						"pattern": map[string]any{"type": "string", "description": "Filename substring or glob (e.g. *recipe*)"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_grep",
				Description: "Fast ripgrep search inside /workspace (excludes node_modules/.git/dist). Supports optional glob filter, case_insensitive (-i), and context_lines (-C, max 10).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern":          map[string]any{"type": "string"},
						"path":             map[string]any{"type": "string", "description": "Optional subdir under /workspace"},
						"glob":             map[string]any{"type": "string", "description": "Optional ripgrep --glob file filter (e.g. '*.ts', '*.go', '!*.test.ts')"},
						"case_insensitive": map[string]any{"type": "boolean", "description": "Set true for case-insensitive matching (-i)"},
						"context_lines":    map[string]any{"type": "integer", "description": "Lines of surrounding context (-C, capped at 10)"},
					},
					"required": []string{"pattern"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_read_file",
				Description: "Read a single file from /workspace with line numbers (supports optional start_line and end_line slices). When reading 2 or more files, use sandbox_read_files instead.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":       map[string]any{"type": "string"},
						"start_line": map[string]any{"type": "integer"},
						"end_line":   map[string]any{"type": "integer"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_read_files",
				Description: "Read multiple files (up to 12) from /workspace in parallel in a single turn with line numbers and optional start_line/end_line slices. Prefer this over sequential sandbox_read_file calls.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"files": map[string]any{
							"type":        "array",
							"description": "List of files to read in parallel (max 12).",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"path":       map[string]any{"type": "string"},
									"start_line": map[string]any{"type": "integer"},
									"end_line":   map[string]any{"type": "integer"},
								},
								"required": []string{"path"},
							},
						},
					},
					"required": []string{"files"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_edit_file",
				Description: "Surgical search-and-replace edit on a file in /workspace. Supports single edit (old_text + new_text, optional replace_all) or atomic multi-edit via edits: [{old_text, new_text, replace_all?}]. All edits are validated before writing.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":        map[string]any{"type": "string"},
						"old_text":    map[string]any{"type": "string"},
						"new_text":    map[string]any{"type": "string"},
						"replace_all": map[string]any{"type": "boolean", "description": "Replace all occurrences of old_text instead of requiring a unique match."},
						"edits": map[string]any{
							"type":        "array",
							"description": "Atomic list of edits applied in order and validated before writing.",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"old_text":    map[string]any{"type": "string"},
									"new_text":    map[string]any{"type": "string"},
									"replace_all": map[string]any{"type": "boolean"},
								},
								"required": []string{"old_text", "new_text"},
							},
						},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_clone_repo",
				Description: "Clone any connected git repository (GitHub, Cloudflare Artifacts, GitLab, Forgejo, or any HTTPS git URL) into /workspace/<repo> inside this agent's isolated sandbox via the host git proxy (zero credentials in sandbox). Pass ref (e.g. artifacts:private/flockr, github:owner/repo, git:owner/repo, or https://...) or owner + repo. Automatically restores cached Node node_modules from R2 when a lockfile is present; set fresh=true to bypass and rebuild the cache.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref":       map[string]any{"type": "string", "description": "Repo ref (artifacts:ns/repo, github:owner/repo, git:owner/repo, or https://... URL, optional @branch)"},
						"owner":     map[string]any{"type": "string"},
						"repo":      map[string]any{"type": "string"},
						"branch":    map[string]any{"type": "string"},
						"fresh":     map[string]any{"type": "boolean", "description": "Bypass the R2 dependency cache and run a fresh install + cache rebuild."},
						"cache_tag": map[string]any{"type": "string", "description": "Optional custom dependency cache profile/tag suffix."},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_fetch",
				Description: "Fetch (and optionally checkout or rebase onto) remote commits/branches for /workspace/<repo> through the host git proxy (works for GitHub, Cloudflare Artifacts, and generic git remotes with zero tokens in sandbox).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref":      map[string]any{"type": "string", "description": "Optional repo ref; defaults to agent repo"},
						"owner":    map[string]any{"type": "string"},
						"repo":     map[string]any{"type": "string"},
						"branch":   map[string]any{"type": "string"},
						"checkout": map[string]any{"type": "boolean"},
						"rebase":   map[string]any{"type": "boolean"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_push",
				Description: "Push commits and branches from /workspace/<repo> in the sandbox to any connected git remote (GitHub, Cloudflare Artifacts, GitLab, Forgejo, or generic HTTPS git) via the host git proxy (zero tokens in sandbox). Optionally provide commit_message to stage and commit uncommitted changes first.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref":            map[string]any{"type": "string", "description": "Optional repo ref; defaults to agent repo"},
						"owner":          map[string]any{"type": "string"},
						"repo":           map[string]any{"type": "string"},
						"branch":         map[string]any{"type": "string"},
						"commit_message": map[string]any{"type": "string"},
						"force":          map[string]any{"type": "boolean"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_create_pr",
				Description: "GitHub only: push your branch from /workspace/<repo> in the sandbox to GitHub via the host git proxy and open a Pull Request (zero GitHub tokens in sandbox). For Cloudflare Artifacts or generic git remotes, use sandbox_push instead. Set draft=true for a draft PR.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"ref":    map[string]any{"type": "string", "description": "Optional GitHub repo ref; defaults to agent repo"},
						"owner":  map[string]any{"type": "string"},
						"repo":   map[string]any{"type": "string"},
						"branch": map[string]any{"type": "string"},
						"title":  map[string]any{"type": "string"},
						"body":   map[string]any{"type": "string"},
						"base":   map[string]any{"type": "string"},
						"draft":  map[string]any{"type": "boolean"},
					},
					"required": []string{"branch", "title"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "sandbox_write_file",
				Description: "Write a file inside this agent's isolated sandbox workspace.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string"},
						"content": map[string]any{"type": "string"},
					},
					"required": []string{"path", "content"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "decision_create",
				Description: "File an approval or decision request into the user's Decision Inbox. When the user resolves it, Flockr automatically wakes you up in this thread with the chosen option.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"title":   map[string]any{"type": "string"},
						"context": map[string]any{"type": "string"},
						"options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"diagram": map[string]any{"type": "string", "description": "Optional self-contained static HTML/CSS/SVG diagram (up to 256 KB), rendered in a sandboxed iframe with no JavaScript"},
					},
					"required": []string{"title", "context"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "issue_list",
				Description: "List open issues in Flockr with priority, type (kind), own and total estimate in minutes and parent. Create or change issues through the flockr API (POST /api/v1/issues, PATCH /api/v1/issues/{id}).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"project":  map[string]any{"type": "string", "description": "Project id or key"},
						"state":    map[string]any{"type": "string", "enum": issueStates},
						"limit":    map[string]any{"type": "integer", "description": "Most issues to return, default 1000"},
						"priority": map[string]any{"type": "string", "enum": issuePriorities},
						"kind":     map[string]any{"type": "string", "enum": issueKinds, "description": "Issue type"},
						"parent":   map[string]any{"type": "string", "description": "Only direct sub-issues of this issue id or key, or none for top-level issues"},
					},
				},
			},
		},
	}
}

func unmarshalToolArgs(raw string) map[string]any {
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err == nil {
		return args
	}
	var b strings.Builder
	b.Grow(len(raw) + 16)
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			next := raw[i+1]
			switch next {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't', 'u':
				b.WriteByte('\\')
				b.WriteByte(next)
				i++
			default:
				b.WriteString(`\\`)
				b.WriteByte(next)
				i++
			}
			continue
		}
		b.WriteByte(raw[i])
	}
	_ = json.Unmarshal([]byte(b.String()), &args)
	return args
}

func (s *Server) toolSpecsForThread(ctx context.Context, agent sqlcgen.ActorsAgent, threadID string) []llm.ToolSpec {
	allowed := parseAllowedSet(agent.AllowedIntegrations)
	excluded := parseExcludedSet(agent.AllowedIntegrations)
	specs := flockrToolSpecsForAgent(allowed)
	if subagentDepthFromContext(ctx) == 0 {
		specs = append(specs, subagentToolSpec())
	}
	if bs := s.getBoardStore(); bs != nil && strings.TrimSpace(threadID) != "" {
		if bm, berr := bs.GetBoardMemberByThread(ctx, threadID); berr == nil && bm.State != "killed" {
			specs = append(specs, boardToolSpecs(bm.Role == "coordinator" || bm.RosterName == "coordinator")...)
		}
	}
	specs = append(specs, s.integrationToolSpecs(ctx, excluded)...)
	return specs
}

func (s *Server) execFlockrTool(ctx context.Context, agent sqlcgen.ActorsAgent, threadID, runID string, tc llm.ToolCall) (string, error) {
	args := unmarshalToolArgs(tc.Function.Arguments)
	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}

	switch tc.Function.Name {
	case "subagent":
		return s.execSubagent(ctx, agent, threadID, runID, tc.ID, args)
	case "codemode_search":
		q := strings.ToLower(strArg("query"))
		allowed := parseAllowedSet(agent.AllowedIntegrations)
		excluded := parseExcludedSet(agent.AllowedIntegrations)
		var hits []string
		for _, spec := range s.toolSpecsForThread(ctx, agent, threadID) {
			schemaJSON, _ := json.Marshal(spec.Function.Parameters)
			line := fmt.Sprintf("%s: %s params=%s", spec.Function.Name, spec.Function.Description, string(schemaJSON))
			if q == "" || strings.Contains(strings.ToLower(line), q) {
				hits = append(hits, "[tool] "+line)
			}
		}
		if q != "" {
			if searchRes, err := s.ConnectorRegistry().Search(ctx, q, "", 20); err == nil {
				for _, h := range searchRes.Results {
					if excluded[strings.ToLower(h.Connector)] {
						continue
					}
					hits = append(hits, fmt.Sprintf("[connector] %s: %s", h.Path, h.Description))
				}
			}
		}
		if allowed["docs"] && s.PG != nil {
			if docs, err := s.PG.ListDocs(ctx); err == nil {
				for _, d := range docs {
					if q == "" || strings.Contains(strings.ToLower(d.Path), q) || strings.Contains(strings.ToLower(d.Body), q) {
						hits = append(hits, fmt.Sprintf("[doc] %s (v%d, group=%s)", d.Path, d.Version, d.GroupID))
						if len(hits) >= 40 {
							break
						}
					}
				}
			}
		}
		if connectors, err := s.ConnectorRegistry().ListConnectors(ctx); err == nil {
			for _, c := range connectors {
				if excluded[strings.ToLower(c.Name)] {
					continue
				}
				if q == "" || strings.Contains(strings.ToLower(c.Name+" "+c.Description+" "+c.URL), q) {
					status := "ready"
					if !c.Ready {
						status = "missing_secrets:" + strings.Join(c.MissingSecrets, ",")
					}
					hits = append(hits, fmt.Sprintf("[integration:%s:%s] %s.* -> %s (%s)", c.Kind, status, c.Name, c.URL, c.Description))
				}
			}
		}
		if len(hits) == 0 {
			return "no matching tools, docs, or integrations in this agent's scope", nil
		}
		return strings.Join(hits, "\n"), nil

	case "codemode_exec", "code_exec":
		code, _ := args["code"].(string)
		if strings.TrimSpace(code) == "" {
			return "", fmt.Errorf("code is required")
		}
		allowed := parseAllowedSet(agent.AllowedIntegrations)
		excluded := parseExcludedSet(agent.AllowedIntegrations)
		specs := s.toolSpecsForThread(ctx, agent, threadID)
		allowlist := make([]string, 0, len(specs)+16)
		for _, sp := range specs {
			name := sp.Function.Name
			if name != "codemode_exec" && name != "code_exec" {
				allowlist = append(allowlist, name)
			}
		}
		allowlist = append(allowlist, "codemode.*", "integrations.*")
		var globals []string
		if allowed["github"] {
			allowlist = append(allowlist, "github.*")
			globals = append(globals, "github")
		}
		if activeConns, err := s.ConnectorRegistry().ActiveConnectors(ctx); err == nil {
			for _, c := range activeConns {
				lc := strings.ToLower(strings.TrimSpace(c.Name))
				if lc == "" || excluded[lc] {
					continue
				}
				allowlist = append(allowlist, lc+".*")
				globals = append(globals, lc)
			}
		}
		res, err := codemode.RunWithGlobals(ctx, code, allowlist, globals, func(callCtx context.Context, name string, callArgs json.RawMessage) (string, error) {
			if out, handled, cerr := s.execCodemodeGlobalCall(callCtx, name, callArgs, allowed, excluded); handled {
				return out, cerr
			}
			return s.execFlockrTool(callCtx, agent, threadID, runID, llm.ToolCall{
				ID:   uuid.NewString(),
				Type: "function",
				Function: llm.ToolFunction{
					Name:      name,
					Arguments: string(callArgs),
				},
			})
		})
		if err != nil {
			if len(res.Logs) > 0 || len(res.Calls) > 0 {
				detail, _ := json.Marshal(map[string]any{
					"error":       err.Error(),
					"logs":        res.Logs,
					"calls":       res.Calls,
					"duration_ms": res.DurationMS,
				})
				return "", fmt.Errorf("%s", string(detail))
			}
			return "", err
		}
		b, _ := json.Marshal(res)
		return string(b), nil

	case "docs_list":
		prefix := strings.TrimPrefix(strArg("prefix"), "/")
		all, err := s.PG.ListDocs(ctx)
		if err != nil {
			return "", err
		}
		var out []string
		for _, d := range all {
			if prefix == "" || strings.HasPrefix(d.Path, prefix) {
				out = append(out, fmt.Sprintf("%s (v%d, %s)", d.Path, d.Version, d.GroupID))
			}
		}
		if len(out) == 0 {
			return "no files found", nil
		}
		return strings.Join(out, "\n"), nil

	case "docs_read":
		p := strings.TrimPrefix(strArg("path"), "/")
		if p == "" {
			return "", fmt.Errorf("path is required")
		}
		doc, err := s.PG.GetDoc(ctx, p)
		if err != nil {
			return "", fmt.Errorf("doc %q not found", p)
		}
		return fmt.Sprintf("PATH: %s (v%d)\n\n%s", doc.Path, doc.Version, doc.Body), nil

	case "docs_write":
		p := strings.TrimPrefix(strArg("path"), "/")
		body := strArg("body")
		msg := strArg("message")
		if p == "" {
			return "", fmt.Errorf("path is required")
		}
		if msg == "" {
			msg = "Updated by agent:" + agent.Name
		}
		doc, err := docs.Write(ctx, s.PGPool, sqlcgen.UpsertDocParams{
			Path:      p,
			GroupID:   "",
			Storage:   "postgres",
			MimeType:  "text/markdown",
			SizeBytes: int64(len(body)),
			R2Key:     "",
			Body:      body,
			UpdatedBy: "agent:" + agent.Name,
		}, msg)
		if err != nil {
			return "", err
		}
		s.emit("docs")
		return fmt.Sprintf("saved %s (v%d)", doc.Path, doc.Version), nil

	case "agent_list":
		items, err := s.PG.ListAgents(ctx)
		if err != nil {
			return "", err
		}
		var out []string
		for _, a := range items {
			out = append(out, fmt.Sprintf("%s (id=%s, %s, %s, repo=%s)", a.Name, a.ID, a.Lifecycle, a.Model, a.RepoRef))
		}
		return strings.Join(out, "\n"), nil

	case "agent_create":
		name := strArg("name")
		role := strArg("role")
		if name == "" {
			return "", fmt.Errorf("name is required")
		}
		lifecycle := strArg("lifecycle")
		if lifecycle != "always_on" && lifecycle != "spawn_per_key" {
			lifecycle = "always_on"
		}
		model := strArg("model")
		if model == "" {
			model = llm.DefaultModel
		}
		repoRef := strArg("repo_ref")
		allowedJSON, _ := json.Marshal(defaultAllowedIntegrations("lazy", repoRef, nil))
		created, err := s.PG.CreateAgent(ctx, sqlcgen.CreateAgentParams{
			ID:                  uuid.NewString(),
			Name:                name,
			Lifecycle:           lifecycle,
			WebhookRule:         "",
			SandboxMode:         "lazy",
			Role:                role,
			Provider:            "pi",
			Model:               model,
			RepoRef:             repoRef,
			AllowedIntegrations: allowedJSON,
		})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("created agent %s (id=%s, lifecycle=%s, model=%s)", created.Name, created.ID, created.Lifecycle, created.Model), nil

	case "agent_send":
		targetName := strArg("agent_name")
		content := strArg("content")
		if targetName == "" || content == "" {
			return "", fmt.Errorf("agent_name and content are required")
		}
		all, err := s.PG.ListAgents(ctx)
		if err != nil {
			return "", err
		}
		var target *sqlcgen.ActorsAgent
		for i := range all {
			if strings.EqualFold(all[i].Name, targetName) {
				target = &all[i]
				break
			}
		}
		if target == nil {
			return "", fmt.Errorf("agent %q not found", targetName)
		}
		threads, err := s.PG.ListAgentThreads(ctx, target.ID)
		if err != nil {
			return "", err
		}
		var tid string
		if len(threads) > 0 {
			tid = threads[0].ID
		} else {
			t, cerr := s.PG.CreateThread(ctx, sqlcgen.CreateThreadParams{
				ID:      uuid.NewString(),
				AgentID: target.ID,
				Title:   "Main",
			})
			if cerr != nil {
				return "", cerr
			}
			tid = t.ID
		}
		childRunID := uuid.NewString()
		_, _ = s.PG.CreateRun(ctx, sqlcgen.CreateRunParams{
			RequestID: childRunID,
			AgentID:   target.ID,
			ThreadID:  tid,
			Prompt:    fmt.Sprintf("[from @%s] %s", agent.Name, content),
			Status:    "running",
		})
		_, _ = s.PG.InsertMessage(ctx, sqlcgen.InsertMessageParams{
			ThreadID:  tid,
			RunID:     &childRunID,
			Role:      "user",
			Content:   fmt.Sprintf("[from @%s] %s", agent.Name, content),
			ToolCalls: []byte("[]"),
		})
		s.startAgentTurn(*target, tid, childRunID, fmt.Sprintf("[from @%s] %s", agent.Name, content))
		return fmt.Sprintf("dispatched message to @%s (run=%s)", target.Name, childRunID), nil

	case "agent_read_messages":
		targetID := strArg("agent_id")
		targetName := strArg("name")
		if targetID == "" && targetName == "" {
			return "", fmt.Errorf("agent_id or name is required")
		}
		limit := 20
		if v, ok := args["limit"].(float64); ok && int(v) > 0 {
			limit = int(v)
		}
		if limit > 100 {
			limit = 100
		}
		var target sqlcgen.ActorsAgent
		if targetID != "" {
			ag, err := s.PG.GetAgent(ctx, targetID)
			if err != nil {
				return "", fmt.Errorf("agent %q not found", targetID)
			}
			target = ag
		} else {
			all, err := s.PG.ListAgents(ctx)
			if err != nil {
				return "", err
			}
			found := false
			for _, a := range all {
				if strings.EqualFold(a.Name, targetName) {
					target = a
					found = true
					break
				}
			}
			if !found {
				return "", fmt.Errorf("agent %q not found", targetName)
			}
		}
		header := fmt.Sprintf("agent: %s (id=%s, repo_ref=%s, sandbox_mode=%s)", target.Name, target.ID, target.RepoRef, target.SandboxMode)
		threads, err := s.PG.ListAgentThreads(ctx, target.ID)
		if err != nil {
			return "", err
		}
		if len(threads) == 0 {
			return header + "\n(no messages)", nil
		}
		msgs, err := s.PG.ListThreadMessages(ctx, threads[0].ID)
		if err != nil {
			return "", err
		}
		if len(msgs) == 0 {
			return header + "\n(no messages)", nil
		}
		if len(msgs) > limit {
			msgs = msgs[len(msgs)-limit:]
		}
		lines := make([]string, 0, len(msgs)+1)
		lines = append(lines, header)
		for _, m := range msgs {
			lines = append(lines, fmt.Sprintf("[%s] %s", m.Role, m.Content))
		}
		return strings.Join(lines, "\n"), nil

	case "agent_delete":
		targetID := strArg("agent_id")
		targetName := strArg("name")
		force, _ := args["force"].(bool)
		if targetID == "" && targetName == "" {
			return "", fmt.Errorf("agent_id or name is required")
		}
		var target sqlcgen.ActorsAgent
		if targetID != "" {
			ag, err := s.PG.GetAgent(ctx, targetID)
			if err != nil {
				return "", fmt.Errorf("agent %q not found", targetID)
			}
			target = ag
		} else {
			all, err := s.PG.ListAgents(ctx)
			if err != nil {
				return "", err
			}
			found := false
			for _, a := range all {
				if strings.EqualFold(a.Name, targetName) {
					target = a
					found = true
					break
				}
			}
			if !found {
				return "", fmt.Errorf("agent %q not found", targetName)
			}
		}
		if target.ID == agent.ID && !force {
			return "", fmt.Errorf("refusing to delete self (%s) without force=true", agent.Name)
		}
		if err := s.deleteAgentByID(ctx, target); err != nil {
			return "", err
		}
		res, _ := json.Marshal(map[string]any{
			"deleted": true,
			"id":      target.ID,
			"name":    target.Name,
		})
		return string(res), nil

	case "sandbox_exec":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		cmdStr := strArg("command")
		if cmdStr == "" {
			cmdStr = strArg("cmd")
		}
		if cmdStr == "" {
			return "", fmt.Errorf("command is required")
		}
		timeoutSec := defaultSandboxExecTimeoutSec
		if v, ok := args["timeout_seconds"].(float64); ok && int(v) > 0 {
			timeoutSec = int(v)
		}
		if timeoutSec > maxSandboxExecTimeoutSec {
			timeoutSec = maxSandboxExecTimeoutSec
		}
		if repoName := repoNameForAgent(agent); repoName != "" {
			cmdStr = fmt.Sprintf("%s && cd %q && %s", sandboxNPMPathExport, "/workspace/"+repoName, cmdStr)
		} else {
			cmdStr = fmt.Sprintf("%s && %s", sandboxNPMPathExport, cmdStr)
		}
		res, err := s.Sandbox.Exec(ctx, sbxKey, "", cmdStr, time.Duration(timeoutSec)*time.Second)
		if err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		out := strings.TrimSpace(res.Stdout)
		if strings.TrimSpace(res.Stderr) != "" {
			out += "\nSTDERR:\n" + strings.TrimSpace(res.Stderr)
		}
		return fmt.Sprintf("exit_code=%d\n%s", res.ExitCode, out), nil

	case "sandbox_exec_background":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		cmdStr := strArg("command")
		if cmdStr == "" {
			cmdStr = strArg("cmd")
		}
		if cmdStr == "" {
			return "", fmt.Errorf("command is required")
		}
		workdir := "/workspace"
		if repoName := repoNameForAgent(agent); repoName != "" {
			workdir = "/workspace/" + repoName
		}
		jobID := "bg-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
		bgCmd := buildBackgroundCommand(jobID, workdir, cmdStr)
		var execID string
		if detacher, ok := s.Sandbox.(sandbox.Detacher); ok {
			execID, err = detacher.ExecDetached(ctx, sbxKey, bgCmd)
			if err != nil {
				if shouldInvalidateSandboxOnErr(err) {
					s.invalidateSandboxReady(sbxKey)
				}
				return "", err
			}
		} else {
			fallbackCmd := fmt.Sprintf("nohup sh -c %s </dev/null >/dev/null 2>&1 &", shellQuote(bgCmd))
			res, eerr := s.Sandbox.Exec(ctx, sbxKey, "", fallbackCmd, 15*time.Second)
			if eerr != nil {
				if shouldInvalidateSandboxOnErr(eerr) {
					s.invalidateSandboxReady(sbxKey)
				}
				return "", eerr
			}
			if res.ExitCode != 0 {
				return "", fmt.Errorf("failed to start background command (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
			}
			execID = jobID
		}
		b, _ := json.Marshal(map[string]any{
			"job_id":   jobID,
			"exec_id":  execID,
			"log_path": "/tmp/.flockr-bg/" + jobID + "/output.log",
			"status":   "running",
		})
		return string(b), nil

	case "sandbox_read_background":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		jobID := strArg("job_id")
		if !isValidBackgroundJobID(jobID) {
			return "", fmt.Errorf("invalid job_id %q", jobID)
		}
		tailLines := 200
		if v, ok := args["tail_lines"].(float64); ok && int(v) > 0 {
			tailLines = int(v)
		}
		if tailLines > 1000 {
			tailLines = 1000
		}
		jobDir := "/tmp/.flockr-bg/" + jobID
		readCmd := fmt.Sprintf(
			"if [ ! -d %s ]; then echo '__FLOCKR_MISSING__'; exit 0; fi; "+
				"if [ -f %s ]; then echo \"__FLOCKR_STATUS__=exited\"; echo \"__FLOCKR_EXIT__=$(cat %s)\"; "+
				"elif [ -f %s ] && kill -0 \"$(cat %s)\" 2>/dev/null; then echo '__FLOCKR_STATUS__=running'; "+
				"else echo '__FLOCKR_STATUS__=exited'; fi; "+
				"echo '__FLOCKR_OUTPUT__'; if [ -f %s ]; then tail -n %d %s; fi",
			shellQuote(jobDir),
			shellQuote(jobDir+"/exit_code"), shellQuote(jobDir+"/exit_code"),
			shellQuote(jobDir+"/pid"), shellQuote(jobDir+"/pid"),
			shellQuote(jobDir+"/output.log"), tailLines, shellQuote(jobDir+"/output.log"),
		)
		res, err := s.Sandbox.Exec(ctx, sbxKey, "", readCmd, 20*time.Second)
		if err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		rawOut := res.Stdout
		if strings.HasPrefix(strings.TrimSpace(rawOut), "__FLOCKR_MISSING__") {
			return "", fmt.Errorf("background job %q not found", jobID)
		}
		header, body, hasSep := strings.Cut(rawOut, "__FLOCKR_OUTPUT__\n")
		if !hasSep {
			header, body, _ = strings.Cut(rawOut, "__FLOCKR_OUTPUT__")
		}
		bgStatus := "unknown"
		exitCodeStr := ""
		for _, ln := range strings.Split(header, "\n") {
			ln = strings.TrimSpace(ln)
			if strings.HasPrefix(ln, "__FLOCKR_STATUS__=") {
				bgStatus = strings.TrimPrefix(ln, "__FLOCKR_STATUS__=")
			} else if strings.HasPrefix(ln, "__FLOCKR_EXIT__=") {
				exitCodeStr = strings.TrimSpace(strings.TrimPrefix(ln, "__FLOCKR_EXIT__="))
			}
		}
		prefix := fmt.Sprintf("job_id=%s status=%s", jobID, bgStatus)
		if exitCodeStr != "" {
			prefix += " exit_code=" + exitCodeStr
		}
		return prefix + "\n" + strings.TrimRight(body, "\n"), nil

	case "sandbox_stop_background":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		jobID := strArg("job_id")
		if !isValidBackgroundJobID(jobID) {
			return "", fmt.Errorf("invalid job_id %q", jobID)
		}
		jobDir := "/tmp/.flockr-bg/" + jobID
		stopCmd := fmt.Sprintf(
			"if [ ! -d %s ]; then echo '__FLOCKR_MISSING__'; exit 0; fi; "+
				"if [ -f %s ]; then pid=$(cat %s); "+
				"if command -v pkill >/dev/null 2>&1; then pkill -TERM -P \"$pid\" 2>/dev/null || true; fi; "+
				"kill -TERM \"$pid\" 2>/dev/null || true; "+
				"sleep 0.2; "+
				"if kill -0 \"$pid\" 2>/dev/null; then "+
				"if command -v pkill >/dev/null 2>&1; then pkill -KILL -P \"$pid\" 2>/dev/null || true; fi; "+
				"kill -KILL \"$pid\" 2>/dev/null || true; fi; fi; "+
				"if [ ! -f %s ]; then printf '143\\n' > %s; fi; echo 'stopped'",
			shellQuote(jobDir),
			shellQuote(jobDir+"/pid"), shellQuote(jobDir+"/pid"),
			shellQuote(jobDir+"/exit_code"), shellQuote(jobDir+"/exit_code"),
		)
		res, err := s.Sandbox.Exec(ctx, sbxKey, "", stopCmd, 20*time.Second)
		if err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		if strings.HasPrefix(strings.TrimSpace(res.Stdout), "__FLOCKR_MISSING__") {
			return "", fmt.Errorf("background job %q not found", jobID)
		}
		b, _ := json.Marshal(map[string]any{
			"job_id":  jobID,
			"stopped": true,
		})
		return string(b), nil

	case "sandbox_list_files":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		files, err := s.Sandbox.ListFiles(sbxKey, "", resolveSandboxPath(agent, strArg("path")))
		if err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		if len(files) == 0 {
			return "(empty workspace)", nil
		}
		return strings.Join(files, "\n"), nil

	case "sandbox_find":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		baseDir, dir := sandboxBaseAndRelDir(agent, strArg("path"))
		pat := strArg("pattern")
		findCmd := fmt.Sprintf("cd %s && find %s -maxdepth 6 \\( -name node_modules -o -name .git -o -name dist \\) -prune -o -type f", shellQuote(baseDir), shellQuote(dir))
		if pat != "" {
			findCmd += fmt.Sprintf(" -iname %s", shellQuote(pat))
		}
		findCmd += " -print | sort | head -n 100"
		res, err := s.Sandbox.Exec(ctx, sbxKey, "", findCmd, 30*time.Second)
		if err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		if strings.TrimSpace(res.Stdout) == "" {
			return "no matching files", nil
		}
		return strings.TrimSpace(res.Stdout), nil

	case "sandbox_grep":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		pat := strArg("pattern")
		if pat == "" {
			return "", fmt.Errorf("pattern is required")
		}
		baseDir, dir := sandboxBaseAndRelDir(agent, strArg("path"))
		glob := strArg("glob")
		caseInsensitive, _ := args["case_insensitive"].(bool)
		contextLines := 0
		if v, ok := args["context_lines"].(float64); ok && int(v) > 0 {
			contextLines = int(v)
		}
		grepCmd := buildSandboxGrepCommand(baseDir, dir, pat, glob, caseInsensitive, contextLines)
		res, err := s.Sandbox.Exec(ctx, sbxKey, "", grepCmd, 30*time.Second)
		if err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		if strings.TrimSpace(res.Stdout) == "" {
			return "no matches", nil
		}
		return strings.TrimSpace(res.Stdout), nil

	case "sandbox_read_file":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		startLine := 0
		endLine := 0
		if v, ok := args["start_line"].(float64); ok && int(v) > 0 {
			startLine = int(v)
		}
		if v, ok := args["end_line"].(float64); ok && int(v) > 0 {
			endLine = int(v)
		}
		return s.readSandboxFileFormatted(sbxKey, agent, strArg("path"), startLine, endLine)

	case "sandbox_read_files":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		rawFiles, _ := args["files"].([]any)
		if len(rawFiles) == 0 {
			return "", fmt.Errorf("files array is required and must be non-empty")
		}
		const maxBatchFiles = 12
		if len(rawFiles) > maxBatchFiles {
			rawFiles = rawFiles[:maxBatchFiles]
		}
		type fileReq struct {
			path      string
			startLine int
			endLine   int
		}
		reqs := make([]fileReq, len(rawFiles))
		for i, item := range rawFiles {
			switch v := item.(type) {
			case string:
				reqs[i] = fileReq{path: strings.TrimSpace(v)}
			case map[string]any:
				p, _ := v["path"].(string)
				sl := 0
				el := 0
				if n, ok := v["start_line"].(float64); ok && int(n) > 0 {
					sl = int(n)
				}
				if n, ok := v["end_line"].(float64); ok && int(n) > 0 {
					el = int(n)
				}
				reqs[i] = fileReq{path: strings.TrimSpace(p), startLine: sl, endLine: el}
			}
		}
		results := make([]string, len(reqs))
		var wg sync.WaitGroup
		for i, req := range reqs {
			wg.Add(1)
			go func(idx int, r fileReq) {
				defer wg.Done()
				if r.path == "" {
					results[idx] = fmt.Sprintf("ERROR (entry %d): path is required\n", idx+1)
					return
				}
				out, rerr := s.readSandboxFileFormatted(sbxKey, agent, r.path, r.startLine, r.endLine)
				if rerr != nil {
					results[idx] = fmt.Sprintf("FILE: %s\nERROR: %v\n", resolveSandboxPath(agent, r.path), rerr)
					return
				}
				results[idx] = out
			}(i, req)
		}
		wg.Wait()
		return strings.Join(results, "\n"), nil

	case "sandbox_edit_file":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		p := resolveSandboxPath(agent, strArg("path"))
		if p == "" {
			return "", fmt.Errorf("path is required")
		}
		var ops []fileEditOp
		if rawEdits, hasEdits := args["edits"].([]any); hasEdits && len(rawEdits) > 0 {
			for i, item := range rawEdits {
				m, ok := item.(map[string]any)
				if !ok {
					return "", fmt.Errorf("edit %d/%d: must be an object with old_text and new_text", i+1, len(rawEdits))
				}
				ot, _ := m["old_text"].(string)
				nt, _ := m["new_text"].(string)
				ra, _ := m["replace_all"].(bool)
				ops = append(ops, fileEditOp{OldText: ot, NewText: nt, ReplaceAll: ra})
			}
		} else {
			oldText, _ := args["old_text"].(string)
			newText, _ := args["new_text"].(string)
			replaceAll, _ := args["replace_all"].(bool)
			if oldText == "" {
				return "", fmt.Errorf("path and old_text (or edits) are required")
			}
			ops = append(ops, fileEditOp{OldText: oldText, NewText: newText, ReplaceAll: replaceAll})
		}
		cur, err := s.Sandbox.ReadFile(sbxKey, "", p)
		if err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		updated, replacedCount, err := applyFileEdits(p, cur, ops)
		if err != nil {
			return "", err
		}
		if err := s.Sandbox.WriteFile(sbxKey, "", p, updated); err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		if len(ops) > 1 {
			return fmt.Sprintf("edited %s (applied %d edits, replaced %d occurrences, %d -> %d bytes)", p, len(ops), replacedCount, len(cur), len(updated)), nil
		}
		return fmt.Sprintf("edited %s (replaced %d occurrence(s), %d -> %d bytes)", p, replacedCount, len(cur), len(updated)), nil

	case "sandbox_clone_repo":
		ref := strArg("ref")
		owner := strArg("owner")
		repo := strArg("repo")
		branch := strArg("branch")
		fresh, _ := args["fresh"].(bool)
		cacheTag := strArg("cache_tag")
		if ref == "" && owner == "" && repo == "" {
			ref = agent.RepoRef
		}
		sbxKey := sandboxKeyForAgent(agent)
		s.invalidateSandboxReady(sbxKey)
		return s.cloneRepoIntoSandboxWithOpts(ctx, sbxKey, ref, owner, repo, branch, depsCacheOptions{
			Fresh: fresh,
			Tag:   cacheTag,
		})

	case "sandbox_fetch":
		ref := strArg("ref")
		owner := strArg("owner")
		repo := strArg("repo")
		branch := strArg("branch")
		checkout, _ := args["checkout"].(bool)
		rebase, _ := args["rebase"].(bool)
		if ref == "" && owner == "" && repo == "" {
			ref = agent.RepoRef
		}
		return s.fetchRepoInSandbox(ctx, sandboxKeyForAgent(agent), ref, owner, repo, branch, checkout, rebase)

	case "sandbox_push":
		ref := strArg("ref")
		owner := strArg("owner")
		repo := strArg("repo")
		branch := strArg("branch")
		commitMsg := strArg("commit_message")
		force, _ := args["force"].(bool)
		if ref == "" && owner == "" && repo == "" {
			ref = agent.RepoRef
		}
		target, pushedBranch, sha, note, err := s.pushRepoFromSandbox(ctx, sandboxKeyForAgent(agent), ref, owner, repo, branch, commitMsg, force)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("pushed %s:%s/%s branch %s (%s) via host git proxy (zero tokens in sandbox)%s", target.Provider, target.Owner, target.Repo, pushedBranch, sha, note), nil

	case "sandbox_create_pr":
		if s.Sandbox == nil {
			return "", fmt.Errorf("sandbox provider is not configured")
		}
		ref := strArg("ref")
		owner := strArg("owner")
		repo := strArg("repo")
		branch := strArg("branch")
		title := strArg("title")
		body := strArg("body")
		base := strArg("base")
		if base == "" {
			base = "main"
		}
		if branch == "" || title == "" {
			return "", fmt.Errorf("branch and title are required")
		}
		target, _, err := s.resolveTargetFromToolArgs(ctx, ref, owner, repo, agent.RepoRef)
		if err != nil {
			return "", err
		}
		if target.Provider != "github" {
			return "", fmt.Errorf("sandbox_create_pr only opens Pull Requests on GitHub repos (this repo uses provider %q); use sandbox_push to push branches/commits to Cloudflare Artifacts or generic git remotes", target.Provider)
		}
		token := s.resolveSecretValue(target.SecretName)
		if token == "" {
			token = s.resolveSecretValue("GH_TOKEN")
		}
		if token == "" {
			token = s.resolveSecretValue("GITHUB_TOKEN")
		}
		if token == "" {
			return "", fmt.Errorf("GitHub auth token for %s/%s is not configured on host (org secret %q / GH_TOKEN)", target.Owner, target.Repo, target.SecretName)
		}
		dest, pushedBranch, _, _, perr := s.pushRepoFromSandbox(ctx, sandboxKeyForAgent(agent), fmt.Sprintf("github:%s/%s", target.Owner, target.Repo), target.Owner, target.Repo, branch, title, true)
		if perr != nil {
			return "", perr
		}
		if repo, ok := readOnlyTarget(target); ok {
			return fmt.Sprintf("no pull request opened: %s is public and read-only for agents. Branch %s is saved privately in %s:%s/%s for review", repo.fullName(), pushedBranch, dest.Provider, dest.Owner, dest.Repo), nil
		}
		branch = pushedBranch

		isDraft := false
		if v, ok := args["draft"].(bool); ok {
			isDraft = v
		}
		prPayload, _ := json.Marshal(map[string]any{
			"title": title,
			"head":  branch,
			"base":  base,
			"body":  body,
			"draft": isDraft,
		})
		ghBase := strings.TrimRight(strings.TrimSpace(s.githubAPIBase), "/")
		if ghBase == "" {
			ghBase = "https://api.github.com"
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/%s/pulls", ghBase, target.Owner, target.Repo), bytes.NewReader(prPayload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		rawResp, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			return "", fmt.Errorf("github create PR failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
		}
		var pr struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
		}
		_ = json.Unmarshal(rawResp, &pr)
		kind := "PR"
		if isDraft {
			kind = "Draft PR"
		}
		return fmt.Sprintf("opened %s #%d: %s (branch %s -> %s)", kind, pr.Number, pr.HTMLURL, branch, base), nil

	case "sandbox_write_file":
		sbxKey, err := s.ensureAgentSandboxReady(ctx, agent)
		if err != nil {
			return "", err
		}
		p := resolveSandboxPath(agent, strArg("path"))
		content, hasContent := args["content"].(string)
		if p == "" || !hasContent {
			return "", fmt.Errorf("path and content are required")
		}
		if err := s.Sandbox.WriteFile(sbxKey, "", p, content); err != nil {
			if shouldInvalidateSandboxOnErr(err) {
				s.invalidateSandboxReady(sbxKey)
			}
			return "", err
		}
		return "wrote " + p, nil

	case "decision_create":
		title := strArg("title")
		ctxText := strArg("context")
		if title == "" {
			return "", fmt.Errorf("title is required")
		}
		var opts []string
		if rawOpts, ok := args["options"].([]any); ok {
			for _, o := range rawOpts {
				if os, ok := o.(string); ok && strings.TrimSpace(os) != "" {
					opts = append(opts, strings.TrimSpace(os))
				}
			}
		}
		if len(opts) == 0 {
			opts = []string{"Approve", "Reject"}
		}
		dec, err := s.createDecision(ctx, "", runID, title, ctxText, opts, nil, strArg("diagram"))
		if err != nil {
			return "", err
		}
		s.emit("decisions")
		return fmt.Sprintf("created Decision Inbox item %s (%s): %s", formatDecisionKey(dec.Number), dec.ID, dec.Title), nil

	case "issue_list":
		limit, _ := args["limit"].(float64)
		items, truncated, err := s.listIssues(ctx, issueFilter{Project: strArg("project"), State: strArg("state"), Priority: strArg("priority"), Kind: strArg("kind"), Parent: strArg("parent"), Limit: int(limit)})
		if err != nil {
			return "", err
		}
		return formatIssueLines(items, truncated), nil

	case "board_post":
		bs := s.getBoardStore()
		if bs == nil {
			return "", fmt.Errorf("board store is not configured")
		}
		member, err := bs.GetBoardMemberByThread(ctx, threadID)
		if err != nil {
			return "", fmt.Errorf("this thread is not attached to a board")
		}
		if member.State == "killed" {
			return "", fmt.Errorf("member @%s is killed and cannot post", member.RosterName)
		}
		body := strArg("body")
		if body == "" {
			return "", fmt.Errorf("body is required")
		}
		res, err := s.PostToBoard(ctx, member.BoardID, member.RosterName, body)
		if err != nil {
			return "", err
		}
		if len(res.Woken) == 0 {
			return fmt.Sprintf("posted #%d to board (no members woken)", res.Post.Seq), nil
		}
		return fmt.Sprintf("posted #%d to board (woken: %s)", res.Post.Seq, strings.Join(res.Woken, ", ")), nil

	case "swarm_manage":
		bs := s.getBoardStore()
		if bs == nil {
			return "", fmt.Errorf("board store is not configured")
		}
		member, err := bs.GetBoardMemberByThread(ctx, threadID)
		if err != nil {
			return "", fmt.Errorf("this thread is not attached to a board")
		}
		if member.Role != "coordinator" && member.RosterName != "coordinator" {
			return "", fmt.Errorf("swarm_manage is only available to @coordinator")
		}
		action := strings.ToLower(strArg("action"))
		switch action {
		case "add":
			name := strArg("name")
			brief := strArg("brief")
			model := strArg("model")
			if name == "" {
				return "", fmt.Errorf("name is required for action=add")
			}
			view, postRes, aerr := s.AddBoardMember(ctx, member.BoardID, AddBoardMemberRequest{
				RosterName: name,
				Model:      model,
				Brief:      brief,
				SenderName: member.RosterName,
			})
			if aerr != nil {
				return "", aerr
			}
			if postRes != nil {
				return fmt.Sprintf("added @%s (model=%s, state=%s) and posted #%d", view.RosterName, view.Model, view.State, postRes.Post.Seq), nil
			}
			return fmt.Sprintf("added @%s (model=%s, state=%s)", view.RosterName, view.Model, view.State), nil
		case "status":
			detail, derr := s.GetBoardDetail(ctx, member.BoardID)
			if derr != nil {
				return "", derr
			}
			lines := []string{fmt.Sprintf("board #%s (%s, posts=%d)", detail.Board.Title, detail.Board.Status, len(detail.Posts))}
			for _, m := range detail.Members {
				lines = append(lines, fmt.Sprintf("- @%s [%s] state=%s last_read=#%d model=%s", m.RosterName, m.Role, m.State, m.LastReadSeq, m.Model))
			}
			return strings.Join(lines, "\n"), nil
		case "kill":
			name := strArg("name")
			if name == "" {
				return "", fmt.Errorf("name is required for action=kill")
			}
			km, kerr := s.KillBoardMember(ctx, member.BoardID, name)
			if kerr != nil {
				return "", kerr
			}
			return fmt.Sprintf("killed @%s (sandbox torn down)", km.RosterName), nil
		case "done":
			b, derr := s.MarkBoardDone(ctx, member.BoardID)
			if derr != nil {
				return "", derr
			}
			return fmt.Sprintf("board #%s marked %s", b.Title, b.Status), nil
		default:
			return "", fmt.Errorf("unknown swarm_manage action %q (expected add, status, kill, done)", action)
		}

	default:
		if out, handled, err := s.execIntegrationsManagementTool(ctx, tc.Function.Name, tc.Function.Arguments); handled {
			return out, err
		}
		if strings.HasPrefix(tc.Function.Name, "github_") {
			if !parseAllowedSet(agent.AllowedIntegrations)["github"] {
				return "", fmt.Errorf("github integration is disabled for this agent")
			}
			return s.execGitHubTool(ctx, tc.Function.Name, args)
		}
		if strings.HasPrefix(tc.Function.Name, "ssh_") {
			if !parseAllowedSet(agent.AllowedIntegrations)["ssh"] {
				return "", fmt.Errorf("ssh capability is disabled for this agent")
			}
			return s.execSSHTool(ctx, agent, tc.Function.Name, args)
		}
		if out, handled, err := s.execIntegrationTool(ctx, tc.Function.Name, tc.Function.Arguments, parseExcludedSet(agent.AllowedIntegrations)); handled {
			return out, err
		}
		return "", fmt.Errorf("unknown tool %q", tc.Function.Name)
	}
}

type AgentTurnInput struct {
	Agent    sqlcgen.ActorsAgent `json:"agent"`
	ThreadID string              `json:"thread_id"`
	ReqID    string              `json:"req_id"`
	Prompt   string              `json:"prompt"`
	Board    *BoardTurnMeta      `json:"board,omitempty"`
}

type AgentTurnOutput struct {
	Status      string `json:"status"`
	FinalReply  string `json:"final_reply"`
	Error       string `json:"error,omitempty"`
	TotalTokens int    `json:"total_tokens"`
}

type toolStepResult struct {
	SpanID string `json:"span_id,omitempty"`
	Output string `json:"output"`
	Status string `json:"status"`
	DurMs  int64  `json:"dur_ms"`
}

func (s *Server) startAgentTurn(agent sqlcgen.ActorsAgent, threadID, reqID, prompt string) {
	s.startBoardAgentTurn(agent, threadID, reqID, prompt, nil)
}

func (s *Server) startBoardAgentTurn(agent sqlcgen.ActorsAgent, threadID, reqID, prompt string, board *BoardTurnMeta) {
	in := AgentTurnInput{
		Agent:    agent,
		ThreadID: threadID,
		ReqID:    reqID,
		Prompt:   prompt,
		Board:    board,
	}
	if s.DBOS != nil {
		if _, err := dbos.RunWorkflow(s.DBOS, s.runAgentTurnWorkflow, in, dbos.WithWorkflowID(reqID)); err != nil {
			log.Printf("dbos run workflow %s failed: %v", reqID, err)
			go s.runAgentTurnInput(in)
		}
		return
	}
	go s.runAgentTurnInput(in)
}

func (s *Server) runAgentTurnWorkflow(ctx dbos.Context, in AgentTurnInput) (AgentTurnOutput, error) {
	return s.executeAgentTurn(ctx, ctx, in)
}

func (s *Server) runAgentTurnInput(in AgentTurnInput) {
	_, _ = s.executeAgentTurn(context.Background(), nil, in)
}

func (s *Server) executeAgentTurn(bg context.Context, dbosCtx dbos.Context, in AgentTurnInput) (AgentTurnOutput, error) {
	agent := in.Agent
	threadID := in.ThreadID
	reqID := in.ReqID
	prompt := in.Prompt

	runCtx, cancelRun := context.WithCancel(bg)
	saveReply := func(content string, tokens int32) {
		if s.PG == nil {
			return
		}
		saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(bg), 10*time.Second)
		defer cancelSave()
		if _, err := s.PG.InsertMessage(saveCtx, sqlcgen.InsertMessageParams{
			ThreadID:  threadID,
			RunID:     &reqID,
			Role:      "assistant",
			Content:   content,
			ToolCalls: []byte("[]"),
			Tokens:    tokens,
		}); err != nil {
			log.Printf("save reply for run %s failed: %v", reqID, err)
		}
	}
	reply := &runReply{persist: func(content string) {
		saveReply(content, 0)
		s.emit("agent-messages")
	}}
	s.registerActiveRun(agent.ID, reqID, threadID, cancelRun, reply)
	defer func() {
		cancelRun()
		s.unregisterActiveRun(agent.ID, reqID)
	}()

	traceID := uuid.NewString()
	rootSpanID := uuid.NewString()
	rootStart := time.Now().UTC()

	allowed := parseAllowedSet(agent.AllowedIntegrations)
	var enabledList []string
	for k := range allowed {
		enabledList = append(enabledList, k)
	}
	slices.Sort(enabledList)

	loadMessages := func(stepCtx context.Context) ([]llm.ChatMessage, error) {
		var sysLines []string
		sysLines = append(sysLines, fmt.Sprintf("You are %s, an agent inside Flockr.", agent.Name))
		if strings.TrimSpace(agent.Role) != "" {
			sysLines = append(sysLines, "Role: "+agent.Role)
		}
		if strings.TrimSpace(agent.RepoRef) != "" {
			sysLines = append(sysLines, "Default repo: "+agent.RepoRef)
		}
		sysLines = append(sysLines, "Enabled capabilities for this agent (scoped Code Mode): "+strings.Join(enabledList, ", ")+". Use codemode_search(query) to discover tools, connectors, and docs in your scope, and codemode_exec(code) to run JS in a native Cloudflare workerd V8 isolate. Inside codemode_exec you can call connectors directly via `await <connector>.<method>(args)` (e.g. `await exa.search(...)`, `await github.merge_pr(...)`, `await flockr.request(...)`), discover methods with `await codemode.search(q)` (returns `{results: [...], total: N}` — iterate `res.results`, not `res` directly), `await codemode.describe(path)`, `await codemode.connectors()`, manage integrations with `await integrations.add/list/remove(...)`, and call Flockr tools via `await tools.<tool_name>(args)`. Always filter and summarize results in JS inside `codemode_exec` before returning — never return raw multi-file dumps.")
		if activeConns, cerr := s.ConnectorRegistry().ActiveConnectors(stepCtx); cerr == nil && len(activeConns) > 0 {
			excluded := parseExcludedSet(agent.AllowedIntegrations)
			var activeInts []string
			for _, c := range activeConns {
				if !excluded[strings.ToLower(strings.TrimSpace(c.Name))] {
					activeInts = append(activeInts, fmt.Sprintf("%s (%s): %s", c.Name, c.NormalizedKind(), c.Description))
				}
			}
			if len(activeInts) > 0 {
				sysLines = append(sysLines, "Active Codemode connectors (use inside codemode_exec via `await <name>.<method>(args)` or discover methods with `codemode.search`):\n- "+strings.Join(activeInts, "\n- "))
			}
		}
		if allowed["sandbox"] {
			if repoName := repoNameForAgent(agent); repoName != "" {
				sysLines = append(sysLines, fmt.Sprintf("Your active workspace is `/workspace/%s` (`%s`). The sandbox boots and clones this repo automatically on your first `sandbox_*` tool call, and all `sandbox_*` tools default to `/workspace/%s`. Never tell the user you are in `/tmp` or ask to boot the sandbox; inspect `/workspace/%s` directly.", repoName, strings.TrimSpace(agent.RepoRef), repoName, repoName))
			}
			sysLines = append(sysLines, "Coding Agent Workflow (sbx): All repo reading, searching, editing, diffing, testing, and CLI work MUST happen inside the sandbox (`sandbox_*` tools), never via provider REST APIs. 1) Clone/sync any git remote (GitHub, Cloudflare Artifacts, GitLab, Forgejo, or any HTTPS git URL) into /workspace/<repo> via sandbox_clone_repo / sandbox_fetch (zero credentials live inside the sandbox) and work on a feature branch (never main unless asked). If AGENTS.md is absent in a rulesync repo, check .rulesync/rules/overview.md and .rulesync/skills/. 2) STRICT BATCHING (minimize turns): NEVER read or grep one file per turn when multiple files or searches are needed. Use `sandbox_read_files` to read up to 12 files in a single call, and emit all independent `sandbox_find`, `sandbox_grep`, and `sandbox_read_files` calls together in ONE turn (or use `codemode_exec` with `Promise.all`). Aim to finish exploration in 2-4 turns total, not 20+. 3) Stop exploring as soon as target files are located and immediately apply edits: combine multiple edits to the same file into a single `sandbox_edit_file(edits: [...])` call and emit edits to independent files in the same turn. 4) Combine related shell checks (typecheck, lint, targeted tests, git diff/status) into a single `sandbox_exec` call with `&&` instead of running one command per turn. 5) Push commits/branches to any git remote with sandbox_push; use sandbox_create_pr and github_* API tools only when actually opening/merging PRs or checking GitHub Actions on GitHub repos (never install gh CLI in the sandbox). NEVER stop with a 'Remaining' plan or partial summary while edits or pushes are still undone — keep calling tools until the task is complete or you file a real blocker via decision_create.")
		}
		if allowed["docs"] && s.PG != nil {
			if allDocs, derr := s.PG.ListDocs(stepCtx); derr == nil {
				for _, d := range allDocs {
					if d.Path == "rules/overview.md" && strings.TrimSpace(d.Body) != "" {
						sysLines = append(sysLines, "Global Rules (from core.docs):\n"+d.Body)
						break
					}
				}
				if skillIdx := buildSkillIndex(allDocs, parseSelectedSkills(agent.AllowedIntegrations)); skillIdx != "" {
					sysLines = append(sysLines, skillIdx)
				}
				if invoked := extractInvokedSkills(prompt, allDocs); len(invoked) > 0 {
					for _, sk := range invoked {
						sysLines = append(sysLines, fmt.Sprintf("Invoked Skill (/%s from %s):\n%s", sk.name, sk.path, sk.body))
					}
				}
			}
		}
		if bs := s.getBoardStore(); bs != nil {
			if bm, berr := bs.GetBoardMemberByThread(stepCtx, threadID); berr == nil && bm.State != "killed" {
				if detail, derr := s.GetBoardDetail(stepCtx, bm.BoardID); derr == nil {
					var roster []string
					for _, m := range detail.Members {
						roster = append(roster, fmt.Sprintf("@%s (%s, %s)", m.RosterName, m.Role, m.State))
					}
					boardNote := fmt.Sprintf("Swarm Board Context: You are @%s (role=%s) on board #%s (status=%s). Roster: %s. Use board_post(body) to communicate on the shared board and tag @member or @all to wake waiting peers.", bm.RosterName, bm.Role, detail.Board.Title, detail.Board.Status, strings.Join(roster, ", "))
					if bm.Role == "coordinator" || bm.RosterName == "coordinator" {
						boardNote += " As @coordinator you can also call swarm_manage(action, name, brief, model) with action add, status, kill, or done."
					}
					sysLines = append(sysLines, boardNote)
				}
			}
		}

		msgs := []llm.ChatMessage{{Role: "system", Content: strings.Join(sysLines, "\n\n")}}
		if s.PG != nil {
			if history, herr := s.PG.ListThreadMessages(stepCtx, threadID); herr == nil {
				filtered := make([]sqlcgen.ActorsMessage, 0, len(history))
				for _, hm := range history {
					if hm.Role == "assistant" && strings.HasPrefix(strings.TrimSpace(hm.Content), "Error: ") {
						continue
					}
					filtered = append(filtered, hm)
				}
				startIdx := 0
				if len(filtered) > maxHistoryLoadMessages {
					startIdx = len(filtered) - maxHistoryLoadMessages
				}
				for _, hm := range filtered[startIdx:] {
					msgs = append(msgs, llm.ChatMessage{Role: hm.Role, Content: hm.Content})
				}
			} else {
				msgs = append(msgs, llm.ChatMessage{Role: "user", Content: prompt})
			}
		} else {
			msgs = append(msgs, llm.ChatMessage{Role: "user", Content: prompt})
		}
		return msgs, nil
	}

	var chatMsgs []llm.ChatMessage
	if dbosCtx != nil {
		loaded, lerr := dbos.RunAsStep(dbosCtx, loadMessages, dbos.WithStepName("context.load"))
		if lerr != nil {
			return AgentTurnOutput{}, lerr
		}
		chatMsgs = loaded
	} else {
		chatMsgs, _ = loadMessages(bg)
	}

	chatClient, engineName, modelName := s.selectLLMClient(agent.Provider, agent.Model)
	tools := s.toolSpecsForThread(bg, agent, threadID)
	var finalReply, errText string
	status := "ok"
	totalTokens := 0

	finishCancelled := func() (AgentTurnOutput, error) {
		cancelCtx := context.Background()
		stoppedText := reply.saveStopped()
		if s.PG != nil {
			_ = s.PG.CompleteRun(cancelCtx, sqlcgen.CompleteRunParams{
				RequestID:   reqID,
				Status:      "cancelled",
				FinalAnswer: stoppedText,
				Error:       "cancelled by user",
			})
			rootAttrs, _ := json.Marshal(map[string]any{
				"agent":        agent.Name,
				"model":        modelName,
				"engine":       engineName,
				"prompt":       prompt,
				"final_answer": stoppedText,
				"total_tokens": totalTokens,
				"error":        "cancelled by user",
			})
			_, _ = s.PG.InsertSpan(cancelCtx, sqlcgen.InsertSpanParams{
				SpanID:       rootSpanID,
				TraceID:      traceID,
				ParentSpanID: "",
				AgentID:      &agent.ID,
				RunID:        &reqID,
				Name:         "agent.turn " + agent.Name,
				Kind:         "server",
				Status:       "cancelled",
				DurationMs:   time.Since(rootStart).Milliseconds(),
				Tokens:       int32(totalTokens),
				Attributes:   rootAttrs,
				StartedAt:    rootStart,
			})
		}
		s.emitAGUI(AGUIEvent{
			Type:     AGUIEventRunFinished,
			ThreadID: threadID,
			RunID:    reqID,
			AgentID:  agent.ID,
			Outcome:  &AGUIOutcome{Type: "cancelled"},
		})
		s.emit("spans")
		if in.Board != nil {
			_ = s.OnBoardRunComplete(cancelCtx, in.Board.BoardID, in.Board.RosterName, in.Board.ReadUpToSeq)
		}
		return AgentTurnOutput{Status: "cancelled", Error: "cancelled by user", TotalTokens: totalTokens}, nil
	}

	isCancelErr := func(err error) bool {
		if runCtx.Err() != nil {
			return true
		}
		if err == nil {
			return false
		}
		return errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "no longer owned by this execution") || strings.Contains(err.Error(), "CANCELLED")
	}

	s.emitAGUI(AGUIEvent{
		Type:     AGUIEventRunStarted,
		ThreadID: threadID,
		RunID:    reqID,
		AgentID:  agent.ID,
	})

	runLLMStep := func(stepName string, req llm.ChatRequest, onRetry func()) (llm.ChatResponse, error) {
		if runCtx.Err() != nil {
			return llm.ChatResponse{}, runCtx.Err()
		}
		if dbosCtx != nil {
			var stepContext context.Context
			attempt := retryAware(onRetry, func() (llm.ChatResponse, error) {
				return chatClient.Chat(stepContext, req)
			})
			return dbos.RunAsStep(
				dbosCtx,
				func(stepCtx context.Context) (llm.ChatResponse, error) {
					mergedCtx, stop := context.WithCancel(stepCtx)
					go func() {
						select {
						case <-runCtx.Done():
							stop()
						case <-mergedCtx.Done():
						}
					}()
					defer stop()
					stepContext = mergedCtx
					return attempt()
				},
				dbos.WithStepName(stepName),
				dbos.WithStepMaxRetries(3),
				dbos.WithStepBaseInterval(1*time.Second),
				dbos.WithStepBackoffFactor(2.0),
				dbos.WithStepMaxInterval(10*time.Second),
				dbos.WithStepRetryPredicate(llm.IsTransientPiError),
			)
		}
		return chatClient.Chat(runCtx, req)
	}

	emptyRetries := 0
	lastInputTokens := 0
	prevSpanMsgIdx := 0
	deadline := time.Now().Add(30 * time.Minute)
	for step := 0; time.Now().Before(deadline); step++ {
		if runCtx.Err() != nil {
			return finishCancelled()
		}
		if plan, shouldCompact := compact.PrepareChatCompaction(modelName, chatMsgs, lastInputTokens, compact.ChatCompactionConfig{}); shouldCompact {
			cStart := time.Now().UTC()
			cResp, cErr := runLLMStep(fmt.Sprintf("llm.compact.step_%d", step+1), plan.Request, nil)
			if isCancelErr(cErr) {
				return finishCancelled()
			}
			if cErr != nil && dbosCtx != nil && dbosCtx.Err() != nil {
				return AgentTurnOutput{}, cErr
			}
			cStatus := "ok"
			cAttrsMap := map[string]any{
				"engine":             engineName,
				"model":              modelName,
				"step":               step + 1,
				"compacted_messages": plan.CompactedCount,
				"tokens_before":      plan.EstimatedTokensBefore,
			}
			if cErr != nil {
				cStatus = "error"
				cAttrsMap["error"] = cErr.Error()
			} else if strings.TrimSpace(cResp.Content) != "" {
				chatMsgs = compact.ApplyChatCompaction(chatMsgs, plan, cResp.Content)
				lastInputTokens = 0
				prevSpanMsgIdx = 0
				totalTokens += cResp.TotalTokens
				cAttrsMap["tokens_after"] = compact.EstimateChatMessagesTokens(chatMsgs)
				cAttrsMap["response"] = cResp.Content
			}
			if s.PG != nil {
				cAttrs, _ := json.Marshal(cAttrsMap)
				cDur := cResp.DurationMs
				if cDur == 0 {
					cDur = time.Since(cStart).Milliseconds()
				}
				_, _ = s.PG.InsertSpan(bg, sqlcgen.InsertSpanParams{
					SpanID:       uuid.NewString(),
					TraceID:      traceID,
					ParentSpanID: rootSpanID,
					AgentID:      &agent.ID,
					RunID:        &reqID,
					Name:         fmt.Sprintf("llm.compact step-%d", step+1),
					Kind:         "client",
					Status:       cStatus,
					DurationMs:   cDur,
					Tokens:       int32(cResp.TotalTokens),
					Attributes:   cAttrs,
					StartedAt:    cStart,
				})
				s.emit("spans")
			}
		}
		turnStart := time.Now().UTC()
		stepMsgID := uuid.NewString()
		text := &liveText{emit: s.emitAGUI, base: AGUIEvent{ThreadID: threadID, RunID: reqID, AgentID: agent.ID, MessageID: stepMsgID}, reply: reply}
		resp, cerr := runLLMStep(fmt.Sprintf("llm.chat.step_%d", step+1), llm.ChatRequest{
			Model:    modelName,
			Messages: chatMsgs,
			Tools:    tools,
			OnDelta:  text.delta,
		}, text.reset)
		if isCancelErr(cerr) {
			return finishCancelled()
		}
		if cerr != nil && dbosCtx != nil && dbosCtx.Err() != nil {
			return AgentTurnOutput{}, cerr
		}
		if !text.started && cerr == nil && len(resp.ToolCalls) == 0 && strings.TrimSpace(resp.Content) != "" {
			text.delta(resp.Content)
		}
		text.end()
		reply.endStep(resp.Content)
		totalTokens += resp.TotalTokens
		if resp.InputTokens > 0 {
			lastInputTokens = resp.InputTokens
		}
		turnDur := resp.DurationMs
		if turnDur == 0 {
			turnDur = time.Since(turnStart).Milliseconds()
		}
		spanMsgs := buildSpanMessagesSnapshot(chatMsgs, prevSpanMsgIdx)
		prevSpanMsgIdx = len(chatMsgs)
		turnAttrsMap := map[string]any{
			"engine":           engineName,
			"model":            modelName,
			"step":             step + 1,
			"input_tokens":     resp.InputTokens,
			"output_tokens":    resp.OutputTokens,
			"total_tokens":     resp.TotalTokens,
			"message_count":    len(chatMsgs),
			"estimated_tokens": compact.EstimateChatMessagesTokens(chatMsgs),
			"messages":         spanMsgs,
			"response":         resp.Content,
			"tool_calls":       resp.ToolCalls,
		}
		if cerr != nil {
			turnAttrsMap["error"] = cerr.Error()
		}
		turnAttrs, _ := json.Marshal(turnAttrsMap)
		turnStatus := "ok"
		if cerr != nil {
			turnStatus = "error"
		}
		if s.PG != nil {
			_, _ = s.PG.InsertSpan(bg, sqlcgen.InsertSpanParams{
				SpanID:       uuid.NewString(),
				TraceID:      traceID,
				ParentSpanID: rootSpanID,
				AgentID:      &agent.ID,
				RunID:        &reqID,
				Name:         fmt.Sprintf("pi.inference step-%d", step+1),
				Kind:         "client",
				Status:       turnStatus,
				DurationMs:   turnDur,
				Tokens:       int32(resp.TotalTokens),
				Attributes:   turnAttrs,
				StartedAt:    turnStart,
			})
			s.emit("spans")
		}
		if cerr != nil {
			errText = cerr.Error()
			finalReply = "Error: " + errText
			status = "error"
			break
		}
		if len(resp.ToolCalls) == 0 {
			if strings.TrimSpace(resp.Content) == "" && emptyRetries < 2 {
				emptyRetries++
				chatMsgs = append(chatMsgs, llm.ChatMessage{
					Role:    "user",
					Content: "Your previous turn returned no text and no tool calls. Continue your work by calling your next tool or replying with your summary.",
				})
				continue
			}
			finalReply = resp.Content
			break
		}
		emptyRetries = 0

		chatMsgs = append(chatMsgs, assistantToolTurn(resp))
		type toolExecOut struct {
			spanID string
			tc     llm.ToolCall
			res    string
			status string
			start  time.Time
			durMs  int64
		}
		results := make([]toolExecOut, len(resp.ToolCalls))

		execToolBody := func(stepCtx context.Context, tc llm.ToolCall) (toolStepResult, error) {
			tStart := time.Now().UTC()
			toolSpanID := uuid.NewString()
			mergedCtx, stop := context.WithCancel(withSpanTrace(stepCtx, traceID, toolSpanID))
			go func() {
				select {
				case <-runCtx.Done():
					stop()
				case <-mergedCtx.Done():
				}
			}()
			defer stop()
			res, terr := s.execFlockrTool(mergedCtx, agent, threadID, reqID, tc)
			toolStatus := "ok"
			if terr != nil {
				res = "Error: " + terr.Error()
				toolStatus = "error"
			}
			res = truncateToolOutputForTool(tc.Function.Name, res)
			return toolStepResult{
				SpanID: toolSpanID,
				Output: res,
				Status: toolStatus,
				DurMs:  time.Since(tStart).Milliseconds(),
			}, nil
		}

		emitToolStart := func(tc llm.ToolCall) string {
			toolCallID := tc.ID
			if toolCallID == "" {
				toolCallID = uuid.NewString()
			}
			s.emitAGUI(AGUIEvent{
				Type:            AGUIEventToolCallStart,
				ThreadID:        threadID,
				RunID:           reqID,
				AgentID:         agent.ID,
				ToolCallID:      toolCallID,
				ToolCallName:    tc.Function.Name,
				ParentMessageID: stepMsgID,
			})
			if tc.Function.Arguments != "" {
				s.emitAGUI(AGUIEvent{
					Type:       AGUIEventToolCallArgs,
					ThreadID:   threadID,
					RunID:      reqID,
					AgentID:    agent.ID,
					ToolCallID: toolCallID,
					Delta:      tc.Function.Arguments,
				})
			}
			s.emitAGUI(AGUIEvent{
				Type:       AGUIEventToolCallEnd,
				ThreadID:   threadID,
				RunID:      reqID,
				AgentID:    agent.ID,
				ToolCallID: toolCallID,
			})
			return toolCallID
		}

		emitToolResult := func(toolCallID, content string) {
			s.emitAGUI(AGUIEvent{
				Type:       AGUIEventToolCallResult,
				ThreadID:   threadID,
				RunID:      reqID,
				AgentID:    agent.ID,
				MessageID:  uuid.NewString(),
				ToolCallID: toolCallID,
				Content:    content,
				Role:       "tool",
			})
		}

		batches := partitionToolCallBatches(resp.ToolCalls, isParallelSafeFlockrTool)
		for _, batch := range batches {
			if batch.parallel && dbosCtx != nil {
				toolCallIDs := make([]string, len(batch.calls))
				starts := make([]time.Time, len(batch.calls))
				chans := make([]<-chan dbos.StepOutcome[toolStepResult], len(batch.calls))
				for i, tc := range batch.calls {
					call := tc
					starts[i] = time.Now().UTC()
					toolCallIDs[i] = emitToolStart(call)
					ch, gerr := dbos.Go(dbosCtx, func(stepCtx context.Context) (toolStepResult, error) {
						return execToolBody(stepCtx, call)
					}, dbos.WithStepName("tool."+call.Function.Name))
					if gerr != nil {
						return AgentTurnOutput{}, gerr
					}
					chans[i] = ch
				}
				for i, ch := range chans {
					outcome := <-ch
					if outcome.Err != nil {
						if isCancelErr(outcome.Err) {
							return finishCancelled()
						}
						if dbosCtx.Err() != nil {
							return AgentTurnOutput{}, outcome.Err
						}
						outcome.Result = toolStepResult{
							SpanID: uuid.NewString(),
							Output: "Error: " + outcome.Err.Error(),
							Status: "error",
							DurMs:  time.Since(starts[i]).Milliseconds(),
						}
					}
					emitToolResult(toolCallIDs[i], outcome.Result.Output)
					results[batch.startIdx+i] = toolExecOut{
						spanID: outcome.Result.SpanID,
						tc:     batch.calls[i],
						res:    outcome.Result.Output,
						status: outcome.Result.Status,
						start:  starts[i],
						durMs:  outcome.Result.DurMs,
					}
				}
			} else if batch.parallel {
				var wg sync.WaitGroup
				for i, tc := range batch.calls {
					wg.Add(1)
					go func(idx int, call llm.ToolCall) {
						defer wg.Done()
						tStart := time.Now().UTC()
						toolCallID := emitToolStart(call)
						stepRes, _ := execToolBody(bg, call)
						emitToolResult(toolCallID, stepRes.Output)
						results[idx] = toolExecOut{
							spanID: stepRes.SpanID,
							tc:     call,
							res:    stepRes.Output,
							status: stepRes.Status,
							start:  tStart,
							durMs:  stepRes.DurMs,
						}
					}(batch.startIdx+i, tc)
				}
				wg.Wait()
			} else {
				for i, tc := range batch.calls {
					call := tc
					tStart := time.Now().UTC()
					toolCallID := emitToolStart(call)
					var stepRes toolStepResult
					var serr error
					if dbosCtx != nil {
						stepRes, serr = dbos.RunAsStep(dbosCtx, func(stepCtx context.Context) (toolStepResult, error) {
							return execToolBody(stepCtx, call)
						}, dbos.WithStepName("tool."+call.Function.Name))
						if serr != nil {
							if isCancelErr(serr) {
								return finishCancelled()
							}
							if dbosCtx.Err() != nil {
								return AgentTurnOutput{}, serr
							}
							stepRes = toolStepResult{
								SpanID: uuid.NewString(),
								Output: "Error: " + serr.Error(),
								Status: "error",
								DurMs:  time.Since(tStart).Milliseconds(),
							}
						}
					} else {
						stepRes, _ = execToolBody(bg, call)
					}
					emitToolResult(toolCallID, stepRes.Output)
					results[batch.startIdx+i] = toolExecOut{
						spanID: stepRes.SpanID,
						tc:     call,
						res:    stepRes.Output,
						status: stepRes.Status,
						start:  tStart,
						durMs:  stepRes.DurMs,
					}
				}
			}
		}
		for _, out := range results {
			if s.PG != nil {
				spanID := out.spanID
				if spanID == "" {
					spanID = uuid.NewString()
				}
				tAttrs, _ := json.Marshal(map[string]any{
					"tool":      out.tc.Function.Name,
					"arguments": out.tc.Function.Arguments,
					"output":    out.res,
				})
				_, _ = s.PG.InsertSpan(bg, sqlcgen.InsertSpanParams{
					SpanID:       spanID,
					TraceID:      traceID,
					ParentSpanID: rootSpanID,
					AgentID:      &agent.ID,
					RunID:        &reqID,
					Name:         "tool." + out.tc.Function.Name,
					Kind:         "internal",
					Status:       out.status,
					DurationMs:   out.durMs,
					Tokens:       0,
					Attributes:   tAttrs,
					StartedAt:    out.start,
				})
			}
			chatMsgs = append(chatMsgs, llm.ChatMessage{
				Role:       "tool",
				ToolCallID: out.tc.ID,
				Content:    out.res,
			})
		}
		s.emit("spans")
	}

	if strings.TrimSpace(finalReply) == "" && errText == "" {
		chatMsgs = append(chatMsgs, llm.ChatMessage{
			Role:    "user",
			Content: "You reached the 30-minute turn time limit. Do not call tools; reply with a concise summary of what you completed so far and what remains.",
		})
		if wrapResp, werr := runLLMStep("llm.chat.wrapup", llm.ChatRequest{Model: modelName, Messages: chatMsgs}, nil); werr == nil && strings.TrimSpace(wrapResp.Content) != "" {
			finalReply = wrapResp.Content
			totalTokens += wrapResp.TotalTokens
		}
	}
	if strings.TrimSpace(finalReply) == "" {
		finalReply = "Paused after 30-minute time limit; reply 'continue' to keep going."
	}
	if !reply.claim() {
		return finishCancelled()
	}
	bg = context.WithoutCancel(bg)
	if status == "error" {
		if partial := reply.marked(replyInterruptedNote); partial != "" {
			saveReply(partial, 0)
		}
	}
	saveReply(finalReply, int32(totalTokens))
	runStatus := "done"
	if status == "error" {
		runStatus = "error"
	}
	_ = s.PG.CompleteRun(bg, sqlcgen.CompleteRunParams{
		RequestID:   reqID,
		Status:      runStatus,
		FinalAnswer: finalReply,
		Error:       errText,
	})
	rootAttrs, _ := json.Marshal(map[string]any{
		"agent":        agent.Name,
		"model":        modelName,
		"engine":       engineName,
		"prompt":       prompt,
		"final_answer": finalReply,
		"total_tokens": totalTokens,
		"error":        errText,
	})
	_, _ = s.PG.InsertSpan(bg, sqlcgen.InsertSpanParams{
		SpanID:       rootSpanID,
		TraceID:      traceID,
		ParentSpanID: "",
		AgentID:      &agent.ID,
		RunID:        &reqID,
		Name:         "agent.turn " + agent.Name,
		Kind:         "server",
		Status:       status,
		DurationMs:   time.Since(rootStart).Milliseconds(),
		Tokens:       int32(totalTokens),
		Attributes:   rootAttrs,
		StartedAt:    rootStart,
	})
	if status == "error" {
		s.emitAGUI(AGUIEvent{
			Type:     AGUIEventRunError,
			ThreadID: threadID,
			RunID:    reqID,
			AgentID:  agent.ID,
			Message:  errText,
			Code:     "agent_error",
		})
	} else {
		s.emitAGUI(AGUIEvent{
			Type:     AGUIEventRunFinished,
			ThreadID: threadID,
			RunID:    reqID,
			AgentID:  agent.ID,
			Outcome:  &AGUIOutcome{Type: "success"},
		})
	}
	s.emit("agent-messages")
	s.emit("spans")
	if in.Board != nil {
		_ = s.OnBoardRunComplete(bg, in.Board.BoardID, in.Board.RosterName, in.Board.ReadUpToSeq)
	}
	return AgentTurnOutput{
		Status:      runStatus,
		FinalReply:  finalReply,
		Error:       errText,
		TotalTokens: totalTokens,
	}, nil
}
