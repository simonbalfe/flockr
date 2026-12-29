package api

import (
	"context"
	"encoding/json"
	"net/url"
	"path"
	"strings"
)

const (
	mcpPromptArgument       = "input"
	mcpMaxInstructionsBytes = 4096
)

var mcpInstructionDescriptionLimits = []int{mcpIndexDescription, 200, 160, 120, 90, 60, 40, 0}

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
	if len(filter.groups) == 0 {
		return mcpInstructions
	}
	cat, err := s.mcpSkillCatalog(ctx, filter)
	if err != nil {
		return mcpInstructions
	}
	return cat.instructions(filter)
}

func (c mcpSkillCatalog) instructions(filter mcpSkillFilter) string {
	var skills []mcpSkill
	for _, sk := range c.skills {
		if sk.native && !sk.userOnly && filter.lists(sk) {
			skills = append(skills, sk)
		}
	}
	if len(skills) == 0 {
		return mcpInstructions
	}
	const head = mcpInstructions + "\n\nSkills for this project. When a task fits one, open it before you start, even if not asked to."
	for _, limit := range mcpInstructionDescriptionLimits {
		text := head + strings.Join(mcpSkillLines(skills, limit), "")
		if len(text) <= mcpMaxInstructionsBytes {
			return text
		}
	}
	more := "\nMore in " + mcpSkillIndexURI
	text := head
	for _, line := range mcpSkillLines(skills, 0) {
		if len(text)+len(line)+len(more) > mcpMaxInstructionsBytes {
			break
		}
		text += line
	}
	return text + more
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
		if runes := []rune(sk.description); limit > 0 && len(runes) <= limit {
			line += ": " + sk.description
		} else if limit > 0 {
			line += ": " + strings.TrimSpace(string(runes[:limit-3])) + "..."
		}
		lines = append(lines, line)
	}
	return lines
}
