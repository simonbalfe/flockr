package secrets

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

type Status struct {
	Names    []string   `json:"names"`
	Count    int        `json:"count"`
	Source   string     `json:"source"`
	SyncedAt *time.Time `json:"synced_at,omitempty"`
}

type Store struct {
	mu       sync.RWMutex
	values   map[string]string
	source   string
	syncedAt *time.Time
}

func NewStore() *Store {
	return &Store{
		values: make(map[string]string),
		source: "uninitialized",
	}
}

func mergeEnvFallbacks(vals map[string]string) {
	for _, envKey := range []string{
		"GH_TOKEN",
		"GITHUB_TOKEN",
		"OPENROUTER_API_KEY",
		"SBX_API_KEY",
		"SLACK_BOT_TOKEN",
		"CLOUDFLARE_ACCOUNT_ID",
		"CODEMODE_FLOCKR_ACCESS_ID",
		"CODEMODE_FLOCKR_ACCESS_SECRET",
		"CODEMODE_CLAUDE_ACCESS_ID",
		"CODEMODE_CLAUDE_ACCESS_SECRET",
	} {
		if ev := strings.TrimSpace(os.Getenv(envKey)); ev != "" {
			if _, exists := vals[envKey]; !exists {
				vals[envKey] = ev
			}
		}
	}
	for _, entry := range os.Environ() {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		k := entry[:idx]
		if !strings.HasPrefix(k, "CODEMODE_") {
			continue
		}
		if ev := strings.TrimSpace(entry[idx+1:]); ev != "" {
			if _, exists := vals[k]; !exists {
				vals[k] = ev
			}
		}
	}
}

func (s *Store) Sync(ctx context.Context) (Status, error) {
	if tok := strings.TrimSpace(os.Getenv("INFISICAL_TOKEN")); tok != "" {
		if pid := strings.TrimSpace(os.Getenv("INFISICAL_PROJECT_ID")); pid != "" {
			envName := envOr("INFISICAL_ENV", "prod")
			baseURL := envOr("INFISICAL_BASE_URL", "https://app.infisical.com")
			vals, err := fetchInfisicalAPI(ctx, tok, pid, envName, baseURL, "/")
			if err != nil {
				return s.Status(), err
			}
			if gwVals, gwErr := fetchInfisicalAPI(ctx, tok, pid, envName, baseURL, "/gateway"); gwErr == nil {
				for k, v := range gwVals {
					if _, exists := vals[k]; !exists {
						vals[k] = v
					}
				}
			}
			mergeEnvFallbacks(vals)
			s.replace(vals, "infisical-api")
			return s.Status(), nil
		}
	}
	vals, err := fetchSecCLI(ctx)
	if err != nil {
		vals = make(map[string]string)
	}
	for k, v := range fetchGHAccounts(ctx) {
		vals[k] = v
	}
	mergeEnvFallbacks(vals)
	if len(vals) == 0 && err != nil {
		return s.Status(), err
	}
	s.replace(vals, "infisical+gh")
	return s.Status(), nil
}

func (s *Store) replace(vals map[string]string, source string) {
	now := time.Now().UTC()
	s.mu.Lock()
	s.values = vals
	s.source = source
	s.syncedAt = &now
	s.mu.Unlock()
}

func (s *Store) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.values))
	for k := range s.values {
		names = append(names, k)
	}
	sort.Strings(names)
	return Status{
		Names:    names,
		Count:    len(names),
		Source:   s.source,
		SyncedAt: s.syncedAt,
	}
}

func (s *Store) Resolve(name string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.values[strings.TrimSpace(name)]
	return v, ok
}

func fetchSecCLI(ctx context.Context) (map[string]string, error) {
	bin := envOr("SEC_BIN", "sec")
	cmd := exec.CommandContext(ctx, bin, "env")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("sec env failed: %w", err)
	}
	out := make(map[string]string)
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimPrefix(line, "export ")
		idx := strings.Index(line, "=")
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if len(v) >= 2 && ((v[0] == '\'' && v[len(v)-1] == '\'') || (v[0] == '"' && v[len(v)-1] == '"')) {
			v = v[1 : len(v)-1]
		}
		if k != "" {
			out[k] = v
		}
	}
	return out, nil
}

func fetchInfisicalAPI(ctx context.Context, token, projectID, env, baseURL, secretPath string) (map[string]string, error) {
	if secretPath == "" {
		secretPath = "/"
	}
	endpoint := fmt.Sprintf("%s/api/v3/secrets/raw?workspaceId=%s&environment=%s&secretPath=%s",
		strings.TrimRight(baseURL, "/"),
		url.QueryEscape(projectID),
		url.QueryEscape(env),
		url.QueryEscape(secretPath),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("infisical api returned %d", resp.StatusCode)
	}
	var payload struct {
		Secrets []struct {
			SecretKey   string `json:"secretKey"`
			SecretValue string `json:"secretValue"`
		} `json:"secrets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(payload.Secrets))
	for _, item := range payload.Secrets {
		if item.SecretKey != "" {
			out[item.SecretKey] = item.SecretValue
		}
	}
	return out, nil
}

func fetchGHAccounts(ctx context.Context) map[string]string {
	out := make(map[string]string)
	cmd := exec.CommandContext(ctx, "gh", "auth", "status")
	raw, _ := cmd.CombinedOutput()
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		const marker = "Logged in to github.com account "
		idx := strings.Index(line, marker)
		if idx < 0 {
			continue
		}
		rest := line[idx+len(marker):]
		user := strings.Fields(rest)[0]
		if user == "" {
			continue
		}
		tcmd := exec.CommandContext(ctx, "gh", "auth", "token", "--user", user)
		tokBytes, err := tcmd.Output()
		if err != nil {
			continue
		}
		if tok := strings.TrimSpace(string(tokBytes)); tok != "" {
			out["gh:"+user] = tok
		}
	}
	return out
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
