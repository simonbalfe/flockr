package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"time"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"golang.org/x/crypto/ssh"
)

const (
	defaultSSHExecTimeoutSec = 60
	maxSSHExecTimeoutSec     = 300
	sshDialTimeout           = 15 * time.Second
)

type sshTargetConfig struct {
	Host           string `json:"host"`
	Port           int    `json:"port,omitempty"`
	User           string `json:"user"`
	KeySecret      string `json:"key_secret,omitempty"`
	KnownHosts     string `json:"known_hosts,omitempty"`
	DefaultWorkdir string `json:"default_workdir,omitempty"`
}

func sshToolSpecs() []llm.ToolSpec {
	return []llm.ToolSpec{
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "ssh_hosts",
				Description: "List configured SSH hosts available through Flockr's host SSH proxy (from SSH_HOSTS / VPS_SSH_HOST secrets). Never exposes private keys.",
				Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "ssh_exec",
				Description: "Run a shell command on a configured remote host (e.g. my-server) through Flockr's host SSH proxy. Credentials stay in Flockr's Infisical secrets and never enter sandboxes.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"host":            map[string]any{"type": "string", "description": "Configured host alias (e.g. my-server). Optional when only one host is configured."},
						"command":         map[string]any{"type": "string", "description": "Shell command to execute on the remote host."},
						"workdir":         map[string]any{"type": "string", "description": "Optional remote working directory."},
						"timeout_seconds": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 60, max 300)."},
					},
					"required": []string{"command"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolSpecFunc{
				Name:        "ssh_upload",
				Description: "Copy a file or directory from this agent's sandbox workspace (/workspace/<sandbox_path>) to a configured SSH host via Flockr's host SSH proxy (zero SSH keys in sandbox). Replaces the remote file atomically when uploading a single file.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"host":            map[string]any{"type": "string", "description": "Configured host alias (e.g. my-server). Optional when only one host is configured."},
						"sandbox_path":    map[string]any{"type": "string", "description": "Path inside /workspace in this agent's sandbox (file or directory)."},
						"remote_path":     map[string]any{"type": "string", "description": "Destination path on the remote host (file path for a file, directory path for a directory)."},
						"mode":            map[string]any{"type": "string", "description": "Optional octal file mode for single-file uploads (e.g. '0755')."},
						"delete":          map[string]any{"type": "boolean", "description": "For directory uploads, remove existing contents in remote_path before extracting."},
						"timeout_seconds": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 60, max 300)."},
					},
					"required": []string{"sandbox_path", "remote_path"},
				},
			},
		},
	}
}

var (
	defaultSSHAlias = "vps"
	defaultSSHUser  = "root"
)

func (s *Server) resolveSSHHosts() (map[string]sshTargetConfig, error) {
	hosts := map[string]sshTargetConfig{}
	rawJSON := strings.TrimSpace(s.resolveSecretValue("SSH_HOSTS"))
	if rawJSON != "" {
		if err := json.Unmarshal([]byte(rawJSON), &hosts); err != nil {
			return nil, fmt.Errorf("parse SSH_HOSTS secret: %w", err)
		}
	}

	if vpsHost := strings.TrimSpace(s.resolveSecretValue("VPS_SSH_HOST")); vpsHost != "" {
		if _, exists := hosts[defaultSSHAlias]; !exists {
			user := strings.TrimSpace(s.resolveSecretValue("VPS_SSH_USER"))
			if user == "" {
				user = defaultSSHUser
			}
			port := 22
			if rawPort := strings.TrimSpace(s.resolveSecretValue("VPS_SSH_PORT")); rawPort != "" {
				var p int
				if _, err := fmt.Sscanf(rawPort, "%d", &p); err == nil && p > 0 {
					port = p
				}
			}
			hosts[defaultSSHAlias] = sshTargetConfig{
				Host:       vpsHost,
				Port:       port,
				User:       user,
				KeySecret:  "VPS_SSH_KEY",
				KnownHosts: strings.TrimSpace(s.resolveSecretValue("VPS_SSH_KNOWN_HOSTS")),
			}
		}
	}

	normalized := make(map[string]sshTargetConfig, len(hosts))
	for name, cfg := range hosts {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || strings.TrimSpace(cfg.Host) == "" {
			continue
		}
		if cfg.Port <= 0 {
			cfg.Port = 22
		}
		if strings.TrimSpace(cfg.User) == "" {
			cfg.User = "root"
		}
		if strings.TrimSpace(cfg.KeySecret) == "" {
			cfg.KeySecret = "VPS_SSH_KEY"
		}
		normalized[key] = cfg
	}
	return normalized, nil
}

func (s *Server) pickSSHTarget(alias string) (string, sshTargetConfig, error) {
	hosts, err := s.resolveSSHHosts()
	if err != nil {
		return "", sshTargetConfig{}, err
	}
	if len(hosts) == 0 {
		return "", sshTargetConfig{}, fmt.Errorf("no SSH hosts configured: set VPS_SSH_HOST + VPS_SSH_KEY (or SSH_HOSTS JSON) in Infisical")
	}
	want := strings.ToLower(strings.TrimSpace(alias))
	if want == "" {
		if len(hosts) == 1 {
			for name, cfg := range hosts {
				return name, cfg, nil
			}
		}
		if cfg, ok := hosts[defaultSSHAlias]; ok {
			return defaultSSHAlias, cfg, nil
		}
		names := make([]string, 0, len(hosts))
		for name := range hosts {
			names = append(names, name)
		}
		return "", sshTargetConfig{}, fmt.Errorf("multiple SSH hosts configured (%s); specify host", strings.Join(names, ", "))
	}
	cfg, ok := hosts[want]
	if !ok {
		names := make([]string, 0, len(hosts))
		for name := range hosts {
			names = append(names, name)
		}
		return "", sshTargetConfig{}, fmt.Errorf("unknown SSH host %q (configured: %s)", alias, strings.Join(names, ", "))
	}
	return want, cfg, nil
}

func parseSSHPrivateKey(raw string) (ssh.Signer, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("SSH private key is empty")
	}
	if !strings.Contains(trimmed, "BEGIN") {
		if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && bytes.Contains(decoded, []byte("BEGIN")) {
			trimmed = string(decoded)
		}
	}
	trimmed = strings.ReplaceAll(trimmed, "\\n", "\n")
	if !strings.HasSuffix(trimmed, "\n") {
		trimmed += "\n"
	}
	return ssh.ParsePrivateKey([]byte(trimmed))
}

func buildSSHHostKeyCallback(knownHostsRaw string) (ssh.HostKeyCallback, error) {
	trimmed := strings.TrimSpace(knownHostsRaw)
	if trimmed == "" {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	trimmed = strings.ReplaceAll(trimmed, "\\n", "\n")
	var allowed []ssh.PublicKey
	rest := []byte(trimmed)
	for len(bytes.TrimSpace(rest)) > 0 {
		_, _, pubKey, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			if pk, _, _, _, pkErr := ssh.ParseAuthorizedKey(bytes.TrimSpace(rest)); pkErr == nil {
				allowed = append(allowed, pk)
				break
			}
			return nil, fmt.Errorf("parse known_hosts: %w", err)
		}
		allowed = append(allowed, pubKey)
		rest = next
	}
	if len(allowed) == 0 {
		return nil, fmt.Errorf("known_hosts contained no valid keys")
	}
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		got := key.Marshal()
		for _, want := range allowed {
			if bytes.Equal(got, want.Marshal()) {
				return nil
			}
		}
		return fmt.Errorf("ssh host key mismatch for fingerprint %s", ssh.FingerprintSHA256(key))
	}, nil
}

func (s *Server) dialSSH(ctx context.Context, cfg sshTargetConfig) (*ssh.Client, error) {
	keyRaw := s.resolveSecretValue(cfg.KeySecret)
	if strings.TrimSpace(keyRaw) == "" {
		return nil, fmt.Errorf("missing SSH private key secret %q in Infisical", cfg.KeySecret)
	}
	signer, err := parseSSHPrivateKey(keyRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid SSH key in secret %q: %w", cfg.KeySecret, err)
	}
	hostKeyCB, err := buildSSHHostKeyCallback(cfg.KnownHosts)
	if err != nil {
		return nil, err
	}
	sshCfg := &ssh.ClientConfig{
		User:            cfg.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: hostKeyCB,
		Timeout:         sshDialTimeout,
	}
	addr := net.JoinHostPort(cfg.Host, fmt.Sprintf("%d", cfg.Port))
	dialer := &net.Dialer{Timeout: sshDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial ssh %s: %w", addr, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, sshCfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh handshake %s: %w", addr, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

func runSSHCommand(ctx context.Context, client *ssh.Client, command string, stdin io.Reader) (stdout, stderr string, exitCode int, err error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", "", -1, fmt.Errorf("ssh new session: %w", err)
	}
	defer func() { _ = sess.Close() }()

	var outBuf, errBuf bytes.Buffer
	sess.Stdout = &outBuf
	sess.Stderr = &errBuf
	if stdin != nil {
		sess.Stdin = stdin
	}

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(command)
	}()

	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGKILL)
		_ = sess.Close()
		return outBuf.String(), errBuf.String(), -1, ctx.Err()
	case runErr := <-done:
		if runErr == nil {
			return outBuf.String(), errBuf.String(), 0, nil
		}
		var exitErr *ssh.ExitError
		if errors.As(runErr, &exitErr) {
			return outBuf.String(), errBuf.String(), exitErr.ExitStatus(), nil
		}
		var missingErr *ssh.ExitMissingError
		if errors.As(runErr, &missingErr) {
			return outBuf.String(), errBuf.String(), -1, fmt.Errorf("ssh session closed without exit status (host or container may have restarted)")
		}
		return outBuf.String(), errBuf.String(), -1, runErr
	}
}

func parseSSHTimeout(args map[string]any) time.Duration {
	sec := defaultSSHExecTimeoutSec
	if raw, ok := args["timeout_seconds"].(float64); ok && raw > 0 {
		sec = int(raw)
	}
	if sec < 5 {
		sec = 5
	}
	if sec > maxSSHExecTimeoutSec {
		sec = maxSSHExecTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

func isValidOctalMode(mode string) bool {
	if len(mode) < 3 || len(mode) > 4 {
		return false
	}
	for _, r := range mode {
		if r < '0' || r > '7' {
			return false
		}
	}
	return true
}

func (s *Server) execSSHTool(ctx context.Context, agent sqlcgen.ActorsAgent, name string, args map[string]any) (string, error) {
	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}

	switch name {
	case "ssh_hosts":
		hosts, err := s.resolveSSHHosts()
		if err != nil {
			return "", err
		}
		if len(hosts) == 0 {
			return "No SSH hosts configured. Set VPS_SSH_HOST + VPS_SSH_KEY (or SSH_HOSTS JSON) in Infisical.", nil
		}
		type hostView struct {
			Alias          string `json:"alias"`
			Host           string `json:"host"`
			Port           int    `json:"port"`
			User           string `json:"user"`
			KeySecret      string `json:"key_secret"`
			KeyPresent     bool   `json:"key_present"`
			HasKnownHosts  bool   `json:"has_known_hosts"`
			DefaultWorkdir string `json:"default_workdir,omitempty"`
		}
		out := make([]hostView, 0, len(hosts))
		for alias, cfg := range hosts {
			out = append(out, hostView{
				Alias:          alias,
				Host:           cfg.Host,
				Port:           cfg.Port,
				User:           cfg.User,
				KeySecret:      cfg.KeySecret,
				KeyPresent:     strings.TrimSpace(s.resolveSecretValue(cfg.KeySecret)) != "",
				HasKnownHosts:  strings.TrimSpace(cfg.KnownHosts) != "",
				DefaultWorkdir: cfg.DefaultWorkdir,
			})
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		return string(b), nil

	case "ssh_exec":
		cmd := strArg("command")
		if cmd == "" {
			return "", fmt.Errorf("command is required")
		}
		alias, cfg, err := s.pickSSHTarget(strArg("host"))
		if err != nil {
			return "", err
		}
		workdir := strArg("workdir")
		if workdir == "" {
			workdir = strings.TrimSpace(cfg.DefaultWorkdir)
		}
		fullCmd := cmd
		if workdir != "" {
			fullCmd = fmt.Sprintf("cd %s && %s", shellQuote(workdir), cmd)
		}
		timeout := parseSSHTimeout(args)
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		client, err := s.dialSSH(runCtx, cfg)
		if err != nil {
			return "", err
		}
		defer func() { _ = client.Close() }()

		stdout, stderr, exitCode, runErr := runSSHCommand(runCtx, client, fullCmd, nil)
		var out strings.Builder
		fmt.Fprintf(&out, "host=%s exit_code=%d\n", alias, exitCode)
		if stdout != "" {
			out.WriteString(stdout)
		}
		if stderr != "" {
			if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteString("\n")
			}
			out.WriteString("STDERR:\n")
			out.WriteString(stderr)
		}
		if runErr != nil {
			if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteString("\n")
			}
			out.WriteString("ERROR: " + runErr.Error())
		}
		return out.String(), nil

	case "ssh_upload":
		sandboxPath := strings.TrimPrefix(strArg("sandbox_path"), "/")
		remotePath := strArg("remote_path")
		if sandboxPath == "" || remotePath == "" {
			return "", fmt.Errorf("sandbox_path and remote_path are required")
		}
		if strings.Contains(sandboxPath, "..") {
			return "", fmt.Errorf("sandbox_path must not contain '..'")
		}
		mode := strArg("mode")
		if mode != "" && !isValidOctalMode(mode) {
			return "", fmt.Errorf("invalid octal mode %q", mode)
		}
		deleteFirst, _ := args["delete"].(bool)

		alias, cfg, err := s.pickSSHTarget(strArg("host"))
		if err != nil {
			return "", err
		}
		if s.Sandbox == nil {
			return "", fmt.Errorf("sandbox provider unavailable")
		}
		sbxKey := sandboxKeyForAgent(agent)
		timeout := parseSSHTimeout(args)
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		workspaceTarget := path.Join("/workspace", sandboxPath)
		probeCmd := fmt.Sprintf("if [ -d %s ]; then echo dir; elif [ -f %s ]; then echo file; else echo missing; fi", shellQuote(workspaceTarget), shellQuote(workspaceTarget))
		probeRes, err := s.Sandbox.Exec(runCtx, sbxKey, "", probeCmd, 20*time.Second)
		if err != nil {
			return "", fmt.Errorf("sandbox probe failed: %w", err)
		}
		kind := strings.TrimSpace(probeRes.Stdout)
		if kind != "file" && kind != "dir" {
			return "", fmt.Errorf("sandbox path %q does not exist", sandboxPath)
		}

		var packCmd string
		if kind == "dir" {
			packCmd = fmt.Sprintf("tar -czf - -C %s . | base64 -w 0", shellQuote(workspaceTarget))
		} else {
			packCmd = fmt.Sprintf("gzip -c %s | base64 -w 0", shellQuote(workspaceTarget))
		}
		packRes, err := s.Sandbox.Exec(runCtx, sbxKey, "", packCmd, timeout)
		if err != nil {
			return "", fmt.Errorf("read sandbox artifact failed: %w", err)
		}
		if packRes.ExitCode != 0 {
			return "", fmt.Errorf("pack sandbox artifact failed (exit %d): %s", packRes.ExitCode, strings.TrimSpace(packRes.Stderr))
		}
		payload, err := base64.StdEncoding.DecodeString(strings.TrimSpace(packRes.Stdout))
		if err != nil {
			return "", fmt.Errorf("decode sandbox artifact payload: %w", err)
		}

		client, err := s.dialSSH(runCtx, cfg)
		if err != nil {
			return "", err
		}
		defer func() { _ = client.Close() }()

		var remoteCmd string
		if kind == "dir" {
			cleanStep := ""
			if deleteFirst {
				cleanStep = fmt.Sprintf("find %s -mindepth 1 -maxdepth 1 -exec rm -rf -- {} + && ", shellQuote(remotePath))
			}
			remoteCmd = fmt.Sprintf("mkdir -p %s && %star -xzf - -C %s", shellQuote(remotePath), cleanStep, shellQuote(remotePath))
		} else {
			remoteDir := path.Dir(remotePath)
			tmpPath := fmt.Sprintf("%s.flockr-tmp-%d", remotePath, time.Now().UnixNano())
			chmodStep := ""
			if mode != "" {
				chmodStep = fmt.Sprintf(" && chmod %s %s", mode, shellQuote(tmpPath))
			} else {
				chmodStep = fmt.Sprintf(" && if [ -f %s ]; then chmod --reference=%s %s 2>/dev/null || true; fi", shellQuote(remotePath), shellQuote(remotePath), shellQuote(tmpPath))
			}
			remoteCmd = fmt.Sprintf(
				"mkdir -p %s && gzip -dc > %s%s && mv -f %s %s",
				shellQuote(remoteDir),
				shellQuote(tmpPath),
				chmodStep,
				shellQuote(tmpPath),
				shellQuote(remotePath),
			)
		}

		stdout, stderr, exitCode, runErr := runSSHCommand(runCtx, client, remoteCmd, bytes.NewReader(payload))
		if runErr != nil {
			return "", fmt.Errorf("ssh upload failed: %w (stderr=%s)", runErr, strings.TrimSpace(stderr))
		}
		if exitCode != 0 {
			return "", fmt.Errorf("ssh upload failed (exit %d): %s %s", exitCode, strings.TrimSpace(stdout), strings.TrimSpace(stderr))
		}
		return fmt.Sprintf("uploaded %s (%s, %d bytes compressed) -> %s:%s", sandboxPath, kind, len(payload), alias, remotePath), nil
	}

	return "", fmt.Errorf("unknown ssh tool %q", name)
}
