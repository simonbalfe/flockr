package llm

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type ClaudeClient struct {
	Dir    string
	Script string
	CLI    string
}

type ClaudeStatus struct {
	Connected bool
	Invalid   bool
	Message   string
}

type claudeSession struct {
	Mode      string
	Env       []string
	ConfigDir string
	SignedOut func()
}

var (
	claudeStateDir         = stateDir
	claudeSignInHint       = "Run claude on this machine and sign in with your own account"
	claudeSignedOutMessage = "Claude is signed out. Run claude on the machine running Flockr and sign in again."
	openClaudeSession      = func(*ClaudeClient) (claudeSession, error) { return claudeSession{Mode: "claude-code-login"}, nil }
	claudeSessionStatus    = func(*ClaudeClient) (ClaudeStatus, bool) { return ClaudeStatus{}, false }
)

func NewClaudeClient(dir string) *ClaudeClient {
	if strings.TrimSpace(dir) == "" {
		dir = claudeStateDir()
	}
	return &ClaudeClient{Dir: dir}
}

func (c *ClaudeClient) dir() string {
	abs, err := filepath.Abs(c.Dir)
	if err != nil {
		return c.Dir
	}
	return abs
}

func (c *ClaudeClient) cli() string {
	if c.CLI != "" {
		return c.CLI
	}
	if p := c.bundledCLI(); p != "" {
		return p
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	return ""
}

func (c *ClaudeClient) loginStatus(ctx context.Context) (loggedIn bool, plan string) {
	bin := c.cli()
	if bin == "" {
		return false, ""
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "auth", "status")
	cmd.Env = c.baseEnv(claudeSession{})
	cmd.Dir = os.TempDir()
	raw, _ := cmd.Output()
	var st struct {
		LoggedIn         bool   `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		SubscriptionType string `json:"subscriptionType"`
	}
	if json.Unmarshal(raw, &st) != nil || !st.LoggedIn || st.AuthMethod != "claude.ai" {
		return false, ""
	}
	return true, st.SubscriptionType
}

func (c *ClaudeClient) AuthMode() string {
	session, _ := openClaudeSession(c)
	return session.Mode
}

func (c *ClaudeClient) Status(ctx context.Context) ClaudeStatus {
	if claudeBlockedByRoot(os.Geteuid()) {
		return ClaudeStatus{Message: errClaudeRoot.Message}
	}
	if st, ok := claudeSessionStatus(c); ok {
		return st
	}
	loggedIn, plan := c.loginStatus(ctx)
	if !loggedIn {
		return ClaudeStatus{Message: claudeSignInHint}
	}
	if plan != "" {
		plan = " (" + plan + " plan)"
	}
	return ClaudeStatus{Connected: true, Message: "Uses the Claude Code login on this machine" + plan}
}
