package api

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	configReposSetting = "FLOCKR_CONFIG_REPOS"
	configLinkDepth    = 4
)

type AgentConfigRepo struct {
	Ref           string `json:"ref"`
	Provider      string `json:"provider"`
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch"`
	Error         string `json:"error,omitempty"`
}

type AgentConfigLink struct {
	Ref  string `json:"ref"`
	Path string `json:"path"`
	Type string `json:"type"`
}

type AgentConfigSection struct {
	ID    string            `json:"id"`
	Title string            `json:"title"`
	Links []AgentConfigLink `json:"links"`
}

type AgentConfigReposResponse struct {
	Body struct {
		Repositories []AgentConfigRepo `json:"repositories"`
	}
}

type AgentConfigResponse struct {
	Body struct {
		Repositories []AgentConfigRepo    `json:"repositories"`
		Sections     []AgentConfigSection `json:"sections"`
	}
}

type configSection struct {
	id, title string
	matches   func(entry RepoTreeEntry, roots map[string]bool) bool
}

func pathEndsWith(p string, suffixes ...string) bool {
	for _, suffix := range suffixes {
		if p == suffix || strings.HasSuffix(p, "/"+suffix) {
			return true
		}
	}
	return false
}

func isServerRepo(roots map[string]bool) bool {
	for _, marker := range []string{"ansible.cfg", "ansible", "terraform", "compose.yaml", "docker-compose.yml", "Caddyfile"} {
		if roots[marker] {
			return true
		}
	}
	return false
}

var configSections = []configSection{
	{"rules", "Rules", func(e RepoTreeEntry, _ map[string]bool) bool {
		return e.Path == "AGENTS.md" || e.Path == "CLAUDE.md" || (e.Type == "dir" && pathEndsWith(e.Path, "rules", "agents/harness"))
	}},
	{"subagents", "Subagents", func(e RepoTreeEntry, _ map[string]bool) bool {
		return e.Type == "dir" && (e.Name == "subagents" || pathEndsWith(e.Path, ".claude/agents"))
	}},
	{"hooks", "Hooks", func(e RepoTreeEntry, _ map[string]bool) bool {
		return (e.Type == "dir" && e.Name == "hooks") || e.Name == "hooks.json" || e.Name == "hooks.jsonc"
	}},
	{"tools", "Scripts and tools", func(e RepoTreeEntry, _ map[string]bool) bool {
		return e.Type == "dir" && (e.Name == "scripts" || e.Name == "tools")
	}},
	{"settings", "Agent settings", func(e RepoTreeEntry, _ map[string]bool) bool {
		if e.Type == "dir" {
			return pathEndsWith(e.Path, "agents/home", ".claude", ".codex", ".pi", ".gemini")
		}
		return slices.Contains([]string{"permissions.jsonc", "mcp.json", "mcp-shared.json", "harnesses.json"}, e.Name)
	}},
	{"herdr", "Herdr", func(e RepoTreeEntry, _ map[string]bool) bool {
		return strings.HasPrefix(strings.ToLower(e.Name), "herdr")
	}},
	{"server", "Server setup", func(e RepoTreeEntry, roots map[string]bool) bool {
		if !isServerRepo(roots) || e.Path != e.Name {
			return false
		}
		if e.Type == "dir" {
			return !strings.HasPrefix(e.Name, ".")
		}
		ext := path.Ext(e.Name)
		return ext == ".yml" || ext == ".yaml" || ext == ".cfg" || ext == ".tf" || e.Name == "Caddyfile"
	}},
}

func configLinks(section configSection, ref string, entries []RepoTreeEntry) []AgentConfigLink {
	roots := map[string]bool{}
	for _, e := range entries {
		if e.Path == e.Name {
			roots[e.Name] = true
		}
	}
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b RepoTreeEntry) int { return strings.Compare(a.Path, b.Path) })
	links := []AgentConfigLink{}
	for _, e := range sorted {
		parts := strings.Split(e.Path, "/")
		if len(parts) > configLinkDepth || slices.Contains(parts, "skills") || slices.Contains(parts, "node_modules") {
			continue
		}
		if !section.matches(e, roots) {
			continue
		}
		if slices.ContainsFunc(links, func(l AgentConfigLink) bool { return strings.HasPrefix(e.Path, l.Path+"/") }) {
			continue
		}
		links = append(links, AgentConfigLink{Ref: ref, Path: e.Path, Type: e.Type})
	}
	return links
}

func (s *Server) configRepoNames() []string {
	return strings.FieldsFunc(s.resolveSecretValue(configReposSetting), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n'
	})
}

func matchesConfigName(name, provider, owner, repo string) bool {
	full := owner + "/" + repo
	return strings.EqualFold(name, full) || strings.EqualFold(name, provider+":"+full)
}

func (s *Server) isConfigRepo(target gitTarget) bool {
	return slices.ContainsFunc(s.configRepoNames(), func(name string) bool {
		return matchesConfigName(name, target.Provider, target.Owner, target.Repo)
	})
}

func (s *Server) configRepos(ctx context.Context) ([]AgentConfigRepo, error) {
	out := []AgentConfigRepo{}
	names := s.configRepoNames()
	store := s.getGitStore()
	if len(names) == 0 {
		return out, nil
	}
	if store == nil {
		return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
	}
	all, err := store.ListRepositories(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError(err.Error())
	}
	for _, name := range names {
		i := slices.IndexFunc(all, func(r sqlcgen.GitRepository) bool {
			return matchesConfigName(name, r.Provider, r.Owner, r.Name)
		})
		if i < 0 {
			continue
		}
		r := all[i]
		if slices.ContainsFunc(out, func(c AgentConfigRepo) bool { return c.Ref == r.Ref }) {
			continue
		}
		out = append(out, AgentConfigRepo{Ref: r.Ref, Provider: r.Provider, Owner: r.Owner, Name: r.Name, DefaultBranch: r.DefaultBranch})
	}
	return out, nil
}

func (s *Server) registerAgentConfig(api huma.API) {
	huma.Get(api, "/api/v1/agent-config/repos", func(ctx context.Context, _ *struct{}) (*AgentConfigReposResponse, error) {
		repos, err := s.configRepos(ctx)
		if err != nil {
			return nil, err
		}
		out := &AgentConfigReposResponse{}
		out.Body.Repositories = repos
		return out, nil
	})

	huma.Get(api, "/api/v1/agent-config", func(ctx context.Context, _ *struct{}) (*AgentConfigResponse, error) {
		repos, err := s.configRepos(ctx)
		if err != nil {
			return nil, err
		}
		trees := make([]chan []RepoTreeEntry, len(repos))
		for i := range repos {
			trees[i] = make(chan []RepoTreeEntry, 1)
			go func() {
				entries, err := s.readRepoTree(ctx, repos[i].Owner, repos[i].Name, repos[i].DefaultBranch, "")
				if err != nil {
					repos[i].Error = "Could not read this repository"
				}
				trees[i] <- entries
			}()
		}
		entries := make([][]RepoTreeEntry, len(repos))
		for i := range trees {
			entries[i] = <-trees[i]
		}
		out := &AgentConfigResponse{}
		out.Body.Repositories = repos
		out.Body.Sections = []AgentConfigSection{}
		for _, section := range configSections {
			result := AgentConfigSection{ID: section.id, Title: section.title, Links: []AgentConfigLink{}}
			for i, repo := range repos {
				result.Links = append(result.Links, configLinks(section, repo.Ref, entries[i])...)
			}
			out.Body.Sections = append(out.Body.Sections, result)
		}
		return out, nil
	})
}
