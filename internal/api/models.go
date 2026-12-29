package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/simonbalfe/flockr/internal/llm"
)

type ModelOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type modelCacheEntry struct {
	models  []ModelOption
	expires time.Time
}

var (
	modelCacheMu sync.Mutex
	modelCache   = make(map[string]modelCacheEntry)
)

func clearCodexModelCache() {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	delete(modelCache, "openai-codex")
	delete(modelCache, "codex")
}

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	provider := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("provider")))
	if provider == "" {
		provider = "google-ai-ultra"
	}

	modelCacheMu.Lock()
	if entry, ok := modelCache[provider]; ok && time.Now().Before(entry.expires) {
		modelCacheMu.Unlock()
		writeJSON(w, http.StatusOK, entry.models)
		return
	}
	modelCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	var models []ModelOption
	switch provider {
	case "google-ai-ultra":
		models = fetchGoogleUltraModels(ctx)
	case "openai-codex", "codex":
		models = s.fetchCodexModels(ctx)
	case "pi-acp", "pi":
		models = fetchPiModels(ctx)
	case "openrouter":
		models = fetchOpenRouterModels(ctx)
	case "anthropic":
		models = claudeModels("anthropic/")
	case "anthropic-direct":
		models = claudeModels("anthropic-direct/")
	case "github-copilot":
		models = fetchCopilotModels(ctx)
	case "gemini":
		key := s.resolveProviderKey(ctx, "gemini", "GEMINI_API_KEY")
		models = fetchGeminiModels(ctx, key)
	case "openai":
		key := s.resolveProviderKey(ctx, "openai", "OPENAI_API_KEY")
		models = fetchOpenAIModels(ctx, key)
	default:
		models = fetchPiProviderModels(ctx, []string{provider})
	}

	if models == nil {
		models = []ModelOption{}
	}
	if len(models) > 0 {
		modelCacheMu.Lock()
		modelCache[provider] = modelCacheEntry{models: models, expires: time.Now().Add(10 * time.Minute)}
		modelCacheMu.Unlock()
	}
	writeJSON(w, http.StatusOK, models)
}

func runPiListModels(ctx context.Context) []struct {
	Provider string
	Model    string
} {
	bin := strings.TrimSpace(os.Getenv("PI_BIN"))
	if bin == "" {
		bin = "pi"
	}
	out, err := exec.CommandContext(ctx, bin, "--list-models").Output()
	if err != nil {
		return nil
	}
	var rows []struct {
		Provider string
		Model    string
	}
	for i, line := range strings.Split(string(out), "\n") {
		if i == 0 {
			continue
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		rows = append(rows, struct {
			Provider string
			Model    string
		}{
			Provider: strings.TrimSpace(fields[0]),
			Model:    strings.TrimSpace(fields[1]),
		})
	}
	return rows
}

func fetchPiProviderModels(ctx context.Context, providers []string) []ModelOption {
	allowed := make(map[string]bool, len(providers))
	for _, p := range providers {
		allowed[strings.ToLower(strings.TrimSpace(p))] = true
	}
	rows := runPiListModels(ctx)
	var models []ModelOption
	seen := make(map[string]bool)
	for _, row := range rows {
		if len(allowed) > 0 && !allowed[strings.ToLower(row.Provider)] {
			continue
		}
		id := row.Provider + "/" + row.Model
		if seen[id] {
			continue
		}
		seen[id] = true
		name := row.Model
		if len(allowed) == 0 {
			name = id
		}
		models = append(models, ModelOption{ID: id, Name: name})
	}
	return models
}

func fetchGoogleUltraModels(ctx context.Context) []ModelOption {
	models := fetchPiProviderModels(ctx, []string{"google-ai-ultra"})
	if len(models) > 0 {
		return models
	}
	return []ModelOption{
		{ID: "google-ai-ultra/gemini-4-neon", Name: "gemini-4-neon"},
		{ID: "google-ai-ultra/gemini-4-carbon", Name: "gemini-4-carbon"},
		{ID: "google-ai-ultra/gemini-4-hydrogen", Name: "gemini-4-hydrogen"},
		{ID: "google-ai-ultra/gemini-helium", Name: "gemini-helium"},
		{ID: "google-ai-ultra/gemini-3.5-flash-lite", Name: "gemini-3.5-flash-lite"},
	}
}

func claudeModels(prefix string) []ModelOption {
	out := make([]ModelOption, 0, len(llm.ClaudeModels))
	for _, id := range llm.ClaudeModels {
		out = append(out, ModelOption{ID: prefix + id, Name: id})
	}
	return out
}

func fetchCopilotModels(ctx context.Context) []ModelOption {
	models := fetchPiProviderModels(ctx, []string{"github-copilot"})
	if len(models) > 0 {
		return models
	}
	return []ModelOption{
		{ID: "github-copilot/claude-sonnet-4", Name: "claude-sonnet-4"},
		{ID: "github-copilot/gpt-4.1", Name: "gpt-4.1"},
		{ID: "github-copilot/o4-mini", Name: "o4-mini"},
	}
}

func fetchOpenRouterModels(ctx context.Context) []ModelOption {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://openrouter.ai/api/v1/models", nil)
	if err != nil {
		return fallbackOpenRouter()
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		return fallbackOpenRouter()
	}
	defer resp.Body.Close()
	var parsed struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed.Data) == 0 {
		return fallbackOpenRouter()
	}
	out := make([]ModelOption, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, ModelOption{ID: m.ID, Name: name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func fetchGeminiModels(ctx context.Context, apiKey string) []ModelOption {
	if apiKey == "" {
		return fallbackGemini()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/models?pageSize=200", nil)
	if err != nil {
		return fallbackGemini()
	}
	req.Header.Set("x-goog-api-key", apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		return fallbackGemini()
	}
	defer resp.Body.Close()
	var parsed struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed.Models) == 0 {
		return fallbackGemini()
	}
	var out []ModelOption
	for _, m := range parsed.Models {
		supportsChat := false
		for _, meth := range m.SupportedGenerationMethods {
			if meth == "generateContent" {
				supportsChat = true
				break
			}
		}
		if !supportsChat {
			continue
		}
		id := strings.TrimPrefix(m.Name, "models/")
		name := m.DisplayName
		if name == "" {
			name = id
		}
		out = append(out, ModelOption{ID: id, Name: name})
	}
	if len(out) == 0 {
		return fallbackGemini()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func fetchOpenAIModels(ctx context.Context, apiKey string) []ModelOption {
	fallback := []ModelOption{
		{ID: "gpt-4.1", Name: "GPT-4.1"},
		{ID: "gpt-4.1-mini", Name: "GPT-4.1 Mini"},
		{ID: "gpt-4.1-nano", Name: "GPT-4.1 Nano"},
		{ID: "o4-mini", Name: "o4-mini"},
		{ID: "o3", Name: "o3"},
		{ID: "gpt-4o", Name: "GPT-4o"},
	}
	if apiKey == "" {
		return fallback
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.openai.com/v1/models", nil)
	if err != nil {
		return fallback
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode >= 300 {
		return fallback
	}
	defer resp.Body.Close()
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed.Data) == 0 {
		return fallback
	}
	var out []ModelOption
	for _, m := range parsed.Data {
		if strings.HasPrefix(m.ID, "gpt-") || strings.HasPrefix(m.ID, "o1") || strings.HasPrefix(m.ID, "o3") || strings.HasPrefix(m.ID, "o4") {
			out = append(out, ModelOption{ID: m.ID, Name: m.ID})
		}
	}
	if len(out) == 0 {
		return fallback
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func defaultCodexModels() []ModelOption {
	return []ModelOption{
		{ID: llm.DefaultModel, Name: strings.TrimPrefix(llm.DefaultModel, "openai-codex/")},
		{ID: "openai-codex/gpt-5.6-sol", Name: "gpt-5.6-sol"},
		{ID: "openai-codex/gpt-5.6-terra", Name: "gpt-5.6-terra"},
		{ID: "openai-codex/gpt-5.6-luna", Name: "gpt-5.6-luna"},
		{ID: "openai-codex/gpt-5.5", Name: "gpt-5.5"},
		{ID: "openai-codex/gpt-5.4", Name: "gpt-5.4"},
		{ID: "openai-codex/gpt-5.4-mini", Name: "gpt-5.4-mini"},
		{ID: "openai-codex/gpt-5.3-codex", Name: "gpt-5.3-codex"},
		{ID: "openai-codex/gpt-5.2-codex", Name: "gpt-5.2-codex"},
	}
}

func (s *Server) fetchCodexModels(ctx context.Context) []ModelOption {
	live, err := s.codexClient().ListModels(ctx)
	if err != nil || len(live) == 0 {
		return defaultCodexModels()
	}
	out := make([]ModelOption, 0, len(live))
	for _, model := range live {
		name := model.DisplayName
		if name == "" {
			name = model.Slug
		}
		out = append(out, ModelOption{ID: "openai-codex/" + model.Slug, Name: name})
	}
	return out
}

func fetchPiModels(ctx context.Context) []ModelOption {
	fallback := append([]ModelOption{
		{ID: "google-ai-ultra/gemini-4-neon", Name: "google-ai-ultra/gemini-4-neon"},
		{ID: "google-ai-ultra/gemini-4-carbon", Name: "google-ai-ultra/gemini-4-carbon"},
		{ID: "google-ai-ultra/gemini-4-hydrogen", Name: "google-ai-ultra/gemini-4-hydrogen"},
		{ID: "google-ai-ultra/gemini-helium", Name: "google-ai-ultra/gemini-helium"},
		{ID: "google-ai-ultra/gemini-3.5-flash-lite", Name: "google-ai-ultra/gemini-3.5-flash-lite"},
	}, defaultCodexModels()...)
	models := fetchPiProviderModels(ctx, nil)
	seen := make(map[string]bool, len(models)+8)
	for _, m := range models {
		seen[m.ID] = true
	}
	for _, cm := range defaultCodexModels() {
		if !seen[cm.ID] {
			seen[cm.ID] = true
			models = append(models, ModelOption{ID: cm.ID, Name: cm.ID})
		}
	}
	if len(models) == 0 {
		return fallback
	}
	return models
}

func fallbackOpenRouter() []ModelOption {
	return []ModelOption{
		{ID: "anthropic/claude-sonnet-4", Name: "Claude Sonnet 4"},
		{ID: "openai/gpt-4.1", Name: "GPT-4.1"},
		{ID: "google/gemini-2.5-pro", Name: "Gemini 2.5 Pro"},
		{ID: "x-ai/grok-3", Name: "Grok 3"},
		{ID: "deepseek/deepseek-r1", Name: "DeepSeek R1"},
	}
}

func fallbackGemini() []ModelOption {
	return []ModelOption{
		{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash"},
		{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro"},
		{ID: "gemini-2.0-flash", Name: "Gemini 2.0 Flash"},
	}
}
