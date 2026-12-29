package skillfork

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func Run(cwd string, args []string, out io.Writer) error {
	root := projectRoot(cwd)
	command, rest := args[0], args[1:]
	name := ""
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = rest[0], rest[1:]
	}
	needsName := command == "fork" || command == "hide" || command == "push"
	if needsName && !reName.MatchString(name) {
		return fmt.Errorf("usage: flockr skills %s <name>", command)
	}
	switch command {
	case "fork":
		return fork(root, name, out)
	case "hide":
		return hide(root, name, out)
	case "status":
		return status(root, out)
	case "check":
		return check(root, out)
	case "push":
		flags := flag.NewFlagSet("push", flag.ContinueOnError)
		category := flags.String("category", "", "category for a new skill")
		message := flags.String("m", "", "what changed")
		if err := flags.Parse(rest); err != nil {
			return err
		}
		return push(root, name, *category, *message, out)
	}
	return fmt.Errorf("unknown skills command %q", command)
}

func fork(root, name string, out io.Writer) error {
	for _, dir := range []string{skillsDir(root), filepath.Join(root, ".claude", "skills")} {
		if target := filepath.Join(dir, name); exists(target) {
			return fmt.Errorf("%s already exists, nothing was changed", target)
		}
	}
	c, err := connect()
	if err != nil {
		return err
	}
	head, ok, err := c.find(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no Flockr skill is named %q", name)
	}
	files, err := c.snapshot(head.Path, head.Version)
	if err != nil {
		return err
	}
	ref := head.Path + "@v" + strconv.Itoa(head.Version)
	if files["SKILL.md"], err = label(files["SKILL.md"], ref); err != nil {
		return err
	}
	target := filepath.Join(skillsDir(root), name)
	if err := writeTree(target, files); err != nil {
		return err
	}
	fmt.Fprintf(out, "forked %s (%d files) into %s\n", ref, len(files), target)
	return hide(root, name, out)
}

func hide(root, name string, out io.Writer) error {
	entries, err := mcpEntries(root)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		base := strings.TrimRight(os.Getenv("FLOCKR_URL"), "/")
		if base == "" {
			base = "http://127.0.0.1:8788"
		}
		fmt.Fprintf(out, "the parent is still visible to this project. Add this to %s:\n{\"mcpServers\":{\"flockr\":{\"type\":\"http\",\"url\":\"%s/mcp?exclude=%s\"}}}\n", filepath.Join(root, ".mcp.json"), base, name)
		return nil
	}
	for _, e := range entries {
		if excludes(e.url, name) {
			continue
		}
		raw, err := os.ReadFile(e.file)
		if err != nil {
			return err
		}
		next := withExclude(e.url, name)
		text := string(raw)
		for _, escape := range []func(string) string{func(s string) string { return s }, func(s string) string { return strings.ReplaceAll(s, "&", `\u0026`) }} {
			text = strings.Replace(text, `"`+escape(e.url)+`"`, `"`+escape(next)+`"`, 1)
		}
		if text == string(raw) {
			return fmt.Errorf("could not edit %s: set the flockr url to %s", e.file, next)
		}
		if err := os.WriteFile(e.file, []byte(text), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(out, "hid the parent %s in %s\n", name, e.file)
	}
	return nil
}

type fork3 struct {
	skill          localSkill
	parent         parent
	current        int
	base, ours, up map[string]string
}

func (c *client) load(s localSkill, p parent) (fork3, error) {
	f := fork3{skill: s, parent: p}
	head, ok, err := c.find(p.name)
	if err != nil {
		return f, err
	}
	if !ok || head.Path != p.path {
		return f, fmt.Errorf("skill %s does not exist in Flockr", p.path)
	}
	f.current = head.Version
	if f.base, err = c.snapshot(p.path, p.version); err != nil {
		return f, err
	}
	if f.up, err = c.snapshot(p.path, head.Version); err != nil {
		return f, err
	}
	if f.ours, err = readTree(s.dir); err != nil {
		return f, err
	}
	original := labelLine(f.base["SKILL.md"])
	if f.ours["SKILL.md"], err = relabel(f.ours["SKILL.md"], original); err != nil {
		return f, err
	}
	return f, nil
}

func changedLines(before, after map[string]string) (string, error) {
	tmp, err := os.MkdirTemp("", "skillfork")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	for side, files := range map[string]map[string]string{"a": before, "b": after} {
		if err := os.MkdirAll(filepath.Join(tmp, side), 0o755); err != nil {
			return "", err
		}
		if err := writeTree(filepath.Join(tmp, side), files); err != nil {
			return "", err
		}
	}
	cmd := exec.Command("git", "diff", "--no-index", "--no-renames", "--numstat", "a", "b")
	cmd.Dir = tmp
	raw, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return "", fmt.Errorf("git diff: %w", err)
	}
	added, removed := 0, 0
	for _, line := range strings.Split(string(raw), "\n") {
		if fields := strings.Fields(line); len(fields) >= 3 {
			a, _ := strconv.Atoi(fields[0])
			r, _ := strconv.Atoi(fields[1])
			added, removed = added+a, removed+r
		}
	}
	return fmt.Sprintf("+%d -%d", added, removed), nil
}

func conflicts(base, ours, theirs map[string]string) ([]string, error) {
	all := map[string]bool{}
	for _, files := range []map[string]string{base, ours, theirs} {
		for rel := range files {
			all[rel] = true
		}
	}
	var out []string
	for _, rel := range slices.Sorted(maps.Keys(all)) {
		b, inBase := base[rel]
		o, inOurs := ours[rel]
		t, inTheirs := theirs[rel]
		switch {
		case inOurs == inTheirs && o == t:
		case inOurs == inBase && o == b:
		case inTheirs == inBase && t == b:
		case !inOurs || !inTheirs:
			out = append(out, rel)
		default:
			clean, err := mergesCleanly(o, b, t)
			if err != nil {
				return nil, err
			}
			if !clean {
				out = append(out, rel)
			}
		}
	}
	return out, nil
}

func mergesCleanly(ours, base, theirs string) (bool, error) {
	tmp, err := os.MkdirTemp("", "skillmerge")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	if err := writeTree(tmp, map[string]string{"ours": ours, "base": base, "theirs": theirs}); err != nil {
		return false, err
	}
	cmd := exec.Command("git", "merge-file", "-p", "ours", "base", "theirs")
	cmd.Dir = tmp
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 && exit.ExitCode() < 128 {
		return false, nil
	}
	return err == nil, err
}

func status(root string, out io.Writer) error {
	skills, err := repoSkills(root)
	if err != nil {
		return err
	}
	c, err := connect()
	if err != nil {
		return err
	}
	count := 0
	for _, s := range skills {
		if s.forkedFrom == "" {
			continue
		}
		count++
		p, ok := parseParent(s.forkedFrom)
		if !ok {
			return fmt.Errorf("%s: forked_from %q is not skills/<category>/<name>/SKILL.md@v<N>", s.folder, s.forkedFrom)
		}
		f, err := c.load(s, p)
		if err != nil {
			return fmt.Errorf("%s: %w", s.folder, err)
		}
		mine, err := changedLines(f.base, f.ours)
		if err != nil {
			return err
		}
		theirs, err := changedLines(f.base, f.up)
		if err != nil {
			return err
		}
		clash, err := conflicts(f.base, f.ours, f.up)
		if err != nil {
			return err
		}
		merge := "clean"
		if len(clash) > 0 {
			merge = "CONFLICT in " + strings.Join(clash, ", ")
		}
		fmt.Fprintf(out, "%s: forked at v%d, parent v%d, %d behind | fork %s lines | parent %s lines | merge %s\n", s.folder, p.version, f.current, f.current-p.version, mine, theirs, merge)
	}
	if count == 0 {
		fmt.Fprintln(out, "no forked skills")
	}
	return nil
}

func check(root string, out io.Writer) error {
	skills, err := repoSkills(root)
	if err != nil {
		return err
	}
	c, err := connect()
	if err != nil {
		return err
	}
	var problems []string
	refork := func(s localSkill, name string) string {
		rel, err := filepath.Rel(root, s.dir)
		if err != nil {
			rel = s.dir
		}
		return fmt.Sprintf("mv %s %s.hand-copy && flockr skills fork %s", rel, filepath.Join(filepath.Dir(filepath.Dir(rel)), s.folder), name)
	}
	for _, s := range skills {
		if s.forkedFrom == "" {
			for _, name := range []string{s.folder, s.name} {
				_, ok, err := c.find(name)
				if err != nil {
					return err
				}
				if ok {
					problems = append(problems, fmt.Sprintf("%s: same name as Flockr skill %q but no forked_from. Run: %s", s.dir, name, refork(s, name)))
					break
				}
			}
			continue
		}
		p, ok := parseParent(s.forkedFrom)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: forked_from %q is not skills/<category>/<name>/SKILL.md@v<N>. Run: %s", s.dir, s.forkedFrom, refork(s, s.folder)))
			continue
		}
		head, found, err := c.find(p.name)
		if err != nil {
			return err
		}
		if !found || head.Path != p.path {
			problems = append(problems, fmt.Sprintf("%s: forked_from names %s, which is not a Flockr skill. Remove the forked_from line, or run: %s", s.dir, p.path, refork(s, s.folder)))
			continue
		}
		if _, have, err := c.revision(p.path, p.version, time.Time{}); err != nil {
			return err
		} else if !have {
			problems = append(problems, fmt.Sprintf("%s: forked_from names v%d of %s, which does not exist (current v%d). Run: %s", s.dir, p.version, p.path, head.Version, refork(s, p.name)))
			continue
		}
		visible, err := exposed(root, p.name)
		if err != nil {
			return err
		}
		if visible {
			problems = append(problems, fmt.Sprintf("%s: the parent %q is still exposed to this project. Run: flockr skills hide %s", s.dir, p.name, p.name))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("skill check failed:\n%s", strings.Join(problems, "\n"))
	}
	fmt.Fprintln(out, "skill check passed")
	return nil
}

func push(root, name, category, message string, out io.Writer) error {
	dir := filepath.Join(skillsDir(root), name)
	files, err := readTree(dir)
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	c, err := connect()
	if err != nil {
		return err
	}
	base := 0
	ref := labelLine(files["SKILL.md"])
	original := ""
	if ref != "" {
		p, ok := parseParent(strings.TrimSpace(strings.TrimPrefix(ref, "forked_from:")))
		if !ok || p.name != name {
			return fmt.Errorf("forked_from in %s does not name skill %q", dir, name)
		}
		base = p.version
		published, err := c.snapshot(p.path, p.version)
		if err != nil {
			return err
		}
		original = labelLine(published["SKILL.md"])
	}
	if files["SKILL.md"], err = relabel(files["SKILL.md"], original); err != nil {
		return err
	}
	var result struct {
		Path    string `json:"path"`
		Version int    `json:"version"`
	}
	in := map[string]any{"name": name, "category": category, "base_version": base, "files": files, "message": message}
	if err := c.call(http.MethodPost, "/api/v1/skills/publish", os.Getenv("FLOCKR_PUBLISH_TOKEN"), in, &result); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return err
	}
	labelled, err := label(string(raw), result.Path+"@v"+strconv.Itoa(result.Version))
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "published %s v%d\n", result.Path, result.Version)
	return os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(labelled), 0o644)
}
