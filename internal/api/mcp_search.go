package api

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const mcpMaxSkillHits = 5

type mcpSkillHit struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Address     string `json:"address"`
}

func (c mcpSkillCatalog) named(name string) (mcpSkill, bool) {
	for _, sk := range c.skills {
		if strings.EqualFold(sk.name, name) {
			return sk, true
		}
	}
	return mcpSkill{}, false
}

func (s *Server) mcpSearchSkills(ctx context.Context, cat mcpSkillCatalog, filter mcpSkillFilter, query string, limit int) ([]mcpSkillHit, error) {
	if limit <= 0 || limit > mcpMaxSkillHits {
		limit = mcpMaxSkillHits
	}
	groupText := map[string]string{}
	for _, g := range cat.groups {
		groupText[g.ID] = g.Name + " " + g.Description
	}
	byURI := map[string]mcpSkill{}
	candidates := []map[string]string{}
	for _, sk := range cat.skills {
		if sk.userOnly || filter.exclude[strings.ToLower(sk.name)] {
			continue
		}
		byURI[sk.URI] = sk
		description, ok := sk.Frontmatter["description"].(string)
		if !ok {
			description = sk.description
		}
		candidates = append(candidates, map[string]string{"uri": sk.URI, "name": sk.name, "description": description, "group": groupText[sk.group]})
	}
	raw, err := json.Marshal(candidates)
	if err != nil {
		return nil, err
	}
	uris, err := s.PG.SearchSkills(ctx, sqlcgen.SearchSkillsParams{Skills: raw, Query: query, MaxResults: int32(limit)})
	if err != nil {
		return nil, err
	}
	hits := []mcpSkillHit{}
	for _, uri := range uris {
		sk := byURI[uri]
		hits = append(hits, mcpSkillHit{Name: sk.name, Description: strings.Join(strings.Fields(sk.description), " "), Address: uri})
	}
	return hits, nil
}
