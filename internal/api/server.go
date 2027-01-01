package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simonbalfe/flockr/internal/auth"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/internal/objvfs"
	"github.com/simonbalfe/flockr/pkg/codemode"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
	"github.com/simonbalfe/flockr/pkg/secrets"
	"github.com/simonbalfe/flockr/pkg/telemetry"
)

type sandboxReadyEntry struct {
	owner   string
	repo    string
	branch  string
	gen     uint64
	readyAt time.Time
}

type Server struct {
	PGPool                 *pgxpool.Pool
	PG                     *sqlcgen.Queries
	DBOS                   dbos.Context
	Secrets                *secrets.Store
	ParquetExporter        *telemetry.ParquetExporter
	Sandbox                sandbox.Provider
	Auth                   *auth.Manager
	BlobStore              objvfs.StreamStore
	CacheStore             objvfs.CacheObjectStore
	StaticDir              string
	MaxUploadBytes         int64
	ElectricURL            string
	ElectricSecret         string
	events                 EventHub
	piMu                   sync.Mutex
	pi                     *llm.PiClient
	codexMu                sync.Mutex
	codex                  *llm.CodexClient
	sandboxLockMu          sync.Mutex
	sandboxLocks           map[string]*sync.Mutex
	sandboxReadyMu         sync.RWMutex
	sandboxReady           map[string]sandboxReadyEntry
	boardStore             BoardStore
	toolStore              ToolStore
	boardDispatch          func(agent sqlcgen.ActorsAgent, threadID, reqID, prompt string, board *BoardTurnMeta)
	nowFn                  func() time.Time
	monitorOnce            sync.Once
	monitorStop            chan struct{}
	defaultIntOnce         sync.Once
	githubAPIBase          string
	githubGitBaseURL       string
	artifactsGitBaseURL    string
	localProxyBaseURL      string
	repoCacheRoot          string
	gitStoreOverride       gitStore
	artifactsClientFactory func(accountID string) *sandbox.ArtifactsClient
	registryMu             sync.Mutex
	registry               *codemode.ConnectorRegistry
	activeRunsMu           sync.Mutex
	activeRuns             map[string]activeRunHandle
	depsCacheUploadMu      sync.Mutex
	depsCacheUploading     map[string]bool
	snapper                snapperCache[snapperList]
	snapperWaiting         snapperCache[snapperWaiting]
	snapperTimeout         time.Duration
}

func (s *Server) InitDBOS(ctx context.Context, databaseURL string) error {
	if strings.TrimSpace(databaseURL) == "" {
		return nil
	}
	dbosCtx, err := dbos.NewContext(ctx, dbos.Config{
		AppName:     "flockr",
		DatabaseURL: databaseURL,
	})
	if err != nil {
		return err
	}
	dbos.RegisterWorkflow(dbosCtx, s.runAgentTurnWorkflow, dbos.WithWorkflowName("flockr.agent_turn"))
	if err := dbos.Launch(dbosCtx); err != nil {
		_ = dbos.Shutdown(dbosCtx, 5*time.Second)
		return err
	}
	s.DBOS = dbosCtx
	s.piMu.Lock()
	if s.pi != nil {
		s.pi.DisableInternalRetry = true
	}
	s.piMu.Unlock()
	s.cancelStalePendingWorkflows(dbosCtx)
	log.Printf("dbos launched (app=flockr)")
	return nil
}

func (s *Server) cancelStalePendingWorkflows(dbosCtx dbos.Context) {
	if dbosCtx == nil {
		return
	}
	cutoff := time.Now().UTC().Add(-2 * time.Minute)
	wfs, err := dbos.ListWorkflows(
		dbosCtx,
		dbos.WithFilterStatus(dbos.WorkflowStatusPending),
		dbos.WithFilterLoadInput(false),
		dbos.WithFilterLoadOutput(false),
	)
	if err != nil || len(wfs) == 0 {
		return
	}
	var staleIDs []string
	for _, wf := range wfs {
		ts := wf.UpdatedAt
		if ts.IsZero() {
			ts = wf.CreatedAt
		}
		if !ts.IsZero() && ts.Before(cutoff) {
			staleIDs = append(staleIDs, wf.ID)
		}
	}
	if len(staleIDs) == 0 {
		return
	}
	if err := dbos.CancelWorkflows(dbosCtx, staleIDs); err != nil {
		log.Printf("dbos cancel stale pending workflows (%d) failed: %v", len(staleIDs), err)
		return
	}
	log.Printf("dbos cancelled %d stale pre-deploy pending workflows", len(staleIDs))
}

func (s *Server) codexClient() *llm.CodexClient {
	if s.Auth != nil && s.Auth.Codex != nil {
		return s.Auth.Codex
	}
	s.codexMu.Lock()
	defer s.codexMu.Unlock()
	if s.codex == nil {
		s.codex = llm.NewCodexClient("")
	}
	return s.codex
}

func (s *Server) claudeClient() *llm.ClaudeClient {
	if s.Auth != nil && s.Auth.Claude != nil {
		return s.Auth.Claude
	}
	return llm.NewClaudeClient("")
}

func (s *Server) resolveProviderKey(_ context.Context, _, envKey string) string {
	if v := s.resolveSecretValue(envKey); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(envKey))
}

func (s *Server) selectLLMClient(provider, model string) (llm.Client, string, string) {
	prov := strings.ToLower(strings.TrimSpace(provider))
	mod := strings.TrimSpace(model)
	if mod == "" && (prov == "" || prov == "pi") {
		mod = llm.DefaultModel
	}
	directProvider := prov == "anthropic-direct"
	directModel := prov != "openrouter" && strings.HasPrefix(mod, "anthropic-direct/")
	if directProvider || directModel {
		stripped := strings.TrimPrefix(strings.TrimPrefix(mod, "anthropic-direct/"), "anthropic/")
		if stripped == "" {
			stripped = llm.DefaultClaudeModel
		}
		return &llm.ClaudeDirectClient{Claude: s.claudeClient()}, "anthropic-direct", stripped
	}
	claudeProvider := (prov == "anthropic" || prov == "claude-bridge") && !strings.HasPrefix(mod, "google-ai-ultra/") && !strings.HasPrefix(mod, "openai-codex/")
	claudeModel := prov != "openrouter" && (strings.HasPrefix(mod, "anthropic/") || strings.HasPrefix(mod, "claude-bridge/"))
	if claudeProvider || claudeModel {
		stripped := strings.TrimPrefix(strings.TrimPrefix(mod, "anthropic/"), "claude-bridge/")
		if stripped == "" {
			stripped = llm.DefaultClaudeModel
		}
		client := s.claudeClient()
		return client, "claude-bridge/" + client.AuthMode(), stripped
	}
	codexProvider := (prov == "openai-codex" || prov == "codex") && !strings.HasPrefix(mod, "google-ai-ultra/")
	if codexProvider || strings.HasPrefix(mod, "openai-codex/") || strings.HasPrefix(mod, "codex/") {
		stripped := strings.TrimPrefix(strings.TrimPrefix(mod, "openai-codex/"), "codex/")
		return s.codexClient(), "openai-codex", stripped
	}
	if prov == "openrouter" {
		key := s.resolveProviderKey(context.Background(), "openrouter", "OPENROUTER_API_KEY")
		return llm.NewOpenRouter(key), "openrouter", strings.TrimPrefix(mod, "openrouter/")
	}
	if prov == "gemini" {
		key := s.resolveProviderKey(context.Background(), "gemini", "GEMINI_API_KEY")
		return llm.NewGemini(key), "gemini", strings.TrimPrefix(mod, "gemini/")
	}
	if prov != "" && prov != "pi" && prov != "pi-acp" && mod != "" && !strings.Contains(mod, "/") {
		mod = prov + "/" + mod
	}
	if _, lpErr := exec.LookPath("pi"); lpErr != nil {
		if key := s.resolveProviderKey(context.Background(), "openrouter", "OPENROUTER_API_KEY"); key != "" {
			if strings.HasPrefix(mod, "google-ai-ultra/") {
				mod = "google/" + strings.TrimPrefix(mod, "google-ai-ultra/")
			}
			return llm.NewOpenRouter(key), "openrouter", mod
		}
	}
	return s.piClient(), "pi-inference", mod
}

func (s *Server) ShutdownDBOS(timeout time.Duration) {
	if s.DBOS != nil {
		_ = dbos.Shutdown(s.DBOS, timeout)
		s.DBOS = nil
	}
}

func (s *Server) piClient() *llm.PiClient {
	s.piMu.Lock()
	defer s.piMu.Unlock()
	if s.pi == nil {
		s.pi = llm.NewPi("")
		s.pi.DisableInternalRetry = s.DBOS != nil
	}
	return s.pi
}

func (s *Server) sandboxKeyMutex(key string) *sync.Mutex {
	s.sandboxLockMu.Lock()
	defer s.sandboxLockMu.Unlock()
	if s.sandboxLocks == nil {
		s.sandboxLocks = make(map[string]*sync.Mutex)
	}
	mu, ok := s.sandboxLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		s.sandboxLocks[key] = mu
	}
	return mu
}

func (s *Server) sandboxProviderGen(key string) uint64 {
	if s.Sandbox == nil {
		return 0
	}
	if tracker, ok := s.Sandbox.(sandbox.GenerationTracker); ok {
		return tracker.SandboxGeneration(key)
	}
	return 0
}

func (s *Server) isSandboxReadyCached(key, owner, repo, branch string) bool {
	gen := s.sandboxProviderGen(key)
	s.sandboxReadyMu.RLock()
	defer s.sandboxReadyMu.RUnlock()
	if s.sandboxReady == nil {
		return false
	}
	entry, ok := s.sandboxReady[key]
	if !ok {
		return false
	}
	return entry.owner == owner && entry.repo == repo && entry.branch == branch && entry.gen == gen
}

func (s *Server) markSandboxReady(key, owner, repo, branch string) {
	gen := s.sandboxProviderGen(key)
	s.sandboxReadyMu.Lock()
	if s.sandboxReady == nil {
		s.sandboxReady = make(map[string]sandboxReadyEntry)
	}
	s.sandboxReady[key] = sandboxReadyEntry{
		owner:   owner,
		repo:    repo,
		branch:  branch,
		gen:     gen,
		readyAt: time.Now().UTC(),
	}
	s.sandboxReadyMu.Unlock()
}

func (s *Server) invalidateSandboxReady(key string) {
	s.sandboxReadyMu.Lock()
	if s.sandboxReady != nil {
		delete(s.sandboxReady, key)
	}
	s.sandboxReadyMu.Unlock()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.NewHumaAPI(mux)
	mux.HandleFunc("POST /api/v1/telemetry/flush", s.handleFlushTelemetry)
	mux.Handle("POST /v1/traces", s.tracesHandler())
	mux.HandleFunc("POST /api/v1/sandboxes/cache/clear", s.handleClearSandboxDepsCache)
	mux.HandleFunc("GET /api/v1/events", s.handleV1Events)
	mux.HandleFunc("POST /api/v1/uploads", s.handleUpload)
	mux.HandleFunc("GET /api/v1/uploads/{id}", s.handleGetUpload)
	mux.HandleFunc("POST /api/v1/agents/{id}/cancel", s.handleCancelAgentRun)
	mux.HandleFunc("POST /api/v1/agents/{id}/clear", s.handleClearAgentSession)
	mux.HandleFunc("GET /api/v1/shapes", s.handleShapes)
	mux.HandleFunc("GET /api/v1/tools", s.handleListTools)
	mux.HandleFunc("GET /api/v1/tools/bootstrap.sh", s.handleToolsBootstrap)
	mux.HandleFunc("GET /api/v1/tools/{name}", s.handleGetTool)
	mux.HandleFunc("PUT /api/v1/tools/{name}", s.handleUpsertTool)
	mux.HandleFunc("DELETE /api/v1/tools/{name}", s.handleDeleteTool)
	mux.HandleFunc("PUT /api/v1/tools/{name}/releases/{version}/{platform}", s.handlePublishToolRelease)
	mux.HandleFunc("GET /api/v1/tools/{name}/download/{platform}", s.handleDownloadToolRelease)
	mux.HandleFunc("/git/", s.handleGitProxy)
	mux.HandleFunc("POST /mcp", s.handleMCPGateway)
	mux.HandleFunc("POST /api/v1/skills/suggestions", s.handleSuggestSkill)
	mux.HandleFunc("POST /api/v1/skills/suggestions/approve", s.handleDecideSkill(true))
	mux.HandleFunc("POST /api/v1/skills/suggestions/decline", s.handleDecideSkill(false))
	mux.HandleFunc("GET /api/providers", s.handleListProviders)
	mux.HandleFunc("GET /api/models", s.handleListModels)
	mux.HandleFunc("POST /api/providers/{name}/login", s.handleProviderLogin)
	mux.HandleFunc("POST /api/providers/{name}/complete", s.handleProviderComplete)
	mux.HandleFunc("POST /api/providers/{name}/logout", s.handleProviderLogout)
	for _, add := range extraRoutes {
		add(s, mux)
	}

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	})

	if s.StaticDir != "" {
		fs := http.FileServer(http.Dir(s.StaticDir))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
				return
			}
			p := filepath.Join(s.StaticDir, filepath.Clean(r.URL.Path))
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				fs.ServeHTTP(w, r)
				return
			}
			http.ServeFile(w, r, filepath.Join(s.StaticDir, "index.html"))
		})
	}
	return cors(mux)
}

func (s *Server) handleFlushTelemetry(w http.ResponseWriter, r *http.Request) {
	if s.ParquetExporter == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "parquet exporter not configured"})
		return
	}
	res, err := s.ParquetExporter.Flush(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleClearAgentSession(w http.ResponseWriter, r *http.Request) {
	if s.PG == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "DATABASE_URL is not configured"})
		return
	}
	agentID := strings.TrimSpace(r.PathValue("id"))
	if agentID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent id is required"})
		return
	}
	ag, err := s.PG.GetAgent(r.Context(), agentID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent not found"})
		return
	}
	s.cancelActiveRun(ag.ID)
	thread, err := s.PG.CreateThread(r.Context(), sqlcgen.CreateThreadParams{
		ID:           uuid.NewString(),
		AgentID:      ag.ID,
		IssueKey:     "",
		Title:        "Main",
		AcpSessionID: "",
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emit("agents")
	writeJSON(w, http.StatusOK, map[string]string{
		"agent_id":  ag.ID,
		"thread_id": thread.ID,
	})
}

func (s *Server) WebhookOnlyHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/webhooks/{id}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "legacy SQLite webhooks retired; Postgres webhooks not yet configured"})
	})
	return cors(mux)
}

type onceHeaderResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *onceHeaderResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *onceHeaderResponseWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(b)
}

func (w *onceHeaderResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *onceHeaderResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack unsupported")
}

func (w *onceHeaderResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &onceHeaderResponseWriter{ResponseWriter: w}
		if isProviderAuthPath(r.URL.Path) {
			guardProviderAuth(rw, r, next)
			return
		}
		if isSameOriginPath(r.URL.Path) {
			guardSameOrigin(rw, r, next)
			return
		}
		rw.Header().Set("Access-Control-Allow-Origin", "*")
		allowCrossOriginRequests(rw)
		if r.Method == http.MethodOptions {
			rw.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(rw, r)
	})
}

func allowCrossOriginRequests(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Webhook-Secret")
}

func isSameOriginPath(path string) bool {
	return strings.HasPrefix(path, "/api/v1/") || strings.HasPrefix(path, "/git/")
}

func isRepoContentPath(path string) bool {
	if path == "/api/v1/agent-config" || strings.HasPrefix(path, "/api/v1/agent-config/") || strings.HasPrefix(path, "/api/v1/skills/suggestions") || strings.HasPrefix(path, "/api/v1/snapper/") {
		return true
	}
	rest, ok := strings.CutPrefix(path, "/api/v1/repos/")
	parts := strings.Split(rest, "/")
	return ok && len(parts) >= 3 && (parts[2] == "tree" || parts[2] == "file" || parts[2] == "commits")
}

func guardSameOrigin(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if origin := r.Header.Get("Origin"); origin != "" {
		if !allowedProviderAuthOrigin(origin, r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "origin not allowed"})
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		allowCrossOriginRequests(w)
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if isRepoContentPath(r.URL.Path) {
		w.Header().Set("Cache-Control", "no-store")
	}
	next.ServeHTTP(w, r)
}

var extraRoutes []func(*Server, *http.ServeMux)

func isProviderAuthPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/providers/")
	return ok && (strings.HasSuffix(rest, "/login") || strings.HasSuffix(rest, "/complete") || strings.HasSuffix(rest, "/logout"))
}

func allowedProviderAuthOrigin(origin, host string) bool {
	switch origin {
	case "wails://wails", "http://wails.localhost":
		return true
	case "http://localhost:5174", "http://127.0.0.1:5174":
		name, _, err := net.SplitHostPort(host)
		if err == nil && (name == "127.0.0.1" || name == "localhost") {
			return true
		}
	}
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && strings.EqualFold(u.Host, host)
}

func guardProviderAuth(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if origins := r.Header.Values("Origin"); len(origins) > 0 && (len(origins) > 1 || !allowedProviderAuthOrigin(origins[0], r.Host)) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "origin not allowed"})
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.ContentLength != 0 {
		if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}
	}
	next.ServeHTTP(w, r)
}

func (s *Server) handleListProviders(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	byID := make(map[string]auth.ProviderStatus)
	if s.Auth != nil {
		for _, p := range s.Auth.ListProviders(ctx) {
			byID[p.ID] = p
		}
	}

	openRouterStatus := "not_ready"
	if s.resolveProviderKey(ctx, "openrouter", "OPENROUTER_API_KEY") != "" {
		openRouterStatus = "ready"
	}
	byID["openrouter"] = auth.ProviderStatus{
		ID:     "openrouter",
		Label:  "OpenRouter",
		Status: openRouterStatus,
	}

	piBin := strings.TrimSpace(os.Getenv("PI_BIN"))
	if piBin == "" {
		piBin = "pi"
	}
	piStatus := "not_ready"
	if _, err := exec.LookPath(piBin); err == nil {
		piStatus = "ready"
	}
	byID["pi-acp"] = auth.ProviderStatus{
		ID:     "pi-acp",
		Label:  "Pi Runtime",
		Status: piStatus,
	}

	geminiStatus := "not_ready"
	if s.resolveProviderKey(ctx, "gemini", "GEMINI_API_KEY") != "" {
		geminiStatus = "ready"
	}
	byID["gemini"] = auth.ProviderStatus{
		ID:     "gemini",
		Label:  "Google Gemini API",
		Status: geminiStatus,
	}

	order := []string{
		"google-ai-ultra",
		"openai-codex",
		"openrouter",
		"pi-acp",
		"anthropic",
		"anthropic-direct",
		"github-copilot",
		"gemini",
	}
	out := make([]auth.ProviderStatus, 0, len(byID))
	seen := make(map[string]bool, len(order))
	for _, id := range order {
		if p, ok := byID[id]; ok {
			out = append(out, p)
			seen[id] = true
		}
	}
	for id, p := range byID {
		if !seen[id] {
			out = append(out, p)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleProviderLogin(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("auth manager not configured"))
		return
	}
	var body struct {
		NewAccount bool `json:"new_account"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid request body"))
		return
	}
	sess, err := s.Auth.StartLogin(r.PathValue("name"), body.NewAccount)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleProviderLogout(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("auth manager not configured"))
		return
	}
	warning, err := s.Auth.Logout(r.Context(), r.PathValue("name"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	clearCodexModelCache()
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out", "warning": warning})
}

func (s *Server) handleProviderComplete(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("auth manager not configured"))
		return
	}
	var body struct {
		CallbackURL string `json:"callback_url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid request body"))
		return
	}
	first, err := s.Auth.CompleteLogin(r.Context(), r.PathValue("name"), body.CallbackURL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	clearCodexModelCache()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "first_sign_in": first})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}
