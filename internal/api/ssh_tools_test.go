package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
	"golang.org/x/crypto/ssh"
)

type testSSHServer struct {
	addr     string
	hostKey  ssh.PublicKey
	listener net.Listener
	mu       sync.Mutex
	commands []string
	stdins   [][]byte
}

func startTestSSHServer(t *testing.T, clientPub ssh.PublicKey) *testSSHServer {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), clientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unauthorized key")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &testSSHServer{
		addr:     ln.Addr().String(),
		hostKey:  hostSigner.PublicKey(),
		listener: ln,
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.handleConn(conn, cfg)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return srv
}

func (ts *testSSHServer) handleConn(raw net.Conn, cfg *ssh.ServerConfig) {
	defer func() { _ = raw.Close() }()
	_, chans, reqs, err := ssh.NewServerConn(raw, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "unknown")
			continue
		}
		ch, requests, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func(ch ssh.Channel, reqs <-chan *ssh.Request) {
			defer func() { _ = ch.Close() }()
			for req := range reqs {
				if req.Type != "exec" {
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
					continue
				}
				if len(req.Payload) < 4 {
					_ = req.Reply(false, nil)
					continue
				}
				cmdLen := int(req.Payload[0])<<24 | int(req.Payload[1])<<16 | int(req.Payload[2])<<8 | int(req.Payload[3])
				cmd := ""
				if 4+cmdLen <= len(req.Payload) {
					cmd = string(req.Payload[4 : 4+cmdLen])
				}
				_ = req.Reply(true, nil)
				var stdinBytes []byte
				if strings.Contains(cmd, "gzip -dc") || strings.Contains(cmd, "tar -xzf") {
					stdinBytes, _ = io.ReadAll(ch)
				}
				ts.mu.Lock()
				ts.commands = append(ts.commands, cmd)
				ts.stdins = append(ts.stdins, stdinBytes)
				ts.mu.Unlock()
				_, _ = ch.Write([]byte("ok:" + cmd + "\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: 0}))
				return
			}
		}(ch, requests)
	}
}

func generateTestEd25519KeyPair(t *testing.T) (string, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("ssh pub: %v", err)
	}
	return string(pem.EncodeToMemory(block)), sshPub
}

func TestSSHToolsGatingAndSubagentFiltering(t *testing.T) {
	without := flockrToolSpecsForAgent(map[string]bool{"docs": true, "sandbox": true})
	for _, spec := range without {
		if strings.HasPrefix(spec.Function.Name, "ssh_") {
			t.Fatalf("did not expect %s without ssh capability", spec.Function.Name)
		}
	}

	with := flockrToolSpecsForAgent(map[string]bool{"docs": true, "ssh": true})
	var names []string
	for _, spec := range with {
		if strings.HasPrefix(spec.Function.Name, "ssh_") {
			names = append(names, spec.Function.Name)
		}
	}
	for _, want := range []string{"ssh_hosts", "ssh_exec", "ssh_upload"} {
		if !slices.Contains(names, want) {
			t.Fatalf("expected %s in specs, got %v", want, names)
		}
	}

	subTools := filterSubagentTools(with, false)
	for _, spec := range subTools {
		if spec.Function.Name == "ssh_exec" || spec.Function.Name == "ssh_upload" {
			t.Fatalf("subagent should never receive %s", spec.Function.Name)
		}
	}
	if !isReadOnlyFlockrTool("ssh_hosts") || isReadOnlyFlockrTool("ssh_exec") || isReadOnlyFlockrTool("ssh_upload") {
		t.Fatalf("unexpected read-only flags for ssh tools")
	}
}

func TestSSHExecHostsAndUpload(t *testing.T) {
	privPEM, clientPub := generateTestEd25519KeyPair(t)
	sshSrv := startTestSSHServer(t, clientPub)
	host, portStr, err := net.SplitHostPort(sshSrv.addr)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}

	t.Setenv("VPS_SSH_HOST", host)
	t.Setenv("VPS_SSH_PORT", portStr)
	t.Setenv("VPS_SSH_USER", "deployer")
	t.Setenv("VPS_SSH_KEY", privPEM)
	t.Setenv("VPS_SSH_KNOWN_HOSTS", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshSrv.hostKey))))

	var gzipPayload bytes.Buffer
	gz := gzip.NewWriter(&gzipPayload)
	_, _ = gz.Write([]byte("hello-binary"))
	_ = gz.Close()
	b64Payload := base64.StdEncoding.EncodeToString(gzipPayload.Bytes())

	fakeSbx := &fakeSandboxProvider{
		execFn: func(_, command string, _ time.Duration) (sandbox.ExecResult, error) {
			if strings.Contains(command, "echo dir") {
				return sandbox.ExecResult{Stdout: "file\n", ExitCode: 0}, nil
			}
			if strings.Contains(command, "gzip -c") {
				return sandbox.ExecResult{Stdout: b64Payload, ExitCode: 0}, nil
			}
			return sandbox.ExecResult{ExitCode: 0}, nil
		},
	}

	s := &Server{
		Sandbox: fakeSbx,
	}
	agentNoSSH := sqlcgen.ActorsAgent{
		ID:                  "agent-worker",
		AllowedIntegrations: []byte(`["docs","sandbox"]`),
	}
	agentWithSSH := sqlcgen.ActorsAgent{
		ID:                  "agent-main",
		AllowedIntegrations: []byte(`["docs","sandbox","ssh"]`),
	}

	if _, err := s.execFlockrTool(context.Background(), agentNoSSH, "t1", "r1", llm.ToolCall{
		Function: llm.ToolFunction{Name: "ssh_exec", Arguments: `{"command":"uname -a"}`},
	}); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled error for worker without ssh, got %v", err)
	}

	hostsOut, err := s.execFlockrTool(context.Background(), agentWithSSH, "t1", "r1", llm.ToolCall{
		Function: llm.ToolFunction{Name: "ssh_hosts", Arguments: `{}`},
	})
	if err != nil {
		t.Fatalf("ssh_hosts failed: %v", err)
	}
	var hostViews []map[string]any
	if err := json.Unmarshal([]byte(hostsOut), &hostViews); err != nil {
		t.Fatalf("parse ssh_hosts output: %v (%s)", err, hostsOut)
	}
	if len(hostViews) != 1 || hostViews[0]["alias"] != defaultSSHAlias || hostViews[0]["key_present"] != true {
		t.Fatalf("unexpected ssh_hosts output: %+v", hostViews)
	}

	execOut, err := s.execFlockrTool(context.Background(), agentWithSSH, "t1", "r1", llm.ToolCall{
		Function: llm.ToolFunction{Name: "ssh_exec", Arguments: `{"host":"` + defaultSSHAlias + `","workdir":"/opt/flockr","command":"docker ps"}`},
	})
	if err != nil {
		t.Fatalf("ssh_exec failed: %v", err)
	}
	if !strings.Contains(execOut, "exit_code=0") || !strings.Contains(execOut, "cd '/opt/flockr' && docker ps") {
		t.Fatalf("unexpected ssh_exec output: %s", execOut)
	}

	uploadOut, err := s.execFlockrTool(context.Background(), agentWithSSH, "t1", "r1", llm.ToolCall{
		Function: llm.ToolFunction{
			Name:      "ssh_upload",
			Arguments: `{"host":"` + defaultSSHAlias + `","sandbox_path":"flockr/clankr-linux-amd64","remote_path":"/opt/flockr/bin/clankr","mode":"0755"}`,
		},
	})
	if err != nil {
		t.Fatalf("ssh_upload failed: %v", err)
	}
	if !strings.Contains(uploadOut, "uploaded flockr/clankr-linux-amd64") {
		t.Fatalf("unexpected ssh_upload output: %s", uploadOut)
	}

	sshSrv.mu.Lock()
	defer sshSrv.mu.Unlock()
	if len(sshSrv.stdins) < 2 || !bytes.Equal(sshSrv.stdins[1], gzipPayload.Bytes()) {
		t.Fatalf("expected uploaded gzip payload to match")
	}
}
