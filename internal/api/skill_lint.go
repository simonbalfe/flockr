package api

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type SkillLintIssue struct {
	Path     string `json:"path"`
	Severity string `json:"severity"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
}

type SkillLintSummary struct {
	TotalSkills int `json:"total_skills"`
	Healthy     int `json:"healthy"`
	Errors      int `json:"errors"`
	Warnings    int `json:"warnings"`
}

type SkillLintReport struct {
	Summary SkillLintSummary `json:"summary"`
	Issues  []SkillLintIssue `json:"issues"`
}

var (
	reFrontmatter   = regexp.MustCompile(`(?s)\A---\r?\n(.*?)\r?\n---(?:\r?\n|\z)`)
	reForkedFrom    = regexp.MustCompile(`^[a-zA-Z0-9._/\-]+@v[0-9]+$`)
	reLiveExtRef    = regexp.MustCompile(`(?i)(raw\.githubusercontent\.com/[^\s)]+SKILL\.md|curl\s+[^\n]*SKILL\.md|npx\s+skills\s+add)`)
	reMarkdownLink  = regexp.MustCompile(`\[[^\]]+\]\(([^)#\s]+)\)`)
	reTopLevelField = regexp.MustCompile(`^([a-zA-Z0-9_-]+)\s*:\s*(.*)$`)
	reNestedField   = regexp.MustCompile(`^\s+([a-zA-Z0-9_-]+)\s*:\s*(.*)$`)
	reSlashCommand  = regexp.MustCompile(`(?:^|\s)/([a-zA-Z0-9][a-zA-Z0-9_-]{1,60})\b`)
)

type invokedSkill struct {
	name string
	path string
	body string
}

func extractInvokedSkills(prompt string, docs []sqlcgen.CoreDoc) []invokedSkill {
	matches := reSlashCommand.FindAllStringSubmatch(prompt, -1)
	if len(matches) == 0 {
		return nil
	}
	wanted := map[string]bool{}
	var order []string
	for _, m := range matches {
		name := strings.ToLower(strings.TrimSpace(m[1]))
		if name != "" && !wanted[name] {
			wanted[name] = true
			order = append(order, name)
		}
	}
	byName := map[string]invokedSkill{}
	for _, d := range docs {
		if !strings.HasPrefix(d.Path, "skills/") || !strings.HasSuffix(d.Path, "/SKILL.md") {
			continue
		}
		parts := strings.Split(d.Path, "/")
		if len(parts) < 3 {
			continue
		}
		folder := strings.ToLower(parts[len(parts)-2])
		if wanted[folder] {
			byName[folder] = invokedSkill{name: folder, path: d.Path, body: d.Body}
		}
	}
	out := make([]invokedSkill, 0, len(order))
	for _, name := range order {
		if sk, ok := byName[name]; ok {
			out = append(out, sk)
		}
	}
	return out
}

func parseSkillLintFrontmatter(body string) (bool, map[string]string, map[string]map[string]string, string) {
	m := reFrontmatter.FindStringSubmatchIndex(body)
	if m == nil {
		return false, nil, nil, body
	}
	raw := body[m[2]:m[3]]
	rest := body[m[1]:]
	top := map[string]string{}
	nested := map[string]map[string]string{}
	currentSection := ""

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if strings.TrimSpace(trimmed) == "" {
			continue
		}
		if strings.HasPrefix(trimmed, " ") || strings.HasPrefix(trimmed, "\t") {
			if currentSection != "" {
				if nm := reNestedField.FindStringSubmatch(trimmed); nm != nil {
					if nested[currentSection] == nil {
						nested[currentSection] = map[string]string{}
					}
					nested[currentSection][strings.ToLower(nm[1])] = cleanYAMLValue(nm[2])
				}
			}
			continue
		}
		if tm := reTopLevelField.FindStringSubmatch(trimmed); tm != nil {
			key := strings.ToLower(tm[1])
			val := cleanYAMLValue(tm[2])
			top[key] = val
			if val == "" {
				currentSection = key
			} else {
				currentSection = ""
			}
		}
	}
	return true, top, nested, rest
}

func cleanYAMLValue(v string) string {
	s := strings.TrimSpace(v)
	s = strings.Trim(s, `"'`)
	return strings.TrimSpace(s)
}

func LintSkillDocs(docs []sqlcgen.CoreDoc) SkillLintReport {
	docSet := make(map[string]struct{}, len(docs))
	for _, d := range docs {
		docSet[d.Path] = struct{}{}
	}

	issues := make([]SkillLintIssue, 0)
	nameLocations := map[string][]string{}
	skillPaths := make([]string, 0)

	for _, d := range docs {
		if !strings.HasPrefix(d.Path, "skills/") || !strings.HasSuffix(d.Path, "/SKILL.md") {
			continue
		}
		skillPaths = append(skillPaths, d.Path)
		parts := strings.Split(d.Path, "/")
		folderName := ""
		if len(parts) == 4 {
			folderName = parts[2]
		} else if len(parts) == 3 {
			folderName = parts[1]
			issues = append(issues, SkillLintIssue{
				Path:     d.Path,
				Severity: "error",
				Rule:     "path-category",
				Message:  "Skill must live under skills/<category>/<name>/SKILL.md instead of skills/<name>/SKILL.md",
			})
		} else {
			folderName = parts[len(parts)-2]
			issues = append(issues, SkillLintIssue{
				Path:     d.Path,
				Severity: "error",
				Rule:     "path-category",
				Message:  "Skill path must use skills/<category>/<name>/SKILL.md",
			})
		}

		hasFM, top, nested, content := parseSkillLintFrontmatter(d.Body)
		if !hasFM {
			issues = append(issues, SkillLintIssue{
				Path:     d.Path,
				Severity: "error",
				Rule:     "frontmatter-required",
				Message:  "Missing YAML frontmatter (--- name / description ---)",
			})
		} else {
			name := top["name"]
			if name == "" {
				issues = append(issues, SkillLintIssue{
					Path:     d.Path,
					Severity: "error",
					Rule:     "frontmatter-name",
					Message:  "Frontmatter is missing required 'name' field",
				})
			} else {
				nameLocations[name] = append(nameLocations[name], d.Path)
				if folderName != "" && name != folderName {
					issues = append(issues, SkillLintIssue{
						Path:     d.Path,
						Severity: "error",
						Rule:     "frontmatter-name",
						Message:  fmt.Sprintf("Frontmatter name %q does not match folder %q", name, folderName),
					})
				}
			}

			desc := top["description"]
			if desc == "" {
				issues = append(issues, SkillLintIssue{
					Path:     d.Path,
					Severity: "error",
					Rule:     "frontmatter-description",
					Message:  "Frontmatter is missing required 'description' field",
				})
			} else if len(desc) > 350 {
				issues = append(issues, SkillLintIssue{
					Path:     d.Path,
					Severity: "warn",
					Rule:     "frontmatter-description",
					Message:  fmt.Sprintf("Description is %d chars (keep under 350 for compact prompt indexing)", len(desc)),
				})
			}

			if forked := top["forked_from"]; forked != "" && !reForkedFrom.MatchString(forked) {
				issues = append(issues, SkillLintIssue{
					Path:     d.Path,
					Severity: "warn",
					Rule:     "lineage-format",
					Message:  fmt.Sprintf("forked_from %q should match <path>@v<N>", forked),
				})
			}

			if src, ok := nested["source"]; ok {
				missing := make([]string, 0, 4)
				for _, k := range []string{"repo", "path", "ref", "vendored_at"} {
					if src[k] == "" {
						missing = append(missing, k)
					}
				}
				if len(missing) > 0 {
					issues = append(issues, SkillLintIssue{
						Path:     d.Path,
						Severity: "warn",
						Rule:     "lineage-format",
						Message:  fmt.Sprintf("source frontmatter is missing: %s", strings.Join(missing, ", ")),
					})
				}
			}
		}

		if reLiveExtRef.MatchString(d.Body) {
			issues = append(issues, SkillLintIssue{
				Path:     d.Path,
				Severity: "error",
				Rule:     "no-live-external-ref",
				Message:  "Skill references an external SKILL.md or installer; vendor a full copy instead",
			})
		}

		dir := path.Dir(d.Path)
		for _, m := range reMarkdownLink.FindAllStringSubmatch(content, -1) {
			href := strings.TrimSpace(m[1])
			if href == "" || strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") ||
				strings.HasPrefix(href, "mailto:") || strings.HasPrefix(href, "file://") ||
				strings.HasPrefix(href, "/") || strings.HasPrefix(href, "#") {
				continue
			}
			if !strings.HasSuffix(strings.ToLower(href), ".md") {
				continue
			}
			target := path.Clean(path.Join(dir, href))
			if _, ok := docSet[target]; !ok {
				issues = append(issues, SkillLintIssue{
					Path:     d.Path,
					Severity: "warn",
					Rule:     "broken-relative-link",
					Message:  fmt.Sprintf("Relative link %q resolves to missing doc %q", href, target),
				})
			}
		}

		lineCount := strings.Count(d.Body, "\n") + 1
		if lineCount > 500 {
			issues = append(issues, SkillLintIssue{
				Path:     d.Path,
				Severity: "warn",
				Rule:     "body-size",
				Message:  fmt.Sprintf("SKILL.md is %d lines (split reference material into sub-docs over 500 lines)", lineCount),
			})
		}
	}

	for name, paths := range nameLocations {
		if len(paths) > 1 {
			for _, p := range paths {
				issues = append(issues, SkillLintIssue{
					Path:     p,
					Severity: "error",
					Rule:     "duplicate-name",
					Message:  fmt.Sprintf("Duplicate skill name %q also defined in %d files", name, len(paths)),
				})
			}
		}
	}

	badSkills := map[string]struct{}{}
	errCount := 0
	warnCount := 0
	for _, iss := range issues {
		badSkills[iss.Path] = struct{}{}
		if iss.Severity == "error" {
			errCount++
		} else {
			warnCount++
		}
	}

	return SkillLintReport{
		Summary: SkillLintSummary{
			TotalSkills: len(skillPaths),
			Healthy:     len(skillPaths) - len(badSkills),
			Errors:      errCount,
			Warnings:    warnCount,
		},
		Issues: issues,
	}
}
