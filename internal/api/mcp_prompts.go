package api

import (
	"context"
	"encoding/json"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	mcpPromptArgument       = "input"
	mcpMaxInstructionsBytes = 4096

	mcpIntro          = "Flockr's shared skills and connectors."
	mcpForkSentence   = "Skills here cannot be edited. To change one, run `flockr skills fork <name>` in the project and edit the fork; never copy a skill by hand."
	mcpSearchSentence = "When a task may fit a skill that is not listed here, search before you start: call this server's docs tool with query set to the task in plain words, then open the skill:// address it returns by passing it as path."
)

var (
	mcpInstructionDescriptionLimits = []int{mcpIndexDescription, 200, 160, 120, 90, 60, 40, 0}
	mcpGroupDescriptionLimits       = []int{mcpIndexDescription, 120, 80, 40, 0}
)

func (c mcpSkillCatalog) prompted(filter mcpSkillFilter) []mcpSkill {
	var out []mcpSkill
	seen := map[string]bool{}
	for _, sk := range c.skills {
		if sk.native && !sk.hidden && !seen[sk.name] && filter.lists(sk) {
			seen[sk.name] = true
			out = append(out, sk)
		}
	}
	return out
}

func (c mcpSkillCatalog) prompts(filter mcpSkillFilter) []map[string]any {
	out := []map[string]any{}
	for _, sk := range c.prompted(filter) {
		out = append(out, map[string]any{
			"name":        sk.name,
			"description": sk.description,
			"arguments": []map[string]any{{
				"name":        mcpPromptArgument,
				"description": "What you want the skill to do",
				"required":    false,
			}},
		})
	}
	return out
}

func (c mcpSkillCatalog) prompt(filter mcpSkillFilter, params json.RawMessage) (map[string]any, error) {
	var in struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, mcpInvalidParams(err.Error())
	}
	for _, sk := range c.prompted(filter) {
		if sk.name != in.Name {
			continue
		}
		body := c.files[sk.URI]
		if m := reFrontmatter.FindStringIndex(body); m != nil {
			body = body[m[1]:]
		}
		text := strings.TrimSpace(body) + "\n\n---\n"
		if typed := strings.TrimSpace(in.Arguments[mcpPromptArgument]); typed != "" {
			text += "The user typed: " + typed + "\nIf the command that opened this skill shows more text than that, use all of it.\n"
		}
		text += "This skill's side files sit under " + strings.TrimSuffix(sk.URI, "SKILL.md") + " . Open one as a resource on this server, or pass its address to the docs tool as path."
		return map[string]any{
			"description": sk.description,
			"messages":    []map[string]any{{"role": "user", "content": map[string]any{"type": "text", "text": text}}},
		}, nil
	}
	return nil, mcpInvalidParams("Unknown prompt: " + in.Name)
}

func (s *Server) mcpInstructionsFor(ctx context.Context, query url.Values) string {
	filter := parseMCPSkillFilter(query)
	cat, err := s.mcpSkillCatalog(ctx, filter)
	if err != nil {
		cat = mcpSkillCatalog{}
	}
	return cat.instructions(filter)
}

func (c mcpSkillCatalog) instructions(filter mcpSkillFilter) string {
	var skills []mcpSkill
	listed, offered := map[string]bool{}, map[string]bool{}
	for _, sk := range c.skills {
		if !sk.native || sk.userOnly || filter.exclude[strings.ToLower(sk.name)] {
			continue
		}
		offered[sk.group] = true
		if len(filter.groups) > 0 && filter.lists(sk) {
			skills = append(skills, sk)
			listed[sk.group] = true
		}
	}
	var others, all []sqlcgen.CoreSkillGroup
	for _, g := range c.groups {
		if offered[g.ID] {
			all = append(all, g)
			if !listed[g.ID] {
				others = append(others, g)
			}
		}
	}
	const head = mcpIntro + "\n\nSkills for this project. When a task fits one, open it before you start, even if not asked to."
	compose := func(skillLines []string, groups []sqlcgen.CoreSkillGroup, groupLimit int) string {
		text := mcpIntro
		if len(skills) > 0 {
			text = head + strings.Join(skillLines, "")
		}
		if len(groups) > 0 {
			text += "\n\nSkill groups to search:" + strings.Join(mcpGroupLines(groups, groupLimit), "")
		}
		return text + "\n\n" + mcpDecisionSentence + "\n\n" + mcpForkSentence + "\n\n" + mcpSearchSentence
	}
	for _, limit := range mcpInstructionDescriptionLimits {
		if text := compose(mcpSkillLines(skills, limit), others, mcpIndexDescription); len(text) <= mcpMaxInstructionsBytes {
			return text
		}
	}
	names := mcpSkillLines(skills, 0)
	for _, limit := range mcpGroupDescriptionLimits {
		if text := compose(names, others, limit); len(text) <= mcpMaxInstructionsBytes {
			return text
		}
	}
	for _, limit := range mcpGroupDescriptionLimits {
		room := mcpMaxInstructionsBytes - len(compose(nil, all, limit))
		if room < 0 && limit > 0 {
			continue
		}
		fit := 0
		for fit < len(names) && len(names[fit]) <= room {
			room -= len(names[fit])
			fit++
		}
		return compose(names[:fit], all, limit)
	}
	return compose(nil, all, 0)
}

func mcpGroupLines(groups []sqlcgen.CoreSkillGroup, limit int) []string {
	lines := make([]string, 0, len(groups))
	for _, g := range groups {
		name := g.Name
		if _, after, ok := strings.Cut(name, ": "); ok {
			name = after
		}
		line := "\n- " + name
		if about := mcpSnippet(strings.Join(strings.Fields(g.Description), " "), limit); about != "" {
			line += ": " + about
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return lines
}

func mcpSnippet(text string, limit int) string {
	runes := []rune(text)
	if limit <= 0 {
		return ""
	}
	if len(runes) <= limit {
		return text
	}
	return strings.TrimSpace(string(runes[:limit-3])) + "..."
}

func mcpSkillLines(skills []mcpSkill, limit int) []string {
	lines := make([]string, 0, len(skills))
	folder := ""
	for _, sk := range skills {
		line := ""
		if at := path.Dir(strings.TrimPrefix(path.Dir(sk.URI), "skill:/")); at != folder {
			folder = at
			line = "\n\nOpen at skill://" + strings.TrimPrefix(strings.TrimSuffix(at, "/")+"/<name>/SKILL.md", "/") + " :"
		}
		line += "\n" + sk.name
		if about := mcpSnippet(sk.description, limit); about != "" {
			line += ": " + about
		}
		lines = append(lines, line)
	}
	return lines
}
