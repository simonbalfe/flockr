package codemode

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type ToolCaller func(ctx context.Context, name string, args json.RawMessage) (string, error)

type ToolCallRecord struct {
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

type Result struct {
	Value      any              `json:"result"`
	Logs       []string         `json:"logs,omitempty"`
	Calls      []ToolCallRecord `json:"calls,omitempty"`
	DurationMS int64            `json:"duration_ms"`
}

type activeCall struct {
	ctx       context.Context
	allowlist []string
	call      ToolCaller
	mu        sync.Mutex
	calls     []ToolCallRecord
}

type workerdSidecar struct {
	mu           sync.Mutex
	workerdAddr  string
	callbackSrv  *http.Server
	cmd          *exec.Cmd
	tempDir      string
	active       map[string]*activeCall
	activeMu     sync.Mutex
	httpClient   *http.Client
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var defaultSidecar = &workerdSidecar{
	active:     make(map[string]*activeCall),
	httpClient: &http.Client{Timeout: 5 * time.Minute},
}

func IsToolAllowed(name string, allowlist []string) bool {
	if name == "" || name == "code_exec" || name == "codemode_exec" {
		return false
	}
	if len(allowlist) == 0 {
		return true
	}
	for _, pat := range allowlist {
		p := strings.TrimSpace(pat)
		if p == "" {
			continue
		}
		if p == "*" || p == name {
			return true
		}
		if strings.HasSuffix(p, "*") && strings.HasPrefix(name, strings.TrimSuffix(p, "*")) {
			return true
		}
	}
	return false
}

func findWorkerdBin() (string, error) {
	if env := strings.TrimSpace(os.Getenv("WORKERD_BIN")); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env, nil
		}
	}
	if p, err := exec.LookPath("workerd"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".local", "bin", "workerd")
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("workerd binary not found (install workerd in PATH or set WORKERD_BIN)")
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

const dispatcherJS = `
export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.pathname === "/health") {
      return new Response("ok");
    }
    if (request.method !== "POST" || url.pathname !== "/exec") {
      return new Response("not found", { status: 404 });
    }
    const { id, code, token, globals } = await request.json();
    const safeIdent = /^[a-zA-Z_$][a-zA-Z0-9_$]*$/;
    const reserved = new Set(["tools", "codemode", "integrations", "console", "logs", "callHost", "makeConnectorProxy", "req", "env", "fetch", "Response", "Request", "URL", "Promise", "Object", "Array", "JSON", "Math", "Date", "Error", "Buffer"]);
    const globalDecls = (Array.isArray(globals) ? globals : [])
      .filter((g) => typeof g === "string" && safeIdent.test(g) && !reserved.has(g))
      .map((g) => "    const " + g + " = makeConnectorProxy(" + JSON.stringify(g) + ");");

    const trimmed = String(code || "").trim();
    const isArrow = /^(async\s*)?(\([^)]*\)|[a-zA-Z_$][a-zA-Z0-9_$]*)\s*=>/.test(trimmed);
    const execBlock = isArrow
      ? "      const __fn = (" + code + ");\n      const value = await __fn();"
      : "      const value = await (async () => {\n" + code + "\n      })();";

    const userModule = [
      "export default {",
      "  async fetch(req, env) {",
      "    const logs = [];",
      "    const console = {",
      "      log: (...a) => logs.push(a.map(x => typeof x === 'string' ? x : JSON.stringify(x)).join(' ')),",
      "      warn: (...a) => logs.push(a.map(x => typeof x === 'string' ? x : JSON.stringify(x)).join(' ')),",
      "      error: (...a) => logs.push(a.map(x => typeof x === 'string' ? x : JSON.stringify(x)).join(' ')),",
      "    };",
      "    if (typeof globalThis.Buffer === 'undefined') {",
      "      const enc = new TextEncoder();",
      "      const dec = new TextDecoder();",
      "      const toB64 = (bytes) => { let s = ''; for (let i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]); return btoa(s); };",
      "      const fromB64 = (str) => { const bin = atob(str.replace(/-/g, '+').replace(/_/g, '/')); const out = new Uint8Array(bin.length); for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i); return out; };",
      "      const wrapBytes = (u8) => {",
      "        u8.toString = (encoding = 'utf8') => {",
      "          const e = String(encoding).toLowerCase();",
      "          if (e === 'base64') return toB64(u8);",
      "          if (e === 'base64url') return toB64(u8).replace(/\\+/g, '-').replace(/\\//g, '_').replace(/=+$/, '');",
      "          if (e === 'hex') return Array.from(u8, (b) => b.toString(16).padStart(2, '0')).join('');",
      "          return dec.decode(u8);",
      "        };",
      "        return u8;",
      "      };",
      "      globalThis.Buffer = {",
      "        from(input, encoding = 'utf8') {",
      "          if (input instanceof Uint8Array) return wrapBytes(new Uint8Array(input));",
      "          if (Array.isArray(input)) return wrapBytes(Uint8Array.from(input));",
      "          const s = String(input ?? '');",
      "          const e = String(encoding).toLowerCase();",
      "          if (e === 'base64' || e === 'base64url') return wrapBytes(fromB64(s));",
      "          if (e === 'hex') { const clean = s.replace(/[^0-9a-fA-F]/g, ''); const out = new Uint8Array(clean.length / 2); for (let i = 0; i < out.length; i++) out[i] = parseInt(clean.slice(i * 2, i * 2 + 2), 16); return wrapBytes(out); }",
      "          return wrapBytes(enc.encode(s));",
      "        },",
      "        alloc(size) { return wrapBytes(new Uint8Array(size)); },",
      "        byteLength(input, encoding = 'utf8') { return globalThis.Buffer.from(input, encoding).length; },",
      "        isBuffer(v) { return v instanceof Uint8Array; },",
      "        concat(list) { const total = list.reduce((n, b) => n + b.length, 0); const out = new Uint8Array(total); let off = 0; for (const b of list) { out.set(b, off); off += b.length; } return wrapBytes(out); },",
      "      };",
      "    }",
      "    const Buffer = globalThis.Buffer;",
      "    const callHost = async (toolName, args) => {",
      "      const resp = await env.HOST.fetch('http://host/call', {",
      "        method: 'POST',",
      "        headers: { 'Content-Type': 'application/json', 'X-Call-Token': env.TOKEN },",
      "        body: JSON.stringify({ tool: String(toolName), args: args ?? {} }),",
      "      });",
      "      const text = await resp.text();",
      "      if (!resp.ok) throw new Error(text || ('tool call failed: ' + resp.status));",
      "      try { return JSON.parse(text); } catch { return text; }",
      "    };",
      "    const tools = new Proxy({}, {",
      "      get(_, prop) {",
      "        const name = String(prop);",
      "        if (name === 'call') return (t, a = {}) => callHost(t, a);",
      "        return (a = {}) => callHost(name, a);",
      "      }",
      "    });",
      "    const makeConnectorProxy = (conn) => new Proxy({}, {",
      "      get(_, prop) {",
      "        const method = String(prop);",
      "        return (a = {}) => callHost(conn + '.' + method, a);",
      "      }",
      "    });",
      "    const codemode = {",
      "      search: (query, options = {}) => callHost('codemode.search', typeof query === 'string' ? { query, ...(options || {}) } : (query ?? {})),",
      "      describe: (path, options = {}) => callHost('codemode.describe', typeof path === 'string' ? { path, ...(options || {}) } : (path ?? {})),",
      "      connectors: (options = {}) => callHost('codemode.connectors', options ?? {}),",
      "    };",
      "    const integrations = {",
      "      add: (input = {}) => callHost('integrations.add', input ?? {}),",
      "      list: () => callHost('integrations.list', {}),",
      "      remove: (name) => callHost('integrations.remove', typeof name === 'string' ? { name } : (name ?? {})),",
      "    };",
      ...globalDecls,
      "    try {",
      execBlock,
      "      return Response.json({ ok: true, value: value === undefined ? null : value, logs });",
      "    } catch (err) {",
      "      return Response.json({ ok: false, error: err && err.message ? err.message : String(err), logs }, { status: 400 });",
      "    }",
      "  }",
      "};",
    ].join("\n");

    try {
      const worker = env.LOADER.get(id, () => ({
        compatibilityDate: "2026-01-01",
        compatibilityFlags: ["nodejs_compat"],
        mainModule: "user.js",
        modules: { "user.js": userModule },
        globalOutbound: null,
        env: {
          HOST: env.HOST_CALLBACK,
          TOKEN: token,
        },
      }));
      return await worker.getEntrypoint().fetch(new Request("http://isolate/run"));
    } catch (err) {
      return Response.json(
        { ok: false, error: err && err.message ? err.message : String(err), logs: [] },
        { status: 400 },
      );
    }
  },
};
`

func (w *workerdSidecar) ensureStarted() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.workerdAddr != "" && w.cmd != nil && w.cmd.Process != nil && w.cmd.ProcessState == nil {
		return nil
	}

	bin, err := findWorkerdBin()
	if err != nil {
		return err
	}

	cbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	cbAddr := cbLn.Addr().String()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /call", w.handleToolCallback)
	w.callbackSrv = &http.Server{Handler: mux}
	go func() { _ = w.callbackSrv.Serve(cbLn) }()

	wPort, err := freePort()
	if err != nil {
		return err
	}
	wAddr := fmt.Sprintf("127.0.0.1:%d", wPort)

	dir, err := os.MkdirTemp("", "clankr-workerd-*")
	if err != nil {
		return err
	}
	w.tempDir = dir

	if err := os.WriteFile(filepath.Join(dir, "dispatcher.js"), []byte(dispatcherJS), 0o600); err != nil {
		return err
	}
	capnp := fmt.Sprintf(`using Workerd = import "/workerd/workerd.capnp";

const config :Workerd.Config = (
  services = [
    (name = "dispatcher", worker = .dispatcher),
    (name = "host", external = (address = "%s", http = ())),
  ],
  sockets = [
    (name = "http", address = "%s", http = (), service = "dispatcher"),
  ],
);

const dispatcher :Workerd.Worker = (
  modules = [
    (name = "dispatcher.js", esModule = embed "dispatcher.js"),
  ],
  compatibilityDate = "2026-01-01",
  bindings = [
    (name = "LOADER", workerLoader = ()),
    (name = "HOST_CALLBACK", service = "host"),
  ],
);
`, cbAddr, wAddr)
	cfgPath := filepath.Join(dir, "config.capnp")
	if err := os.WriteFile(cfgPath, []byte(capnp), 0o600); err != nil {
		return err
	}

	cmd := exec.Command(bin, "serve", "--experimental", cfgPath)
	var stderr syncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start workerd: %w", err)
	}
	w.cmd = cmd
	w.workerdAddr = wAddr

	healthClient := &http.Client{Timeout: 2 * time.Second}
	healthURL := "http://" + wAddr + "/health"
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := healthClient.Get(healthURL)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	w.cmd = nil
	w.workerdAddr = ""
	return fmt.Errorf("workerd failed to become ready: %s", strings.TrimSpace(stderr.String()))
}

func Shutdown() { defaultSidecar.stop() }

func (w *workerdSidecar) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
	}
	if w.callbackSrv != nil {
		_ = w.callbackSrv.Close()
	}
	if w.tempDir != "" {
		_ = os.RemoveAll(w.tempDir)
	}
	w.cmd, w.callbackSrv, w.workerdAddr, w.tempDir = nil, nil, "", ""
}

func (w *workerdSidecar) handleToolCallback(rw http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.Header.Get("X-Call-Token"))
	w.activeMu.Lock()
	ac := w.active[token]
	w.activeMu.Unlock()
	if ac == nil {
		http.Error(rw, "invalid call token", http.StatusUnauthorized)
		return
	}
	var in struct {
		Tool string          `json:"tool"`
		Args json.RawMessage `json:"args"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	if !IsToolAllowed(in.Tool, ac.allowlist) {
		http.Error(rw, fmt.Sprintf("tool %q is not in this bot's allowed_tools", in.Tool), http.StatusForbidden)
		return
	}
	if len(in.Args) == 0 {
		in.Args = json.RawMessage(`{}`)
	}
	callStart := time.Now()
	out, err := ac.call(ac.ctx, in.Tool, in.Args)
	rec := ToolCallRecord{Name: in.Tool, DurationMS: time.Since(callStart).Milliseconds()}
	if err != nil {
		rec.Error = err.Error()
	}
	ac.mu.Lock()
	ac.calls = append(ac.calls, rec)
	ac.mu.Unlock()
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadGateway)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	_, _ = rw.Write([]byte(out))
}

func Run(ctx context.Context, code string, allowlist []string, call ToolCaller) (Result, error) {
	return RunWithGlobals(ctx, code, allowlist, nil, call)
}

func RunWithGlobals(ctx context.Context, code string, allowlist []string, globals []string, call ToolCaller) (Result, error) {
	if strings.TrimSpace(code) == "" {
		return Result{}, fmt.Errorf("code is required")
	}
	if err := defaultSidecar.ensureStarted(); err != nil {
		return Result{}, err
	}
	start := time.Now()
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)
	ac := &activeCall{
		ctx:       ctx,
		allowlist: allowlist,
		call:      call,
	}
	defaultSidecar.activeMu.Lock()
	defaultSidecar.active[token] = ac
	defaultSidecar.activeMu.Unlock()
	defer func() {
		defaultSidecar.activeMu.Lock()
		delete(defaultSidecar.active, token)
		defaultSidecar.activeMu.Unlock()
	}()

	payload, _ := json.Marshal(map[string]any{
		"id":      "run-" + token,
		"code":    code,
		"token":   token,
		"globals": globals,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+defaultSidecar.workerdAddr+"/exec", bytes.NewReader(payload))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	snapshotCalls := func() []ToolCallRecord {
		ac.mu.Lock()
		defer ac.mu.Unlock()
		out := make([]ToolCallRecord, len(ac.calls))
		copy(out, ac.calls)
		return out
	}

	resp, err := defaultSidecar.httpClient.Do(req)
	if err != nil {
		return Result{Calls: snapshotCalls(), DurationMS: time.Since(start).Milliseconds()}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var out struct {
		OK    bool     `json:"ok"`
		Value any      `json:"value"`
		Error string   `json:"error"`
		Logs  []string `json:"logs"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Result{Calls: snapshotCalls(), DurationMS: time.Since(start).Milliseconds()}, fmt.Errorf("workerd response (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	res := Result{
		Value:      out.Value,
		Logs:       out.Logs,
		Calls:      snapshotCalls(),
		DurationMS: time.Since(start).Milliseconds(),
	}
	if !out.OK {
		return res, fmt.Errorf("%s", out.Error)
	}
	return res, nil
}
