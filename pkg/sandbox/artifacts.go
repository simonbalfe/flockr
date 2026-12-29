package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const defaultCloudflareAPIBaseURL = "https://api.cloudflare.com/client/v4"

type ArtifactsNamespace struct {
	Namespace string `json:"namespace"`
	RepoCount int    `json:"repo_count"`
}

type ArtifactsRepo struct {
	Name          string `json:"name"`
	Namespace     string `json:"namespace,omitempty"`
	DefaultBranch string `json:"default_branch"`
	ReadOnly      bool   `json:"read_only"`
	Remote        string `json:"remote,omitempty"`
}

type ArtifactsToken struct {
	ID        string `json:"id"`
	Plaintext string `json:"plaintext"`
	Scope     string `json:"scope"`
	ExpiresAt string `json:"expires_at"`
}

type ArtifactsClient struct {
	AccountID  string
	APIToken   string
	APIKey     string
	Email      string
	BaseURL    string
	HTTPClient *http.Client
}

type artifactsAPIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type artifactsCursorInfo struct {
	Cursor  string `json:"cursor"`
	PerPage int    `json:"per_page"`
	Count   int    `json:"count"`
}

type artifactsEnvelope[T any] struct {
	Result     T                    `json:"result"`
	Success    bool                 `json:"success"`
	Errors     []artifactsAPIError  `json:"errors"`
	ResultInfo *artifactsCursorInfo `json:"result_info,omitempty"`
}

func NewArtifacts(accountID string) *ArtifactsClient {
	if strings.TrimSpace(accountID) == "" {
		accountID = strings.TrimSpace(os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	}
	if accountID == "" {
		accountID = strings.TrimSpace(os.Getenv("R2_ACCOUNT_ID"))
	}
	return &ArtifactsClient{
		AccountID:  accountID,
		APIToken:   strings.TrimSpace(os.Getenv("CLOUDFLARE_API_TOKEN")),
		APIKey:     strings.TrimSpace(os.Getenv("CLOUDFLARE_API_KEY")),
		Email:      strings.TrimSpace(os.Getenv("CLOUDFLARE_EMAIL")),
		BaseURL:    defaultCloudflareAPIBaseURL,
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
	}
}

func (a *ArtifactsClient) RemoteURL(namespace, repo string) string {
	return fmt.Sprintf("https://%s.artifacts.cloudflare.net/git/%s/%s.git", a.AccountID, namespace, repo)
}

func (a *ArtifactsClient) baseURL() string {
	if strings.TrimSpace(a.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(a.BaseURL), "/")
	}
	return defaultCloudflareAPIBaseURL
}

func (a *ArtifactsClient) httpClient() *http.Client {
	if a.HTTPClient != nil {
		return a.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (a *ArtifactsClient) doJSON(ctx context.Context, method, path string, reqBody any) ([]byte, error) {
	if strings.TrimSpace(a.AccountID) == "" {
		return nil, fmt.Errorf("CLOUDFLARE_ACCOUNT_ID (or R2_ACCOUNT_ID) is required for Cloudflare Artifacts")
	}
	tok := strings.TrimSpace(a.APIToken)
	key := strings.TrimSpace(a.APIKey)
	email := strings.TrimSpace(a.Email)
	if tok == "" && (key == "" || email == "") {
		return nil, fmt.Errorf("CLOUDFLARE_API_TOKEN (or CLOUDFLARE_EMAIL and CLOUDFLARE_API_KEY) is required for Cloudflare Artifacts")
	}

	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}

	endpoint := fmt.Sprintf("%s/accounts/%s/artifacts%s", a.baseURL(), url.PathEscape(strings.TrimSpace(a.AccountID)), path)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else {
		req.Header.Set("X-Auth-Email", email)
		req.Header.Set("X-Auth-Key", key)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		var errEnv artifactsEnvelope[any]
		if json.Unmarshal(raw, &errEnv) == nil && len(errEnv.Errors) > 0 {
			return nil, fmt.Errorf("cloudflare artifacts %s %s: status %d: %s (code %d)", method, path, resp.StatusCode, errEnv.Errors[0].Message, errEnv.Errors[0].Code)
		}
		return nil, fmt.Errorf("cloudflare artifacts %s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func decodeEnvelope[T any](raw []byte) (artifactsEnvelope[T], error) {
	var env artifactsEnvelope[T]
	if err := json.Unmarshal(raw, &env); err != nil {
		return env, err
	}
	if !env.Success {
		if len(env.Errors) > 0 {
			return env, fmt.Errorf("cloudflare artifacts error %d: %s", env.Errors[0].Code, env.Errors[0].Message)
		}
		return env, fmt.Errorf("cloudflare artifacts request failed")
	}
	return env, nil
}

func (a *ArtifactsClient) ListNamespaces(ctx context.Context) ([]ArtifactsNamespace, error) {
	var all []ArtifactsNamespace
	cursor := ""
	for {
		q := url.Values{}
		q.Set("limit", "200")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		raw, err := a.doJSON(ctx, http.MethodGet, "/namespaces?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		env, err := decodeEnvelope[[]ArtifactsNamespace](raw)
		if err != nil {
			return nil, fmt.Errorf("parse artifacts namespaces: %w", err)
		}
		all = append(all, env.Result...)
		if env.ResultInfo == nil || env.ResultInfo.Cursor == "" || len(env.Result) == 0 {
			break
		}
		cursor = env.ResultInfo.Cursor
	}
	return all, nil
}

func (a *ArtifactsClient) ListRepos(ctx context.Context, namespace string) ([]ArtifactsRepo, error) {
	ns := strings.TrimSpace(namespace)
	if ns == "" {
		return nil, fmt.Errorf("namespace is required")
	}
	var all []ArtifactsRepo
	cursor := ""
	for {
		q := url.Values{}
		q.Set("limit", "200")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		path := fmt.Sprintf("/namespaces/%s/repos?%s", url.PathEscape(ns), q.Encode())
		raw, err := a.doJSON(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		env, err := decodeEnvelope[[]ArtifactsRepo](raw)
		if err != nil {
			return nil, fmt.Errorf("parse artifacts repos: %w", err)
		}
		for i := range env.Result {
			env.Result[i].Namespace = ns
			if env.Result[i].Remote == "" {
				env.Result[i].Remote = a.RemoteURL(ns, env.Result[i].Name)
			}
		}
		all = append(all, env.Result...)
		if env.ResultInfo == nil || env.ResultInfo.Cursor == "" || len(env.Result) == 0 {
			break
		}
		cursor = env.ResultInfo.Cursor
	}
	return all, nil
}

func (a *ArtifactsClient) CreateRepo(ctx context.Context, namespace, repo string) (ArtifactsRepo, error) {
	ns := strings.TrimSpace(namespace)
	name := strings.TrimSpace(repo)
	if ns == "" || name == "" {
		return ArtifactsRepo{}, fmt.Errorf("namespace and repo are required")
	}
	path := fmt.Sprintf("/namespaces/%s/repos", url.PathEscape(ns))
	raw, err := a.doJSON(ctx, http.MethodPost, path, map[string]any{"name": name})
	if err != nil {
		return ArtifactsRepo{}, err
	}
	env, err := decodeEnvelope[ArtifactsRepo](raw)
	if err != nil {
		return ArtifactsRepo{}, fmt.Errorf("parse created artifacts repo: %w", err)
	}
	out := env.Result
	out.Namespace = ns
	if out.Remote == "" {
		out.Remote = a.RemoteURL(ns, name)
	}
	return out, nil
}

func (a *ArtifactsClient) IssueToken(ctx context.Context, namespace, repo, scope string, ttlSec int) (ArtifactsToken, error) {
	ns := strings.TrimSpace(namespace)
	name := strings.TrimSpace(repo)
	if ns == "" || name == "" {
		return ArtifactsToken{}, fmt.Errorf("namespace and repo are required")
	}
	if scope != "read" && scope != "write" {
		scope = "write"
	}
	if ttlSec <= 0 {
		ttlSec = 1800
	}
	if ttlSec < 60 {
		ttlSec = 60
	}
	if ttlSec > 31536000 {
		ttlSec = 31536000
	}
	path := fmt.Sprintf("/namespaces/%s/tokens", url.PathEscape(ns))
	raw, err := a.doJSON(ctx, http.MethodPost, path, map[string]any{
		"repo":  name,
		"scope": scope,
		"ttl":   ttlSec,
	})
	if err != nil {
		return ArtifactsToken{}, err
	}
	env, err := decodeEnvelope[ArtifactsToken](raw)
	if err != nil {
		return ArtifactsToken{}, fmt.Errorf("parse artifacts token: %w", err)
	}
	if env.Result.Plaintext == "" {
		return ArtifactsToken{}, fmt.Errorf("artifacts token response missing plaintext token")
	}
	return env.Result, nil
}

func ParseArtifactsRef(ref string) (namespace, repo string, ok bool) {
	trimmed := strings.TrimSpace(ref)
	trimmed = strings.TrimPrefix(trimmed, "artifacts:")
	trimmed = strings.TrimPrefix(trimmed, "cf:")
	if strings.Contains(trimmed, "://") {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git"), true
}
