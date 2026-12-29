package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"gopkg.in/yaml.v3"
)

const (
	mcpSkillsExtension  = "io.modelcontextprotocol/skills"
	mcpSkillGroupKey    = "io.modelcontextprotocol.skills/group"
	mcpSkillIndexName   = "all-skills"
	mcpSkillIndexURI    = "skill://" + mcpSkillIndexName + "/SKILL.md"
	mcpMaxListedSkills  = 100
	mcpMaxSkillFiles    = 512
	mcpIndexDescription = 240
	mcpMaxSkillBytes    = 16 << 20
	mcpSkillsTTLMs      = 5000
	mcpSkillsWatchEvery = 5 * time.Second
	mcpInstructions     = "Flockr's shared skills and connectors. When a task may have a skill, open " + mcpSkillIndexURI + " (a resource) to find it by group, then follow that skill. If you cannot read resources, pass the same address to the docs tool as path."
)

var reMCPSkillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

type mcpSkillFile struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

type mcpSkill struct {
	URI         string         `json:"uri"`
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   []mcpSkillFile `json:"resources"`
	Meta        map[string]any `json:"_meta,omitempty"`
	group       string
	name        string
	description string
	userOnly    bool
	hidden      bool
	native      bool
}

type mcpSkillCatalog struct {
	skills []mcpSkill
	index  mcpSkill
	files  map[string]string
}

type mcpSkillFilter struct {
	project string
	groups  []string
	exclude map[string]bool
}

func parseMCPSkillFilter(q url.Values) mcpSkillFilter {
	split := func(key string) []string {
		var out []string
		for _, raw := range q[key] {
			for _, part := range strings.Split(raw, ",") {
				if part = strings.ToLower(strings.Trim(strings.TrimSpace(part), "/")); part != "" {
					out = append(out, part)
				}
			}
		}
		return out
	}
	f := mcpSkillFilter{project: strings.TrimSpace(q.Get("project")), groups: split("groups"), exclude: map[string]bool{}}
	for _, name := range split("exclude") {
		f.exclude[name] = true
	}
	return f
}

func (f mcpSkillFilter) lists(sk mcpSkill) bool {
	if f.exclude[strings.ToLower(sk.name)] {
		return false
	}
	if len(f.groups) == 0 {
		return true
	}
	group := "-" + strings.ToLower(sk.group) + "-"
	return slices.ContainsFunc(f.groups, func(want string) bool {
		return strings.Contains(group, "-"+want+"-")
	})
}

func (s *Server) mcpVisibleSkillGroups(ctx context.Context, project string) ([]sqlcgen.CoreSkillGroup, error) {
	if project != "" {
		projects, err := s.PG.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(projects, func(p sqlcgen.WorkProject) bool {
			return p.ID == project || strings.EqualFold(p.Key, project)
		}) {
			return nil, mcpInvalidParams("unknown project " + project)
		}
	}
	return s.PG.ListVisibleSkillGroups(ctx, project)
}

func (s *Server) mcpSkillCatalog(ctx context.Context, filter mcpSkillFilter) (mcpSkillCatalog, error) {
	if s.PG == nil {
		return buildMCPSkillCatalog(nil, nil), nil
	}
	groups, err := s.mcpVisibleSkillGroups(ctx, filter.project)
	if err != nil {
		return mcpSkillCatalog{}, err
	}
	docs, err := s.PG.ListSkillDocs(ctx)
	if err != nil {
		return mcpSkillCatalog{}, err
	}
	docs = slices.DeleteFunc(docs, func(d sqlcgen.CoreDoc) bool {
		return d.Storage != "postgres" || !slices.ContainsFunc(groups, func(g sqlcgen.CoreSkillGroup) bool { return g.ID == d.GroupID })
	})
	return buildMCPSkillCatalog(docs, groups), nil
}

func buildMCPSkillCatalog(docs []sqlcgen.CoreDoc, groups []sqlcgen.CoreSkillGroup) mcpSkillCatalog {
	cat := mcpSkillCatalog{files: map[string]string{}}
	for _, d := range docs {
		cat.files[mcpSkillURI(d.Path)] = d.Body
	}
	for _, d := range docs {
		dir, isSkill := strings.CutSuffix(d.Path, "/SKILL.md")
		if !isSkill || dir == "skills" {
			continue
		}
		cat.skills = append(cat.skills, newMCPSkill(dir, d, docs))
	}
	slices.SortFunc(cat.skills, func(a, b mcpSkill) int {
		return cmp.Or(strings.Compare(a.group, b.group), strings.Compare(a.name, b.name))
	})
	cat.addIndex(groups)
	return cat
}

func newMCPSkill(dir string, doc sqlcgen.CoreDoc, docs []sqlcgen.CoreDoc) mcpSkill {
	body := doc.Body
	rel := strings.TrimPrefix(dir, "skills/")
	name, description := parseSkillFrontmatter(body, path.Base(rel))
	sk := mcpSkill{
		URI:         mcpSkillURI(dir + "/SKILL.md"),
		Meta:        map[string]any{mcpSkillGroupKey: doc.GroupID},
		group:       doc.GroupID,
		name:        name,
		description: description,
	}
	total := 0
	for _, d := range docs {
		if strings.HasPrefix(d.Path, dir+"/") {
			sk.Resources = append(sk.Resources, newMCPSkillFile(mcpSkillURI(d.Path), d.Body))
			total += len(d.Body)
		}
	}
	fm, err := parseMCPFrontmatter(body)
	if err != nil {
		return sk
	}
	sk.Frontmatter = fm
	sk.userOnly, _ = fm["disable-model-invocation"].(bool)
	if invocable, ok := fm["user-invocable"].(bool); ok {
		sk.hidden = !invocable
	}
	declared, _ := fm["name"].(string)
	desc, _ := fm["description"].(string)
	if desc = strings.Join(strings.Fields(desc), " "); desc != "" {
		sk.description = shortenMCPDescription(desc)
	}
	sk.native = declared == path.Base(rel) && len(declared) <= 64 && reMCPSkillName.MatchString(declared) &&
		desc != "" && len(sk.Resources) <= mcpMaxSkillFiles && total <= mcpMaxSkillBytes
	return sk
}

func shortenMCPDescription(desc string) string {
	runes := []rune(desc)
	if len(runes) <= mcpIndexDescription {
		return desc
	}
	return strings.TrimSpace(string(runes[:mcpIndexDescription-3])) + "..."
}

func newMCPSkillFile(uri, body string) mcpSkillFile {
	sum := sha256.Sum256([]byte(body))
	return mcpSkillFile{URI: uri, Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: len(body)}
}

func mcpSkillURI(docPath string) string {
	parts := strings.Split(strings.TrimPrefix(docPath, "skills/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "skill://" + strings.Join(parts, "/")
}

func parseMCPFrontmatter(body string) (map[string]any, error) {
	m := reFrontmatter.FindStringSubmatch(body)
	if m == nil {
		return nil, errors.New("no frontmatter")
	}
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(m[1]), &root); err != nil {
		return nil, err
	}
	if len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("frontmatter is not a mapping")
	}
	keepYAMLDatesAsText(root.Content[0])
	var fm map[string]any
	if err := root.Content[0].Decode(&fm); err != nil {
		return nil, err
	}
	if _, err := json.Marshal(fm); err != nil {
		return nil, err
	}
	return fm, nil
}

func keepYAMLDatesAsText(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!timestamp" {
		n.Tag = "!!str"
	}
	for _, c := range n.Content {
		keepYAMLDatesAsText(c)
	}
}

func (c *mcpSkillCatalog) addIndex(groups []sqlcgen.CoreSkillGroup) {
	byGroup := map[string][]mcpSkill{}
	for _, sk := range c.skills {
		byGroup[sk.group] = append(byGroup[sk.group], sk)
	}
	groups = slices.DeleteFunc(slices.Clone(groups), func(g sqlcgen.CoreSkillGroup) bool { return len(byGroup[g.ID]) == 0 })

	description := "Find any Flockr skill by group. Use when a task may have a Flockr skill that is not already listed, or when a skill is asked for by name and is not listed."
	var body strings.Builder
	fmt.Fprintf(&body, "---\nname: %s\ndescription: %s\n---\n\n# Flockr skills\n\n", mcpSkillIndexName, description)
	body.WriteString("1. Pick the group that fits the task and open its file below for what each skill does.\n2. Open the skill's `skill://` address as a resource on this server, or pass it to the docs tool as path, and follow it.\n3. A relative link inside a skill, such as `references/x.md`, sits beside that skill's `SKILL.md`.\n")
	if len(groups) > 0 {
		body.WriteString("\n| Group | File | Skills |\n|---|---|---|\n")
	}
	root := strings.TrimSuffix(mcpSkillIndexURI, "/SKILL.md")
	var files []mcpSkillFile
	for _, g := range groups {
		file := "groups/" + url.PathEscape(g.ID) + ".md"
		names := make([]string, 0, len(byGroup[g.ID]))
		var list strings.Builder
		fmt.Fprintf(&list, "# %s\n\n%s\n", g.Name, g.Description)
		for _, sk := range byGroup[g.ID] {
			names = append(names, sk.name)
			fmt.Fprintf(&list, "\n- `%s`: %s", sk.URI, sk.description)
			if sk.userOnly {
				list.WriteString(" (only when asked for by name)")
			}
		}
		list.WriteString("\n")
		fmt.Fprintf(&body, "| %s | [%s](%s) | %s |\n", g.Name, file, file, strings.Join(names, ", "))
		uri := root + "/" + file
		c.files[uri] = list.String()
		files = append(files, newMCPSkillFile(uri, list.String()))
	}
	c.files[mcpSkillIndexURI] = body.String()
	c.index = mcpSkill{
		URI:         mcpSkillIndexURI,
		Frontmatter: map[string]any{"name": mcpSkillIndexName, "description": description},
		Resources:   append([]mcpSkillFile{newMCPSkillFile(mcpSkillIndexURI, body.String())}, files...),
		name:        mcpSkillIndexName,
		description: description,
		native:      true,
	}
}

func (c mcpSkillCatalog) listed(filter mcpSkillFilter) []mcpSkill {
	var out []mcpSkill
	for _, sk := range c.skills {
		if sk.native && filter.lists(sk) {
			out = append(out, sk)
		}
	}
	room := mcpMaxListedSkills - 1
	if len(out) > room {
		out = slices.DeleteFunc(out, func(sk mcpSkill) bool { return sk.userOnly })
	}
	if len(out) > room {
		out = out[:room]
	}
	return append([]mcpSkill{c.index}, out...)
}

func (c mcpSkillCatalog) get(uri string) (mcpSkill, error) {
	if uri == c.index.URI {
		return c.index, nil
	}
	for _, sk := range c.skills {
		if sk.URI == uri && sk.native {
			return sk, nil
		}
	}
	return mcpSkill{}, mcpInvalidParams("No skill is served at " + uri)
}

func (c mcpSkillCatalog) resources() []map[string]any {
	out := make([]map[string]any, 0, len(c.index.Resources))
	for i, f := range c.index.Resources {
		entry := map[string]any{"uri": f.URI, "name": mcpSkillIndexName, "mimeType": "text/markdown", "size": f.Size}
		if i == 0 {
			entry["description"] = c.index.description
		} else {
			entry["name"] = strings.TrimPrefix(f.URI, strings.TrimSuffix(mcpSkillIndexURI, "SKILL.md"))
		}
		out = append(out, entry)
	}
	return out
}

func mcpFileMIMEType(uri string) string {
	switch ext := strings.ToLower(path.Ext(uri)); ext {
	case ".md", ".mdx":
		return "text/markdown"
	default:
		if t, _, err := mime.ParseMediaType(mime.TypeByExtension(ext)); err == nil {
			return t
		}
		return "text/plain"
	}
}

func isMCPSkillMethod(method string) bool {
	switch method {
	case "skills/list", "skills/get", "resources/list", "resources/read", "resources/templates/list", "prompts/list", "prompts/get":
		return true
	default:
		return false
	}
}

func (s *Server) mcpSkillMethod(r *http.Request, method string, params json.RawMessage) (map[string]any, error) {
	var in struct {
		URI    string `json:"uri"`
		Cursor string `json:"cursor"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, mcpInvalidParams(err.Error())
		}
	}
	if method == "resources/templates/list" {
		return map[string]any{"resourceTemplates": []any{}}, nil
	}
	filter := parseMCPSkillFilter(r.URL.Query())
	cat, err := s.mcpSkillCatalog(r.Context(), filter)
	if err != nil {
		return nil, err
	}
	switch method {
	case "prompts/list":
		if in.Cursor != "" {
			return nil, mcpInvalidParams("unknown cursor")
		}
		return map[string]any{"prompts": cat.prompts(filter)}, nil
	case "prompts/get":
		return cat.prompt(filter, params)
	case "skills/list":
		return map[string]any{"skills": cat.listed(filter)}, nil
	case "skills/get":
		sk, err := cat.get(in.URI)
		if err != nil {
			return nil, err
		}
		return map[string]any{"skill": sk}, nil
	case "resources/list":
		return map[string]any{"resources": cat.resources()}, nil
	default:
		body, ok := cat.files[in.URI]
		if !ok {
			return nil, mcpInvalidParams("Resource not found: " + in.URI)
		}
		return map[string]any{"contents": []map[string]any{{"uri": in.URI, "mimeType": mcpFileMIMEType(in.URI), "text": body}}}, nil
	}
}

func (s *Server) serveMCPSubscription(w http.ResponseWriter, r *http.Request, id, params json.RawMessage) {
	var in struct {
		Notifications struct {
			PromptsListChanged   bool     `json:"promptsListChanged"`
			ResourcesListChanged bool     `json:"resourcesListChanged"`
			Resources            []string `json:"resourceSubscriptions"`
		} `json:"notifications"`
	}
	_ = json.Unmarshal(params, &in)
	filter := parseMCPSkillFilter(r.URL.Query())
	digests := func() (map[string]string, error) {
		cat, err := s.mcpSkillCatalog(r.Context(), filter)
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		for uri, body := range cat.files {
			out[uri] = newMCPSkillFile(uri, body).Digest
		}
		return out, nil
	}
	revision := func() string {
		if s.PG == nil {
			return ""
		}
		rev, err := s.PG.GetSkillDocsRevision(r.Context())
		if err != nil {
			return ""
		}
		return rev
	}

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(method string, fields map[string]any) bool {
		fields["_meta"] = map[string]any{"io.modelcontextprotocol/subscriptionId": id}
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": fields})
		if _, err := fmt.Fprintf(w, "event: message\ndata: %s\n\n", raw); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	accepted := map[string]any{}
	if in.Notifications.PromptsListChanged {
		accepted["promptsListChanged"] = true
	}
	if in.Notifications.ResourcesListChanged {
		accepted["resourcesListChanged"] = true
	}
	if len(in.Notifications.Resources) > 0 {
		accepted["resourceSubscriptions"] = in.Notifications.Resources
	}
	lastRevision := revision()
	last, _ := digests()
	if !send("notifications/subscriptions/acknowledged", map[string]any{"notifications": accepted}) {
		return
	}
	tick := time.NewTicker(mcpSkillsWatchEvery)
	defer tick.Stop()
	for quiet := 0; ; quiet++ {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
		if rev := revision(); rev != "" && rev != lastRevision {
			next, err := digests()
			if err != nil {
				continue
			}
			for _, uri := range in.Notifications.Resources {
				if last[uri] != next[uri] && !send("notifications/resources/updated", map[string]any{"uri": uri}) {
					return
				}
			}
			if in.Notifications.PromptsListChanged && !send("notifications/prompts/list_changed", map[string]any{}) {
				return
			}
			if in.Notifications.ResourcesListChanged && !send("notifications/resources/list_changed", map[string]any{}) {
				return
			}
			last, lastRevision, quiet = next, rev, 0
			continue
		}
		if quiet%3 == 2 {
			if _, err := fmt.Fprint(w, ":\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}
