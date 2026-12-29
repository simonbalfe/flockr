package llm

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	DefaultClaudeModel   = "claude-sonnet-5-6"
	claudeBridgeProvider = "claude-bridge/"
	claudeInstallTimeout = 5 * time.Minute
	claudeBridgeConfig   = `{"provider":{"userSettings":false,"systemPromptPreset":false,"strictMcpConfig":true,"plan":"max"}}`
)

var (
	ClaudeModels = []string{DefaultClaudeModel, "claude-opus-5-6", "claude-haiku-5-5", "claude-fable-5-2"}

	//go:embed claudebridge/package.json
	claudePackageJSON []byte
	//go:embed claudebridge/bun.lock
	claudeLock []byte

	claudeInstallMu sync.Mutex

	claudeUnsafePath = regexp.MustCompile(`[^a-zA-Z0-9]`)

	claudeEnvAllowed = []string{
		"HOME", "PATH", "USER", "LOGNAME", "SHELL", "TMPDIR", "LANG", "LC_ALL",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR",
		"FLOCKR_UPLOAD_DIR", "CLAUDE_BRIDGE_DEBUG", "IS_SANDBOX",
	}
)

var errClaudeRoot = &ClaudeError{Message: "Claude Code refuses to run this way as root. Run Flockr as a non-root user to use Claude."}

func claudeBlockedByRoot(euid int) bool {
	return euid == 0 && os.Getenv("IS_SANDBOX") != "1"
}

type ClaudeError struct {
	Message   string
	Transient bool
	signedOut bool
}

func (e *ClaudeError) Error() string { return e.Message }

func classifyClaudeError(err error) error {
	raw := strings.TrimPrefix(err.Error(), "pi inference failed: ")
	msg := strings.ToLower(raw)
	has := func(needles ...string) bool {
		for _, n := range needles {
			if strings.Contains(msg, n) {
				return true
			}
		}
		return false
	}
	switch {
	case has("not logged in", "failed to authenticate", "authentication_failed", "oauth access token", "login expired"):
		return &ClaudeError{Message: claudeSignedOutMessage + " (" + raw + ")", signedOut: true}
	case has("usage limit", "session limit", "weekly limit", "rate_limit", "rate limit", "hit your limit"):
		return &ClaudeError{Message: "Claude plan usage limit reached. (" + raw + ")"}
	}
	return &ClaudeError{Message: "Claude: " + raw, Transient: has("overloaded", "529", "eof", "reset by peer", "server_error")}
}

func (c *ClaudeClient) baseEnv(session claudeSession) []string {
	var env []string
	for _, key := range claudeEnvAllowed {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	configDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if session.ConfigDir != "" {
		configDir = session.ConfigDir
	}
	env = append(env, session.Env...)
	if configDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+configDir)
	}
	return append(env, "CLAUDE_CODE_DISABLE_ARTIFACT=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
}

func (c *ClaudeClient) bridgeDir() string { return filepath.Join(c.dir(), "claude-bridge") }

func (c *ClaudeClient) bundledCLI() string {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	for _, suffix := range []string{"", "-musl"} {
		p := filepath.Join(c.bridgeDir(), "node_modules", "@anthropic-ai", "claude-agent-sdk-"+runtime.GOOS+"-"+arch+suffix, "claude")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func (c *ClaudeClient) install(ctx context.Context) error {
	claudeInstallMu.Lock()
	defer claudeInstallMu.Unlock()
	dir := c.bridgeDir()
	agentDir := filepath.Join(dir, "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return fmt.Errorf("create Claude bridge directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "claude-bridge.json"), []byte(claudeBridgeConfig), 0o600); err != nil {
		return fmt.Errorf("configure Claude bridge: %w", err)
	}
	marker := filepath.Join(dir, "installed.lock")
	if done, err := os.ReadFile(marker); err == nil && string(done) == string(claudeLock) {
		return nil
	}
	for name, data := range map[string][]byte{"package.json": claudePackageJSON, "bun.lock": claudeLock} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return fmt.Errorf("write Claude bridge %s: %w", name, err)
		}
	}
	ictx, cancel := context.WithTimeout(ctx, claudeInstallTimeout)
	defer cancel()
	log.Printf("claude bridge: installing into %s", dir)
	cmd := exec.CommandContext(ictx, "bun", "install", "--frozen-lockfile")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("install Claude bridge: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return os.WriteFile(marker, claudeLock, 0o600)
}

func (c *ClaudeClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if claudeBlockedByRoot(os.Geteuid()) {
		return ChatResponse{}, errClaudeRoot
	}
	session, err := openClaudeSession(c)
	if err != nil {
		return ChatResponse{}, err
	}
	if err := c.install(ctx); err != nil {
		return ChatResponse{}, &ClaudeError{Message: err.Error()}
	}
	model := strings.TrimSpace(req.Model)
	for _, prefix := range []string{"anthropic/", claudeBridgeProvider} {
		model = strings.TrimPrefix(model, prefix)
	}
	if model == "" {
		model = DefaultClaudeModel
	}

	workRoot := filepath.Join(c.dir(), "claude-work")
	work := filepath.Join(workRoot, uuid.NewString())
	if err := os.MkdirAll(work, 0o700); err != nil {
		return ChatResponse{}, fmt.Errorf("create Claude work directory: %w", err)
	}
	defer c.removeWork(work, session.ConfigDir)

	env := append(c.baseEnv(session),
		"FLOCKR_CLAUDE_BRIDGE_DIR="+c.bridgeDir(),
		"PI_CODING_AGENT_DIR="+filepath.Join(c.bridgeDir(), "agent"),
	)
	worker := &PiClient{Bin: "bun", Script: c.Script, Env: env, Dir: work, OneShot: true, DisableInternalRetry: true}
	log.Printf("claude inference: model=%s auth=%s", model, session.Mode)
	req.Model = claudeBridgeProvider + model
	out, err := worker.Chat(ctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return ChatResponse{}, ctx.Err()
		}
		classified := classifyClaudeError(err)
		var claudeErr *ClaudeError
		if session.SignedOut != nil && errors.As(classified, &claudeErr) && claudeErr.signedOut {
			session.SignedOut()
		}
		return ChatResponse{}, classified
	}
	return out, nil
}

func (c *ClaudeClient) removeWork(work, configDir string) {
	if configDir == "" {
		configDir = strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	}
	if configDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			configDir = filepath.Join(home, ".claude")
		}
	}
	if real, err := filepath.EvalSymlinks(work); err == nil && configDir != "" {
		slug := claudeUnsafePath.ReplaceAllString(real, "-")
		if len(slug) <= 200 {
			_ = os.RemoveAll(filepath.Join(configDir, "projects", slug))
		}
	}
	_ = os.RemoveAll(work)
}
