package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simonbalfe/flockr/internal/objvfs"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	maxToolReleaseBytes = 256 << 20
	releasesManifestKey = "releases/manifest.json"
)

var (
	errToolNotFound    = errors.New("tool not found")
	errReleaseNotFound = errors.New("tool release not found")
	reToolName         = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	reToolVersion      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}$`)
	reToolPlatform     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

type PublishToolReleaseInput struct {
	Name      string
	Version   string
	Platform  string
	Summary   string
	AuthHint  string
	DocPath   string
	Kind      string
	Sha256    string
	SizeBytes int64
	R2Key     string
}

type ToolMetadataPatch struct {
	Summary  *string `json:"summary,omitempty"`
	AuthHint *string `json:"auth_hint,omitempty"`
	DocPath  *string `json:"doc_path,omitempty"`
	Kind     *string `json:"kind,omitempty"`
}

type ToolStore interface {
	ListTools(ctx context.Context) ([]sqlcgen.CoreTool, error)
	GetTool(ctx context.Context, name string) (sqlcgen.CoreTool, error)
	UpsertToolMetadata(ctx context.Context, name string, patch ToolMetadataPatch) (sqlcgen.CoreTool, error)
	DeleteTool(ctx context.Context, name string) error
	ListLatestToolReleases(ctx context.Context) ([]sqlcgen.CoreToolRelease, error)
	ListToolReleases(ctx context.Context, toolName string) ([]sqlcgen.CoreToolRelease, error)
	GetLatestToolRelease(ctx context.Context, toolName, platform string) (sqlcgen.CoreToolRelease, error)
	GetToolReleaseByVersion(ctx context.Context, toolName, version, platform string) (sqlcgen.CoreToolRelease, error)
	PublishRelease(ctx context.Context, in PublishToolReleaseInput) (sqlcgen.CoreTool, sqlcgen.CoreToolRelease, error)
	GetDocBody(ctx context.Context, path string) (string, bool)
}

type pgToolStore struct {
	pool *pgxpool.Pool
	q    *sqlcgen.Queries
}

func (s *Server) getToolStore() ToolStore {
	if s.toolStore != nil {
		return s.toolStore
	}
	if s.PGPool == nil || s.PG == nil {
		return nil
	}
	return &pgToolStore{pool: s.PGPool, q: s.PG}
}

func (p *pgToolStore) ListTools(ctx context.Context) ([]sqlcgen.CoreTool, error) {
	return p.q.ListTools(ctx)
}

func (p *pgToolStore) GetTool(ctx context.Context, name string) (sqlcgen.CoreTool, error) {
	t, err := p.q.GetTool(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.CoreTool{}, errToolNotFound
	}
	return t, err
}

func (p *pgToolStore) UpsertToolMetadata(ctx context.Context, name string, patch ToolMetadataPatch) (sqlcgen.CoreTool, error) {
	existing, err := p.q.GetTool(ctx, name)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.CoreTool{}, err
	}
	summary := existing.Summary
	authHint := existing.AuthHint
	docPath := existing.DocPath
	kind := existing.Kind
	if kind == "" {
		kind = "binary"
	}
	if patch.Summary != nil {
		summary = *patch.Summary
	}
	if patch.AuthHint != nil {
		authHint = *patch.AuthHint
	}
	if patch.DocPath != nil {
		docPath = *patch.DocPath
	}
	if patch.Kind != nil && *patch.Kind != "" {
		kind = *patch.Kind
	}
	return p.q.ReplaceToolMetadata(ctx, sqlcgen.ReplaceToolMetadataParams{
		Name:     name,
		Summary:  summary,
		AuthHint: authHint,
		DocPath:  docPath,
		Kind:     kind,
	})
}

func (p *pgToolStore) DeleteTool(ctx context.Context, name string) error {
	return p.q.DeleteTool(ctx, name)
}

func (p *pgToolStore) ListLatestToolReleases(ctx context.Context) ([]sqlcgen.CoreToolRelease, error) {
	return p.q.ListLatestToolReleases(ctx)
}

func (p *pgToolStore) ListToolReleases(ctx context.Context, toolName string) ([]sqlcgen.CoreToolRelease, error) {
	return p.q.ListToolReleases(ctx, toolName)
}

func (p *pgToolStore) GetLatestToolRelease(ctx context.Context, toolName, platform string) (sqlcgen.CoreToolRelease, error) {
	r, err := p.q.GetLatestToolRelease(ctx, sqlcgen.GetLatestToolReleaseParams{
		ToolName: toolName,
		Platform: platform,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.CoreToolRelease{}, errReleaseNotFound
	}
	return r, err
}

func (p *pgToolStore) GetToolReleaseByVersion(ctx context.Context, toolName, version, platform string) (sqlcgen.CoreToolRelease, error) {
	r, err := p.q.GetToolReleaseByVersion(ctx, sqlcgen.GetToolReleaseByVersionParams{
		ToolName: toolName,
		Version:  version,
		Platform: platform,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.CoreToolRelease{}, errReleaseNotFound
	}
	return r, err
}

func (p *pgToolStore) PublishRelease(ctx context.Context, in PublishToolReleaseInput) (sqlcgen.CoreTool, sqlcgen.CoreToolRelease, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return sqlcgen.CoreTool{}, sqlcgen.CoreToolRelease{}, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	q := sqlcgen.New(tx)
	kind := in.Kind
	if kind == "" {
		if existing, gerr := q.GetTool(ctx, in.Name); gerr == nil && existing.Kind != "" {
			kind = existing.Kind
		} else {
			kind = "binary"
		}
	}
	tool, err := q.UpsertTool(ctx, sqlcgen.UpsertToolParams{
		Name:     in.Name,
		Summary:  in.Summary,
		AuthHint: in.AuthHint,
		DocPath:  in.DocPath,
		Kind:     kind,
	})
	if err != nil {
		return sqlcgen.CoreTool{}, sqlcgen.CoreToolRelease{}, err
	}
	if err := q.ClearLatestToolRelease(ctx, sqlcgen.ClearLatestToolReleaseParams{
		ToolName: in.Name,
		Platform: in.Platform,
	}); err != nil {
		return sqlcgen.CoreTool{}, sqlcgen.CoreToolRelease{}, err
	}
	rel, err := q.UpsertToolRelease(ctx, sqlcgen.UpsertToolReleaseParams{
		ToolName:  in.Name,
		Version:   in.Version,
		Platform:  in.Platform,
		Sha256:    in.Sha256,
		SizeBytes: in.SizeBytes,
		R2Key:     in.R2Key,
	})
	if err != nil {
		return sqlcgen.CoreTool{}, sqlcgen.CoreToolRelease{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return sqlcgen.CoreTool{}, sqlcgen.CoreToolRelease{}, err
	}
	return tool, rel, nil
}

func (p *pgToolStore) GetDocBody(ctx context.Context, path string) (string, bool) {
	doc, err := p.q.GetDoc(ctx, path)
	if err != nil {
		return "", false
	}
	return doc.Body, true
}

type ToolReleaseSummary struct {
	Version     string    `json:"version"`
	Platform    string    `json:"platform"`
	Sha256      string    `json:"sha256"`
	SizeBytes   int64     `json:"size_bytes"`
	PublishedAt time.Time `json:"published_at"`
}

type ToolReleaseDetail struct {
	Version     string    `json:"version"`
	Platform    string    `json:"platform"`
	Sha256      string    `json:"sha256"`
	SizeBytes   int64     `json:"size_bytes"`
	IsLatest    bool      `json:"is_latest"`
	PublishedAt time.Time `json:"published_at"`
}

type ToolListEntry struct {
	Name           string               `json:"name"`
	Summary        string               `json:"summary"`
	AuthHint       string               `json:"auth_hint"`
	DocPath        string               `json:"doc_path"`
	Kind           string               `json:"kind"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
	LatestReleases []ToolReleaseSummary `json:"latest_releases"`
}

type ToolDetailView struct {
	Name       string              `json:"name"`
	Summary    string              `json:"summary"`
	AuthHint   string              `json:"auth_hint"`
	DocPath    string              `json:"doc_path"`
	Kind       string              `json:"kind"`
	CreatedAt  time.Time           `json:"created_at"`
	UpdatedAt  time.Time           `json:"updated_at"`
	DocContent string              `json:"doc_content,omitempty"`
	Releases   []ToolReleaseDetail `json:"releases"`
}

type manifestRelease struct {
	Version     string    `json:"version"`
	Platform    string    `json:"platform"`
	Sha256      string    `json:"sha256"`
	SizeBytes   int64     `json:"size_bytes"`
	R2Key       string    `json:"r2_key"`
	PublishedAt time.Time `json:"published_at"`
}

type manifestTool struct {
	Name           string            `json:"name"`
	Summary        string            `json:"summary"`
	AuthHint       string            `json:"auth_hint"`
	DocPath        string            `json:"doc_path"`
	Kind           string            `json:"kind"`
	LatestReleases []manifestRelease `json:"latest_releases"`
}

type releasesManifest struct {
	GeneratedAt time.Time      `json:"generated_at"`
	Tools       []manifestTool `json:"tools"`
}

func (s *Server) checkToolsReadAuth(w http.ResponseWriter, r *http.Request) bool {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if authHeader == "" {
		return true
	}
	token := s.resolveSecretValue("FLOCKR_RELEASES_TOKEN")
	if token == "" {
		return true
	}
	if !strings.HasPrefix(authHeader, "Bearer ") {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("invalid releases bearer token"))
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("invalid releases bearer token"))
		return false
	}
	return true
}

func (s *Server) checkToolsWriteAuth(w http.ResponseWriter, r *http.Request) bool {
	token := s.resolveSecretValue("FLOCKR_RELEASES_TOKEN")
	if token == "" {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("FLOCKR_RELEASES_TOKEN is not configured"))
		return false
	}
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(authHeader, "Bearer ") {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("missing or invalid releases bearer token"))
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("invalid releases bearer token"))
		return false
	}
	return true
}

func validateToolName(name string) error {
	if name == "bootstrap.sh" || !reToolName.MatchString(name) {
		return fmt.Errorf("invalid tool name %q", name)
	}
	return nil
}

func validateToolVersion(version string) error {
	if !reToolVersion.MatchString(version) || strings.Contains(version, "..") {
		return fmt.Errorf("invalid version %q", version)
	}
	return nil
}

func validateToolPlatform(platform string) error {
	if !reToolPlatform.MatchString(platform) {
		return fmt.Errorf("invalid platform %q", platform)
	}
	return nil
}

func validateToolKind(kind string) error {
	if kind != "" && kind != "binary" && kind != "script" {
		return fmt.Errorf("invalid kind %q (must be binary or script)", kind)
	}
	return nil
}

func (s *Server) handleListTools(w http.ResponseWriter, r *http.Request) {
	if !s.checkToolsReadAuth(w, r) {
		return
	}
	ts := s.getToolStore()
	if ts == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("tool registry database is not configured"))
		return
	}
	tools, err := ts.ListTools(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	latest, err := ts.ListLatestToolReleases(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	byTool := make(map[string][]ToolReleaseSummary, len(tools))
	for _, rel := range latest {
		byTool[rel.ToolName] = append(byTool[rel.ToolName], ToolReleaseSummary{
			Version:     rel.Version,
			Platform:    rel.Platform,
			Sha256:      rel.Sha256,
			SizeBytes:   rel.SizeBytes,
			PublishedAt: rel.PublishedAt,
		})
	}
	out := make([]ToolListEntry, 0, len(tools))
	for _, t := range tools {
		rels := byTool[t.Name]
		if rels == nil {
			rels = []ToolReleaseSummary{}
		}
		out = append(out, ToolListEntry{
			Name:           t.Name,
			Summary:        t.Summary,
			AuthHint:       t.AuthHint,
			DocPath:        t.DocPath,
			Kind:           t.Kind,
			CreatedAt:      t.CreatedAt,
			UpdatedAt:      t.UpdatedAt,
			LatestReleases: rels,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": out})
}

func (s *Server) handleGetTool(w http.ResponseWriter, r *http.Request) {
	if !s.checkToolsReadAuth(w, r) {
		return
	}
	ts := s.getToolStore()
	if ts == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("tool registry database is not configured"))
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if err := validateToolName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tool, err := ts.GetTool(r.Context(), name)
	if errors.Is(err, errToolNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	rels, err := ts.ListToolReleases(r.Context(), name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	relViews := make([]ToolReleaseDetail, 0, len(rels))
	for _, rel := range rels {
		relViews = append(relViews, ToolReleaseDetail{
			Version:     rel.Version,
			Platform:    rel.Platform,
			Sha256:      rel.Sha256,
			SizeBytes:   rel.SizeBytes,
			IsLatest:    rel.IsLatest,
			PublishedAt: rel.PublishedAt,
		})
	}
	view := ToolDetailView{
		Name:      tool.Name,
		Summary:   tool.Summary,
		AuthHint:  tool.AuthHint,
		DocPath:   tool.DocPath,
		Kind:      tool.Kind,
		CreatedAt: tool.CreatedAt,
		UpdatedAt: tool.UpdatedAt,
		Releases:  relViews,
	}
	if tool.DocPath != "" {
		if body, ok := ts.GetDocBody(r.Context(), tool.DocPath); ok {
			view.DocContent = body
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleUpsertTool(w http.ResponseWriter, r *http.Request) {
	if !s.checkToolsWriteAuth(w, r) {
		return
	}
	ts := s.getToolStore()
	if ts == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("tool registry database is not configured"))
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if err := validateToolName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var patch ToolMetadataPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if patch.Kind != nil {
		if err := validateToolKind(*patch.Kind); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	tool, err := ts.UpsertToolMetadata(r.Context(), name, patch)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if s.BlobStore != nil {
		_ = s.writeReleasesManifest(r.Context(), ts)
	}
	writeJSON(w, http.StatusOK, tool)
}

func (s *Server) handleDeleteTool(w http.ResponseWriter, r *http.Request) {
	if !s.checkToolsWriteAuth(w, r) {
		return
	}
	ts := s.getToolStore()
	if ts == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("tool registry database is not configured"))
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if err := validateToolName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := ts.DeleteTool(r.Context(), name); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if s.BlobStore != nil {
		_ = s.writeReleasesManifest(r.Context(), ts)
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "deleted": true})
}

func queryOrHeader(r *http.Request, qKey, hKey string) string {
	if v := strings.TrimSpace(r.URL.Query().Get(qKey)); v != "" {
		return v
	}
	return strings.TrimSpace(r.Header.Get(hKey))
}

func (s *Server) handlePublishToolRelease(w http.ResponseWriter, r *http.Request) {
	if !s.checkToolsWriteAuth(w, r) {
		return
	}
	ts := s.getToolStore()
	if ts == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("tool registry database is not configured"))
		return
	}
	if s.BlobStore == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("R2 blob store is not configured"))
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	version := strings.TrimSpace(r.PathValue("version"))
	platform := strings.TrimSpace(r.PathValue("platform"))
	if err := validateToolName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := validateToolVersion(version); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := validateToolPlatform(platform); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	summary := queryOrHeader(r, "summary", "X-Tool-Summary")
	authHint := queryOrHeader(r, "auth_hint", "X-Tool-Auth-Hint")
	docPath := queryOrHeader(r, "doc_path", "X-Tool-Doc-Path")
	kind := queryOrHeader(r, "kind", "X-Tool-Kind")
	if err := validateToolKind(kind); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	tmp, err := os.CreateTemp("", "flockr-tool-release-*")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("create temp file: %w", err))
		return
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	hasher := sha256.New()
	limited := io.LimitReader(r.Body, maxToolReleaseBytes+1)
	written, err := io.Copy(io.MultiWriter(tmp, hasher), limited)
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("read release payload: %w", err))
		return
	}
	if written == 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("empty release payload"))
		return
	}
	if written > maxToolReleaseBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("release exceeds %d byte limit", maxToolReleaseBytes))
		return
	}
	shaHex := hex.EncodeToString(hasher.Sum(nil))
	r2Key := fmt.Sprintf("releases/%s/%s/%s", name, version, platform)

	if err := s.BlobStore.PutStream(r.Context(), r2Key, tmp, written, shaHex, "application/octet-stream"); err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("upload release to object store: %w", err))
		return
	}

	tool, rel, err := ts.PublishRelease(r.Context(), PublishToolReleaseInput{
		Name:      name,
		Version:   version,
		Platform:  platform,
		Summary:   summary,
		AuthHint:  authHint,
		DocPath:   docPath,
		Kind:      kind,
		Sha256:    shaHex,
		SizeBytes: written,
		R2Key:     r2Key,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.writeReleasesManifest(r.Context(), ts); err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("write releases manifest: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tool":    tool,
		"release": rel,
	})
}

func (s *Server) writeReleasesManifest(ctx context.Context, ts ToolStore) error {
	tools, err := ts.ListTools(ctx)
	if err != nil {
		return err
	}
	latest, err := ts.ListLatestToolReleases(ctx)
	if err != nil {
		return err
	}
	byTool := make(map[string][]manifestRelease, len(tools))
	for _, rel := range latest {
		byTool[rel.ToolName] = append(byTool[rel.ToolName], manifestRelease{
			Version:     rel.Version,
			Platform:    rel.Platform,
			Sha256:      rel.Sha256,
			SizeBytes:   rel.SizeBytes,
			R2Key:       rel.R2Key,
			PublishedAt: rel.PublishedAt,
		})
	}
	now := time.Now().UTC()
	if s.nowFn != nil {
		now = s.nowFn().UTC()
	}
	entries := make([]manifestTool, 0, len(tools))
	for _, t := range tools {
		rels := byTool[t.Name]
		if rels == nil {
			rels = []manifestRelease{}
		}
		entries = append(entries, manifestTool{
			Name:           t.Name,
			Summary:        t.Summary,
			AuthHint:       t.AuthHint,
			DocPath:        t.DocPath,
			Kind:           t.Kind,
			LatestReleases: rels,
		})
	}
	raw, err := json.MarshalIndent(releasesManifest{
		GeneratedAt: now,
		Tools:       entries,
	}, "", "  ")
	if err != nil {
		return err
	}
	return s.BlobStore.Put(ctx, releasesManifestKey, append(raw, '\n'))
}

func (s *Server) handleDownloadToolRelease(w http.ResponseWriter, r *http.Request) {
	if !s.checkToolsReadAuth(w, r) {
		return
	}
	ts := s.getToolStore()
	if ts == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("tool registry database is not configured"))
		return
	}
	if s.BlobStore == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("R2 blob store is not configured"))
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	platform := strings.TrimSpace(r.PathValue("platform"))
	if err := validateToolName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := validateToolPlatform(platform); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if version != "" {
		if err := validateToolVersion(version); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}

	var (
		rel sqlcgen.CoreToolRelease
		err error
	)
	if version != "" {
		rel, err = ts.GetToolReleaseByVersion(r.Context(), name, version, platform)
		if errors.Is(err, errReleaseNotFound) && platform != "any" {
			rel, err = ts.GetToolReleaseByVersion(r.Context(), name, version, "any")
		}
	} else {
		rel, err = ts.GetLatestToolRelease(r.Context(), name, platform)
		if errors.Is(err, errReleaseNotFound) && platform != "any" {
			rel, err = ts.GetLatestToolRelease(r.Context(), name, "any")
		}
	}
	if errors.Is(err, errReleaseNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	rc, streamLen, err := s.BlobStore.GetStream(r.Context(), rel.R2Key)
	if errors.Is(err, objvfs.ErrNotFound) {
		writeErr(w, http.StatusNotFound, fmt.Errorf("release blob not found"))
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("fetch release blob: %w", err))
		return
	}
	defer rc.Close()

	contentLen := rel.SizeBytes
	if contentLen <= 0 && streamLen > 0 {
		contentLen = streamLen
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.Header().Set("X-Checksum-Sha256", rel.Sha256)
	w.Header().Set("X-Tool-Version", rel.Version)
	w.Header().Set("X-Tool-Platform", rel.Platform)
	if contentLen > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(contentLen, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (s *Server) handleToolsBootstrap(w http.ResponseWriter, r *http.Request) {
	if !s.checkToolsReadAuth(w, r) {
		return
	}
	scheme := "http"
	if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		scheme = proto
	} else if r.TLS != nil {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = "127.0.0.1:8788"
	}
	base := fmt.Sprintf("%s://%s", scheme, host)

	script := fmt.Sprintf(`#!/bin/sh
set -eu
FLOCKR_URL="${FLOCKR_URL:-%s}"
BIN_DIR="${FLOCKR_BIN_DIR:-$HOME/.local/bin}"
if ! command -v bun >/dev/null 2>&1 && [ ! -x "$HOME/.bun/bin/bun" ]; then
  echo "error: bun is required to run flockr (install from https://bun.sh)" >&2
  exit 1
fi
mkdir -p "$BIN_DIR"
TMP_BIN="$(mktemp "$BIN_DIR/.flockr.tmp.XXXXXX")"
TMP_HDR="$(mktemp)"
cleanup() {
  rm -f "$TMP_BIN" "$TMP_HDR"
}
trap cleanup EXIT INT TERM
curl -fsSL -D "$TMP_HDR" -o "$TMP_BIN" "$FLOCKR_URL/api/v1/tools/flockr/download/any"
EXPECTED="$(awk 'tolower($1)=="x-checksum-sha256:" {gsub(/\r/,"",$2); print tolower($2)}' "$TMP_HDR" | tail -n 1)"
if [ -z "$EXPECTED" ]; then
  echo "error: missing X-Checksum-Sha256 header from server" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "$TMP_BIN" | awk '{print tolower($1)}')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL="$(shasum -a 256 "$TMP_BIN" | awk '{print tolower($1)}')"
else
  echo "error: sha256sum or shasum is required" >&2
  exit 1
fi
if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "error: checksum mismatch (expected $EXPECTED, got $ACTUAL)" >&2
  exit 1
fi
chmod 0755 "$TMP_BIN"
mv "$TMP_BIN" "$BIN_DIR/flockr"
echo "Installed flockr to $BIN_DIR/flockr"
echo "Run: flockr bin sync"
`, base)

	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, script)
}
