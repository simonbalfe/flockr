package skillfork

import (
	"slices"
	"testing"
)

func TestLabelKeepsTheRestOfTheFrontmatter(t *testing.T) {
	body := "---\nname: a\ndescription: >\n  folded: text\nsource:\n  repo: x\n---\n# Body\nforked_from: not this\n"
	got, err := label(body, "skills/c/a/SKILL.md@v3")
	want := "---\nname: a\ndescription: >\n  folded: text\nsource:\n  repo: x\nforked_from: skills/c/a/SKILL.md@v3\n---\n# Body\nforked_from: not this\n"
	if err != nil || got != want {
		t.Fatalf("%v\n%s", err, got)
	}
	if back, err := relabel(got, ""); err != nil || back != body {
		t.Fatalf("%v\n%s", err, back)
	}
	if ref, _ := frontmatter(got)["forked_from"].(string); ref != "skills/c/a/SKILL.md@v3" {
		t.Fatal(ref)
	}
}

func TestExclude(t *testing.T) {
	address := "http://h/mcp?project=P&exclude=spec"
	next := withExclude(address, "deepen")
	if next != "http://h/mcp?project=P&exclude=spec,deepen" || !excludes(next, "deepen") || excludes(address, "deepen") {
		t.Fatal(next)
	}
	if got := withExclude("http://h/mcp", "deepen"); got != "http://h/mcp?exclude=deepen" {
		t.Fatal(got)
	}
}

func TestConflicts(t *testing.T) {
	base := map[string]string{"clean": "1\n2\n3\n4\n5\n", "clash": "1\n", "gone": "x\n"}
	ours := map[string]string{"clean": "one\n2\n3\n4\n5\n", "clash": "ours\n", "gone": "edited\n"}
	theirs := map[string]string{"clean": "1\n2\n3\n4\nfive\n", "clash": "theirs\n"}
	got, err := conflicts(base, ours, theirs)
	if err != nil || !slices.Equal(got, []string{"clash", "gone"}) {
		t.Fatal(got, err)
	}
}
