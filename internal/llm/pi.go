package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type PiClient struct {
	Bin                  string
	Script               string
	MaxIdle              int
	RetryBackoffs        []time.Duration
	DisableInternalRetry bool
	Env                  []string
	Dir                  string
	OneShot              bool

	mu   sync.Mutex
	idle []*piWorker
	seq  atomic.Uint64
}

func NewPi(bin string) *PiClient {
	trimmed := strings.TrimSpace(bin)
	if trimmed == "" || trimmed == "pi" {
		trimmed = "bun"
	}
	return &PiClient{
		Bin:     trimmed,
		MaxIdle: 4,
	}
}

func (c *PiClient) Close() {
	c.mu.Lock()
	workers := c.idle
	c.idle = nil
	c.mu.Unlock()
	for _, w := range workers {
		w.close()
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() > 64*1024 {
		b.buf.Reset()
	}
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

type piWorker struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Scanner
	stderr *lockedBuffer
	group  bool
	once   sync.Once
}

func (w *piWorker) sendJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.stdin.Write(raw)
	return err
}

func (w *piWorker) close() {
	w.once.Do(func() {
		if w.stdin != nil {
			_ = w.stdin.Close()
		}
		if w.cmd == nil || w.cmd.Process == nil {
			return
		}
		if w.group {
			_ = syscall.Kill(-w.cmd.Process.Pid, syscall.SIGTERM)
			killer := time.AfterFunc(3*time.Second, func() { _ = syscall.Kill(-w.cmd.Process.Pid, syscall.SIGKILL) })
			defer killer.Stop()
		} else {
			_ = w.cmd.Process.Kill()
		}
		_ = w.cmd.Wait()
	})
}

func (c *PiClient) resolveScript() (string, error) {
	candidates := []string{
		strings.TrimSpace(c.Script),
		strings.TrimSpace(os.Getenv("PI_INFER_SCRIPT")),
		"/app/scripts/pi-infer.ts",
		"scripts/pi-infer.ts",
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "scripts/pi-infer.ts"))
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return filepath.Abs(p)
		}
	}
	return "", fmt.Errorf("pi-infer.ts script not found")
}

func (c *PiClient) startWorker() (*piWorker, error) {
	bin := strings.TrimSpace(c.Bin)
	if bin == "" {
		bin = "bun"
	}
	var args []string
	if filepath.Base(bin) == "bun" {
		scriptPath, err := c.resolveScript()
		if err != nil {
			return nil, err
		}
		args = []string{scriptPath}
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = os.TempDir()
	if c.Dir != "" {
		cmd.Dir = c.Dir
	}
	cmd.Env = c.Env
	if c.OneShot {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = 3 * time.Second
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("pi stdin pipe: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("pi stdout pipe: %w", err)
	}
	stderrBuf := &lockedBuffer{}
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("pi start failed: %w", err)
	}
	sc := bufio.NewScanner(stdoutPipe)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	return &piWorker{
		cmd:    cmd,
		stdin:  stdin,
		stdout: sc,
		stderr: stderrBuf,
		group:  c.OneShot,
	}, nil
}

func (c *PiClient) acquireWorker() (*piWorker, bool, error) {
	c.mu.Lock()
	if len(c.idle) > 0 {
		w := c.idle[len(c.idle)-1]
		c.idle = c.idle[:len(c.idle)-1]
		c.mu.Unlock()
		return w, true, nil
	}
	c.mu.Unlock()
	w, err := c.startWorker()
	if err != nil {
		return nil, false, err
	}
	return w, false, nil
}

func (c *PiClient) releaseWorker(w *piWorker) {
	if w == nil {
		return
	}
	if c.OneShot {
		w.close()
		return
	}
	maxIdle := c.MaxIdle
	if maxIdle <= 0 {
		maxIdle = 4
	}
	c.mu.Lock()
	if len(c.idle) < maxIdle {
		c.idle = append(c.idle, w)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	w.close()
}

type piInferRequest struct {
	ID           string        `json:"id"`
	Model        string        `json:"model"`
	SystemPrompt string        `json:"systemPrompt,omitempty"`
	Messages     []ChatMessage `json:"messages"`
	Tools        []ToolSpec    `json:"tools,omitempty"`
}

type piInferEvent struct {
	ID           string     `json:"id"`
	Type         string     `json:"type"`
	Delta        string     `json:"delta"`
	Content      string     `json:"content"`
	ToolCalls    []ToolCall `json:"tool_calls"`
	InputTokens  int        `json:"input_tokens"`
	OutputTokens int        `json:"output_tokens"`
	TotalTokens  int        `json:"total_tokens"`
	DurationMs   int64      `json:"duration_ms"`
	Error        string     `json:"error"`
}

func buildInferRequest(id, model string, req ChatRequest) piInferRequest {
	var sysParts []string
	msgs := make([]ChatMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		if m.Role == "system" {
			if text := strings.TrimSpace(m.Content); text != "" {
				sysParts = append(sysParts, text)
			}
			continue
		}
		m.Reasoning = nil
		msgs = append(msgs, m)
	}
	if len(msgs) == 0 {
		msgs = []ChatMessage{{Role: "user", Content: "Hello"}}
	}
	return piInferRequest{
		ID:           id,
		Model:        model,
		SystemPrompt: strings.Join(sysParts, "\n\n"),
		Messages:     msgs,
		Tools:        req.Tools,
	}
}

func (c *PiClient) runTurn(ctx context.Context, w *piWorker, model string, req ChatRequest) (ChatResponse, bool, bool, error) {
	w.stderr.Reset()
	reqID := fmt.Sprintf("r-%d", c.seq.Add(1))
	payload := buildInferRequest(reqID, model, req)
	if err := w.sendJSON(payload); err != nil {
		return ChatResponse{}, false, false, err
	}

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			w.close()
		case <-stopWatch:
		}
	}()

	var out ChatResponse
	var streamed strings.Builder
	sawStart := false
	emitted := false
	done := false

	for w.stdout.Scan() {
		line := strings.TrimSpace(w.stdout.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev piInferEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.ID != "" && ev.ID != reqID {
			continue
		}
		switch ev.Type {
		case "text_delta":
			sawStart = true
			if ev.Delta != "" {
				streamed.WriteString(ev.Delta)
				if req.OnDelta != nil {
					emitted = true
					req.OnDelta(ev.Delta)
				}
			}
		case "done":
			sawStart = true
			done = true
			out.Content = strings.TrimSpace(ev.Content)
			if out.Content == "" && streamed.Len() > 0 {
				out.Content = strings.TrimSpace(streamed.String())
			}
			out.ToolCalls = ev.ToolCalls
			out.InputTokens = ev.InputTokens
			out.OutputTokens = ev.OutputTokens
			out.TotalTokens = ev.TotalTokens
			out.DurationMs = ev.DurationMs
		case "error":
			sawStart = true
			msg := strings.TrimSpace(ev.Error)
			if msg == "" {
				msg = "unknown inference error"
			}
			return ChatResponse{}, true, emitted, errors.New(msg)
		}
		if done {
			break
		}
	}

	if ctx.Err() != nil {
		return ChatResponse{}, sawStart, emitted, ctx.Err()
	}
	if !done {
		if err := w.stdout.Err(); err != nil {
			return ChatResponse{}, sawStart, emitted, err
		}
		stderrMsg := w.stderr.String()
		if stderrMsg != "" {
			return ChatResponse{}, sawStart, emitted, fmt.Errorf("pi worker exited unexpectedly: %s", stderrMsg)
		}
		return ChatResponse{}, sawStart, emitted, io.EOF
	}
	return out, true, emitted, nil
}

func IsTransientPiError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var claude *ClaudeError
	if errors.As(err, &claude) {
		return claude.Transient
	}
	var chatGPT *ChatGPTError
	if errors.As(err, &chatGPT) {
		return chatGPT.Retryable()
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"interaction ended with status failed",
		"503",
		"502",
		"429",
		"overloaded",
		"unavailable",
		"timeout",
		"eof",
		"reset by peer",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func wrapPiError(err error) error {
	if err == nil {
		return nil
	}
	if strings.HasPrefix(err.Error(), "pi inference failed:") {
		return err
	}
	return fmt.Errorf("pi inference failed: %w", err)
}

func (c *PiClient) retryBackoff(retryIdx int) time.Duration {
	backoffs := c.RetryBackoffs
	if len(backoffs) == 0 {
		backoffs = []time.Duration{time.Second, 2 * time.Second}
	}
	if retryIdx < 0 {
		return 0
	}
	if retryIdx < len(backoffs) {
		return backoffs[retryIdx]
	}
	return backoffs[len(backoffs)-1]
}

func (c *PiClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = "google-ai-ultra/gemini-4-neon"
	}

	maxRetries := 2
	if c.DisableInternalRetry {
		maxRetries = 0
	}
	for attempt := 0; attempt <= maxRetries; attempt++ {
		var (
			w      *piWorker
			reused bool
			err    error
		)
		if attempt == 0 {
			w, reused, err = c.acquireWorker()
		} else {
			w, err = c.startWorker()
		}
		if err != nil {
			return ChatResponse{}, wrapPiError(err)
		}

		out, started, emitted, err := c.runTurn(ctx, w, model, req)
		if err != nil {
			w.close()
			if ctx.Err() != nil {
				return ChatResponse{}, wrapPiError(ctx.Err())
			}
			canRetryDeadIdle := reused && !started && !emitted
			canRetryTransient := !emitted && IsTransientPiError(err)
			if attempt < maxRetries && (canRetryDeadIdle || canRetryTransient) {
				if canRetryTransient && !canRetryDeadIdle {
					delay := c.retryBackoff(attempt)
					if delay > 0 {
						timer := time.NewTimer(delay)
						select {
						case <-ctx.Done():
							timer.Stop()
							return ChatResponse{}, wrapPiError(ctx.Err())
						case <-timer.C:
						}
					}
				}
				continue
			}
			return ChatResponse{}, wrapPiError(err)
		}

		c.releaseWorker(w)
		return out, nil
	}
	return ChatResponse{}, fmt.Errorf("pi inference failed: unable to acquire worker")
}
