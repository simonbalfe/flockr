package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

func TestGitHubEnabledByDefaultAndOptOut(t *testing.T) {
	got := defaultAllowedIntegrations("lazy", "", nil)
	if !slices.Contains(got, "github") {
		t.Fatalf("expected github in defaults, got %v", got)
	}

	excluded := defaultAllowedIntegrations("lazy", "", []string{"docs", "-github"})
	if slices.Contains(excluded, "github") {
		t.Fatalf("expected -github to exclude github, got %v", excluded)
	}

	existingAgentSet := parseAllowedSet([]byte(`["docs","sandbox"]`))
	if !existingAgentSet["github"] {
		t.Fatalf("expected existing agents without -github to get github by default")
	}

	optedOutSet := parseAllowedSet([]byte(`["docs","-github"]`))
	if optedOutSet["github"] {
		t.Fatalf("expected -github to disable github in parseAllowedSet")
	}

	specs := flockrToolSpecsForAgent(existingAgentSet)
	var names []string
	for _, sp := range specs {
		names = append(names, sp.Function.Name)
	}
	for _, want := range []string{"github_list_prs", "github_get_pr", "github_merge_pr", "github_comment_pr", "github_list_workflow_runs", "github_api"} {
		if !slices.Contains(names, want) {
			t.Fatalf("expected %s in %v", want, names)
		}
	}

	srv := &Server{}
	_, err := srv.execFlockrTool(context.Background(), sqlcgen.ActorsAgent{
		ID:                  "a-no-gh",
		AllowedIntegrations: []byte(`["docs","-github"]`),
	}, "t1", "r1", llm.ToolCall{
		ID:       "tc1",
		Type:     "function",
		Function: llm.ToolFunction{Name: "github_merge_pr", Arguments: `{"owner":"o","repo":"r","number":1}`},
	})
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected github disabled error, got %v", err)
	}
}

func TestResolveIntegrationAuthAndOwnerInference(t *testing.T) {
	t.Setenv("TEST_CF_ID", "id-123")
	t.Setenv("TEST_CF_SECRET", "sec-456")
	t.Setenv("TEST_BEARER", "tok-789")
	t.Setenv("TEST_JSON_HDRS", `{"X-Api-Key":"k-1","X-Org":"o-2"}`)

	srv := &Server{}

	bearer, hdrs := srv.resolveIntegrationAuth("CF-Access-Client-Id=TEST_CF_ID,CF-Access-Client-Secret=TEST_CF_SECRET")
	if bearer != "" || hdrs["CF-Access-Client-Id"] != "id-123" || hdrs["CF-Access-Client-Secret"] != "sec-456" {
		t.Fatalf("unexpected header pair auth: bearer=%q hdrs=%v", bearer, hdrs)
	}

	bearer, hdrs = srv.resolveIntegrationAuth("TEST_BEARER")
	if bearer != "tok-789" || len(hdrs) != 0 {
		t.Fatalf("unexpected bearer auth: bearer=%q hdrs=%v", bearer, hdrs)
	}

	bearer, hdrs = srv.resolveIntegrationAuth("TEST_JSON_HDRS")
	if bearer != "" || hdrs["X-Api-Key"] != "k-1" || hdrs["X-Org"] != "o-2" {
		t.Fatalf("unexpected json header auth: bearer=%q hdrs=%v", bearer, hdrs)
	}

	if got := inferOwnerFromGitHubPath("/repos/simonbalfe/flockr/pulls/42"); got != "simonbalfe" {
		t.Fatalf("expected simonbalfe, got %q", got)
	}
	if got := inferOwnerFromGitHubPath("orgs/Acme/repos"); got != "Acme" {
		t.Fatalf("expected Acme, got %q", got)
	}
}
