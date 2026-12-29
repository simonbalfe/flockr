package skillfork

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	reName   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	reParent = regexp.MustCompile(`^(skills/[^/]+/([^/]+)/SKILL\.md)@v([0-9]+)$`)
)

var harnessDirs = []string{".rulesync", ".claude", ".agents", ".codex", ".cursor", ".pi", ".opencode", ".gemini"}

type localSkill struct {
	dir        string
	folder     string
	name       string
	forkedFrom string
}

type parent struct {
	path    string
	name    string
	version int
}

func parseParent(ref string) (parent, bool) {
	m := reParent.FindStringSubmatch(ref)
	if m == nil {
		return parent{}, false
	}
	v, err := strconv.Atoi(m[3])
	return parent{path: m[1], name: m[2], version: v}, err == nil && v > 0
}

func projectRoot(cwd string) string {
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return cwd
		}
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func skillsDir(root string) string {
	if exists(filepath.Join(root, ".rulesync")) || exists(filepath.Join(root, "rulesync.jsonc")) {
		return filepath.Join(root, ".rulesync", "skills")
	}
	return filepath.Join(root, ".claude", "skills")
}

func usesRulesync(root string) bool {
	return skillsDir(root) == filepath.Join(root, ".rulesync", "skills")
}

func repoSkills(root string) ([]localSkill, error) {
	var out []localSkill
	dirs := harnessDirs
	if usesRulesync(root) {
		dirs = []string{".rulesync"}
	}
	for _, harness := range dirs {
		base := filepath.Join(root, harness, "skills")
		entries, err := os.ReadDir(base)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			dir := filepath.Join(base, e.Name())
			raw, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
			if os.IsNotExist(err) || (err != nil && !e.IsDir()) {
				continue
			}
			if err != nil {
				return nil, err
			}
			fields := frontmatter(string(raw))
			name, _ := fields["name"].(string)
			ref, _ := fields["forked_from"].(string)
			out = append(out, localSkill{dir: dir, folder: e.Name(), name: name, forkedFrom: ref})
		}
	}
	return out, nil
}

func installedGlobally(name string) (string, bool) {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if config == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		config = filepath.Join(home, ".claude")
	}
	dir := filepath.Join(config, "skills", name)
	return dir, exists(filepath.Join(dir, "SKILL.md"))
}

func bodyLines(body string) map[string]bool {
	if _, rest, ok := splitFrontmatter(body); ok {
		_, body, _ = strings.Cut(rest, "\n")
	}
	lines := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines[line] = true
		}
	}
	return lines
}

func nearlyIdentical(a, b string) bool {
	x, y := bodyLines(a), bodyLines(b)
	shared := 0
	for line := range x {
		if y[line] {
			shared++
		}
	}
	largest := max(len(x), len(y))
	identical := shared > 0 && len(x) == len(y) && shared == largest
	return identical || min(len(x), len(y)) >= 5 && shared*5 >= largest*4
}

func splitFrontmatter(body string) (head []string, rest string, ok bool) {
	lines := strings.SplitAfter(body, "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r\n") != "---" {
		return nil, "", false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r\n") == "---" {
			return lines[:i], strings.Join(lines[i:], ""), true
		}
	}
	return nil, "", false
}

func frontmatter(body string) map[string]any {
	out := map[string]any{}
	head, _, ok := splitFrontmatter(body)
	if !ok {
		return out
	}
	if yaml.Unmarshal([]byte(strings.Join(head[1:], "")), &out) != nil {
		for _, line := range head[1:] {
			if key, value, found := strings.Cut(line, ":"); found && !strings.HasPrefix(line, " ") {
				out[key] = strings.Trim(strings.TrimSpace(value), `"'`)
			}
		}
	}
	return out
}

func labelLine(body string) string {
	head, _, ok := splitFrontmatter(body)
	if !ok {
		return ""
	}
	for _, line := range head {
		if strings.HasPrefix(line, "forked_from:") {
			return line
		}
	}
	return ""
}

func relabel(body, line string) (string, error) {
	head, rest, ok := splitFrontmatter(body)
	if !ok {
		return "", fmt.Errorf("SKILL.md has no frontmatter")
	}
	at := slices.IndexFunc(head, func(l string) bool { return strings.HasPrefix(l, "forked_from:") })
	switch {
	case at >= 0 && line == "":
		head = slices.Delete(head, at, at+1)
	case at >= 0:
		head[at] = line
	case line != "":
		head = append(head, line)
	}
	return strings.Join(head, "") + rest, nil
}

func label(body, ref string) (string, error) {
	eol := "\n"
	if strings.Contains(body, "\r\n") {
		eol = "\r\n"
	}
	return relabel(body, "forked_from: "+ref+eol)
}

func readTree(dir string) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == ".DS_Store" {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		files[filepath.ToSlash(rel)] = string(raw)
		return err
	})
	return files, err
}

func writeTree(dir string, files map[string]string) error {
	for rel, body := range files {
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

type mcpEntry struct {
	file string
	url  string
}

func mcpEntries(root string) ([]mcpEntry, error) {
	var out []mcpEntry
	for _, rel := range []string{".rulesync/mcp.json", ".mcp.json"} {
		file := filepath.Join(root, rel)
		raw, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var cfg struct {
			Servers map[string]struct {
				URL string `json:"url"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		if u := cfg.Servers["flockr"].URL; u != "" {
			out = append(out, mcpEntry{file: file, url: u})
		}
	}
	return out, nil
}

func excludes(address, name string) bool {
	_, query, _ := strings.Cut(address, "?")
	for _, pair := range strings.Split(query, "&") {
		if value, ok := strings.CutPrefix(pair, "exclude="); ok && slices.Contains(strings.Split(strings.ReplaceAll(value, "%2C", ","), ","), name) {
			return true
		}
	}
	return false
}

func withExclude(address, name string) string {
	base, query, _ := strings.Cut(address, "?")
	var pairs []string
	added := false
	for _, pair := range strings.Split(query, "&") {
		if pair == "" {
			continue
		}
		if strings.HasPrefix(pair, "exclude=") && !added {
			pair = strings.TrimRight(pair, ",") + "," + name
			added = true
		}
		pairs = append(pairs, pair)
	}
	if !added {
		pairs = append(pairs, "exclude="+name)
	}
	return base + "?" + strings.Join(pairs, "&")
}

func exposed(root, name string) (bool, error) {
	entries, err := mcpEntries(root)
	if err != nil {
		return false, err
	}
	return len(entries) == 0 || slices.ContainsFunc(entries, func(e mcpEntry) bool { return !excludes(e.url, name) }), nil
}
