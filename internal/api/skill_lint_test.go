package api

import (
	"strings"
	"testing"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

func TestLintSkillDocsHealthy(t *testing.T) {
	docs := []sqlcgen.CoreDoc{
		{
			Path: "skills/frontend/ux-audit/SKILL.md",
			Body: strings.Join([]string{
				"---",
				"name: ux-audit",
				"description: Audit UI flows and layouts.",
				"source:",
				"  repo: https://github.com/example/skills",
				"  path: skills/ux-audit/SKILL.md",
				"  ref: abc1234",
				"  vendored_at: 2026-12-27",
				"forked_from: skills/frontend/ux-audit/SKILL.md@v2",
				"---",
				"",
				"See [checklist](rules/check.md).",
			}, "\n"),
		},
		{
			Path: "skills/frontend/ux-audit/rules/check.md",
			Body: "# Checklist\n",
		},
	}

	report := LintSkillDocs(docs)
	if report.Summary.TotalSkills != 1 || report.Summary.Healthy != 1 || report.Summary.Errors != 0 || report.Summary.Warnings != 0 {
		t.Fatalf("expected healthy skill, got %+v (issues=%+v)", report.Summary, report.Issues)
	}
}

func TestLintSkillDocsCatchesRuleViolations(t *testing.T) {
	docs := []sqlcgen.CoreDoc{
		{
			Path: "skills/flat-skill/SKILL.md",
			Body: strings.Join([]string{
				"---",
				"name: wrong-name",
				"description: Short desc.",
				"forked_from: bad-ref",
				"---",
				"Run curl https://raw.githubusercontent.com/org/repo/main/SKILL.md",
				"See [missing](missing.md).",
			}, "\n"),
		},
		{
			Path: "skills/ops/dup/SKILL.md",
			Body: "---\nname: dup\ndescription: First.\n---\n",
		},
		{
			Path: "skills/tools/dup/SKILL.md",
			Body: "---\nname: dup\ndescription: Second.\n---\n",
		},
	}

	report := LintSkillDocs(docs)
	if report.Summary.TotalSkills != 3 {
		t.Fatalf("expected 3 skills, got %d", report.Summary.TotalSkills)
	}
	rules := map[string]bool{}
	for _, iss := range report.Issues {
		rules[iss.Rule] = true
	}
	for _, want := range []string{"path-category", "frontmatter-name", "no-live-external-ref", "lineage-format", "broken-relative-link", "duplicate-name"} {
		if !rules[want] {
			t.Fatalf("expected rule %q to trigger, got issues=%+v", want, report.Issues)
		}
	}
}
