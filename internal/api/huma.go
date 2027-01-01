package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/simonbalfe/flockr/internal/traces"
	"github.com/simonbalfe/flockr/pkg/codemode"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/docs"
	"github.com/simonbalfe/flockr/pkg/sandbox"
	"github.com/simonbalfe/flockr/pkg/secrets"
)

type ProjectsResponse struct {
	Body struct {
		Projects []sqlcgen.WorkProject `json:"projects"`
	}
}

type CreateProjectInput struct {
	Body struct {
		Key     string `json:"key" minLength:"1"`
		Name    string `json:"name" minLength:"1"`
		RepoRef string `json:"repo_ref,omitempty"`
	}
}

type ProjectResponse struct {
	Body sqlcgen.WorkProject
}

type IssuesResponse struct {
	Body struct {
		Issues    []sqlcgen.ListIssuesRow `json:"issues"`
		Truncated bool                    `json:"truncated" doc:"True when more issues match than the limit returned"`
	}
}

type ListIssuesInput struct {
	Project  string `query:"project" doc:"Project id or key"`
	State    string `query:"state" enum:"todo,in_progress,in_review,done,cancelled"`
	Limit    int    `query:"limit" default:"1000" minimum:"1" maximum:"10000"`
	Priority string `query:"priority" enum:"critical,high,medium,low"`
	Kind     string `query:"kind" enum:"bug,feature,tech_debt,performance,security"`
	Parent   string `query:"parent" doc:"Only direct sub-issues of this issue id or key, or none for top-level issues"`
}

type CreateIssueInput struct {
	Body struct {
		Key             string `json:"key" minLength:"1"`
		ProjectID       string `json:"project_id" minLength:"1"`
		Title           string `json:"title" minLength:"1"`
		Body            string `json:"body,omitempty"`
		Kind            string `json:"kind,omitempty" default:"feature" enum:"bug,feature,tech_debt,performance,security"`
		Priority        string `json:"priority,omitempty" default:"medium" enum:"critical,high,medium,low"`
		Branch          string `json:"branch,omitempty"`
		EstimateMinutes *int32 `json:"estimate_minutes,omitempty" minimum:"1" doc:"Own estimate in minutes"`
		Parent          string `json:"parent,omitempty" doc:"Parent issue id or key"`
	}
}

type IssueResponse struct {
	Body sqlcgen.WorkIssue
}

type UpdateIssueInput struct {
	ID   string `path:"id"`
	Body struct {
		State           *string           `json:"state,omitempty" enum:"todo,in_progress,in_review,done,cancelled"`
		PrURL           string            `json:"pr_url,omitempty"`
		Priority        *string           `json:"priority,omitempty" enum:"critical,high,medium,low"`
		Kind            *string           `json:"kind,omitempty" enum:"bug,feature,tech_debt,performance,security"`
		EstimateMinutes clearableEstimate `json:"estimate_minutes,omitempty"`
		Parent          clearableParent   `json:"parent,omitempty"`
	}
}

type ListCommentsInput struct {
	IssueID string `path:"id"`
}

type CommentsResponse struct {
	Body struct {
		Comments []sqlcgen.WorkComment `json:"comments"`
	}
}

type CreateCommentInput struct {
	IssueID string `path:"id"`
	Body    struct {
		Author   string   `json:"author" minLength:"1"`
		Body     string   `json:"body" minLength:"1"`
		Mentions []string `json:"mentions,omitempty"`
	}
}

type CommentResponse struct {
	Body sqlcgen.WorkComment
}

type DecisionsResponse struct {
	Body struct {
		Decisions []Decision `json:"decisions"`
	}
}

type CreateDecisionInput struct {
	Body struct {
		IssueID string         `json:"issue_id,omitempty"`
		RunID   string         `json:"run_id,omitempty"`
		Title   string         `json:"title" minLength:"1"`
		Context string         `json:"context,omitempty"`
		Options []string       `json:"options,omitempty"`
		Brief   *DecisionBrief `json:"brief,omitempty"`
		Diagram string         `json:"diagram,omitempty" maxLength:"262144" doc:"Optional self-contained static HTML/CSS/SVG diagram (rendered in a sandboxed iframe with no JavaScript)"`
	}
}

type DecisionResponse struct {
	Body Decision
}

type GetDecisionInput struct {
	ID string `path:"id"`
}

type ResolveDecisionInput struct {
	ID   string `path:"id"`
	Body struct {
		Chosen string `json:"chosen" minLength:"1"`
	}
}

type ListDocsInput struct {
	GroupID string `query:"group_id"`
}

type DocsResponse struct {
	Body struct {
		Docs []sqlcgen.CoreDoc `json:"docs"`
	}
}

type SkillLintResponse struct {
	Body SkillLintReport
}

type UpsertDocInput struct {
	Body struct {
		Path      string `json:"path" minLength:"1"`
		GroupID   string `json:"group_id,omitempty"`
		Storage   string `json:"storage,omitempty"`
		MimeType  string `json:"mime_type,omitempty"`
		SizeBytes int64  `json:"size_bytes,omitempty"`
		R2Key     string `json:"r2_key,omitempty"`
		Body      string `json:"body"`
		Author    string `json:"author,omitempty"`
		Message   string `json:"message,omitempty"`
	}
}

type DocResponse struct {
	Body sqlcgen.CoreDoc
}

type ListDocRevisionsInput struct {
	Path    string    `query:"path" required:"true"`
	Version int32     `query:"version"`
	Before  time.Time `query:"before"`
}

type DocRevisionsResponse struct {
	Body struct {
		Revisions []sqlcgen.CoreDocRevision `json:"revisions"`
	}
}

type RevertDocInput struct {
	Body struct {
		Path    string `json:"path" minLength:"1"`
		Version int32  `json:"version" minimum:"1"`
		Author  string `json:"author,omitempty"`
	}
}

type SkillGroupsResponse struct {
	Body struct {
		Groups []sqlcgen.CoreSkillGroup `json:"groups"`
	}
}

type SkillGroupListResponse struct {
	Body struct {
		Groups   []sqlcgen.CoreSkillGroup            `json:"groups"`
		Projects []sqlcgen.ListSkillGroupProjectsRow `json:"projects" doc:"Projects each group is bound to. A group with none is open to every project."`
	}
}

type UpsertSkillGroupInput struct {
	Body struct {
		ID          string `json:"id" minLength:"1"`
		Name        string `json:"name" minLength:"1"`
		Description string `json:"description,omitempty"`
	}
}

type SkillGroupResponse struct {
	Body sqlcgen.CoreSkillGroup
}

type BindProjectSkillGroupInput struct {
	ProjectID string `path:"id"`
	Body      struct {
		GroupID string `json:"group_id" minLength:"1"`
	}
}

type IntegrationView struct {
	Name            string              `json:"name"`
	Kind            string              `json:"kind"`
	URL             string              `json:"url"`
	BaseURL         string              `json:"base_url"`
	SpecURL         string              `json:"spec_url"`
	SpecFormat      string              `json:"spec_format"`
	AuthJSON        codemode.AuthConfig `json:"auth_json"`
	Origins         []string            `json:"origins"`
	Description     string              `json:"description"`
	SecretName      string              `json:"secret_name"`
	Enabled         bool                `json:"enabled"`
	Builtin         bool                `json:"builtin"`
	Ready           bool                `json:"ready"`
	RequiredSecrets []string            `json:"required_secrets"`
	MissingSecrets  []string            `json:"missing_secrets"`
	UpdatedAt       time.Time           `json:"updated_at"`
}

type IntegrationsResponse struct {
	Body struct {
		Integrations []IntegrationView `json:"integrations"`
	}
}

type UpsertIntegrationInput struct {
	Body struct {
		Name        string               `json:"name" minLength:"1"`
		Kind        string               `json:"kind,omitempty" enum:"openapi,graphql,mcp,api"`
		URL         string               `json:"url" minLength:"1"`
		BaseURL     string               `json:"base_url,omitempty"`
		SpecURL     string               `json:"spec_url,omitempty"`
		SpecFormat  string               `json:"spec_format,omitempty"`
		AuthJSON    *codemode.AuthConfig `json:"auth_json,omitempty"`
		Origins     []string             `json:"origins,omitempty"`
		Description string               `json:"description,omitempty"`
		SecretName  string               `json:"secret_name,omitempty"`
		Enabled     *bool                `json:"enabled,omitempty"`
		AutoDetect  bool                 `json:"auto_detect,omitempty"`
	}
}

type IntegrationResponse struct {
	Body IntegrationView
}

type DeleteIntegrationInput struct {
	Name string `path:"name"`
}

type DeleteIntegrationResponse struct {
	Body struct {
		Name    string `json:"name"`
		Removed bool   `json:"removed"`
	}
}

type DetectIntegrationInput struct {
	Body struct {
		URL string `json:"url" minLength:"1"`
	}
}

type DetectIntegrationResponse struct {
	Body codemode.Detection
}

type SecretsStatusResponse struct {
	Body secrets.Status
}

type AgentsResponse struct {
	Body struct {
		Agents []sqlcgen.ActorsAgent `json:"agents"`
	}
}

type CreateAgentInput struct {
	Body struct {
		Name                string   `json:"name" minLength:"1"`
		Lifecycle           string   `json:"lifecycle,omitempty" enum:"always_on,spawn_per_key"`
		WebhookRule         string   `json:"webhook_rule,omitempty"`
		SandboxMode         string   `json:"sandbox_mode,omitempty"`
		Role                string   `json:"role,omitempty"`
		Provider            string   `json:"provider,omitempty"`
		Model               string   `json:"model,omitempty"`
		RepoRef             string   `json:"repo_ref,omitempty"`
		AllowedIntegrations []string `json:"allowed_integrations,omitempty"`
	}
}

type AgentResponse struct {
	Body sqlcgen.ActorsAgent
}

type DeleteAgentInput struct {
	AgentID string `path:"id"`
}

type DeleteAgentResponse struct {
	Body struct {
		Deleted bool   `json:"deleted"`
		ID      string `json:"id"`
		Name    string `json:"name"`
	}
}

func (s *Server) deleteAgentByID(ctx context.Context, ag sqlcgen.ActorsAgent) error {
	if err := s.PG.DeleteAgent(ctx, ag.ID); err != nil {
		return err
	}
	if s.Sandbox != nil {
		sbxKey := sandboxKeyForAgent(ag)
		shared := false
		if all, err := s.PG.ListAgents(ctx); err == nil {
			for _, other := range all {
				if other.ID != ag.ID && sandboxKeyForAgent(other) == sbxKey {
					shared = true
					break
				}
			}
		} else {
			shared = true
		}
		if !shared {
			s.invalidateSandboxReady(sbxKey)
			go func(key string) {
				sbxCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if sbxProv, ok := s.Sandbox.(*sandbox.SBXProvider); ok {
					_ = sbxProv.Delete(sbxCtx, key)
				} else {
					_ = s.Sandbox.Stop(key)
				}
			}(sbxKey)
		}
	}
	s.emit("agents")
	return nil
}

type UpdateAgentCapabilitiesInput struct {
	AgentID string `path:"id"`
	Body    struct {
		AllowedIntegrations []string `json:"allowed_integrations"`
	}
}

type UpdateAgentInput struct {
	AgentID string `path:"id"`
	Body    struct {
		Provider *string `json:"provider,omitempty"`
		Model    *string `json:"model,omitempty"`
	}
}

type AgentMessagesInput struct {
	AgentID string `path:"id"`
}

type AgentMessagesResponse struct {
	Body struct {
		ThreadID string                  `json:"thread_id"`
		Messages []sqlcgen.ActorsMessage `json:"messages"`
	}
}

type SendAgentMessageInput struct {
	AgentID string `path:"id"`
	Body    struct {
		Content string `json:"content" minLength:"1"`
	}
}

type SendAgentMessageResponse struct {
	Body struct {
		ThreadID string                `json:"thread_id"`
		RunID    string                `json:"run_id"`
		Message  sqlcgen.ActorsMessage `json:"message"`
	}
}

type AgentDiffInput struct {
	AgentID string `path:"id"`
}

type AgentDiffResponse struct {
	Body struct {
		RepoDir string `json:"repo_dir"`
		Branch  string `json:"branch"`
		Status  string `json:"status"`
		Diff    string `json:"diff"`
	}
}

type ListSpansInput struct {
	TraceID string `query:"trace_id"`
	AgentID string `query:"agent_id"`
	Harness string `query:"harness"`
	Machine string `query:"machine"`
	Limit   int    `query:"limit" minimum:"0" maximum:"100"`
}

type SpansResponse struct {
	Body struct {
		Spans []traces.TraceSpan `json:"spans"`
	}
}

type CreateSpanInput struct {
	Body struct {
		SpanID       string         `json:"span_id,omitempty"`
		TraceID      string         `json:"trace_id" minLength:"1"`
		ParentSpanID string         `json:"parent_span_id,omitempty"`
		AgentID      string         `json:"agent_id,omitempty"`
		RunID        string         `json:"run_id,omitempty"`
		Name         string         `json:"name" minLength:"1"`
		Kind         string         `json:"kind,omitempty"`
		Status       string         `json:"status,omitempty"`
		DurationMs   int64          `json:"duration_ms,omitempty"`
		Tokens       int32          `json:"tokens,omitempty"`
		Attributes   map[string]any `json:"attributes,omitempty"`
	}
}

type SpanResponse struct {
	Body sqlcgen.InsertSpanRow
}

type RepositoriesResponse struct {
	Body struct {
		Repositories []sqlcgen.GitRepository `json:"repositories"`
	}
}

type GitOrgsResponse struct {
	Body struct {
		Orgs []sqlcgen.GitOrg `json:"orgs"`
	}
}

type UpsertGitOrgInput struct {
	Body struct {
		Owner      string `json:"owner" minLength:"1"`
		Provider   string `json:"provider,omitempty" enum:"github,artifacts,git"`
		SecretName string `json:"secret_name,omitempty"`
		BaseURL    string `json:"base_url,omitempty"`
	}
}

type GitOrgResponse struct {
	Body sqlcgen.GitOrg
}

type DeleteGitOrgInput struct {
	Owner string `path:"owner"`
}

type DeleteGitOrgResponse struct {
	Body struct {
		Owner   string `json:"owner"`
		Removed bool   `json:"removed"`
	}
}

type RegisterRepositoryInput struct {
	Body struct {
		CloneURL      string `json:"clone_url" minLength:"1"`
		Provider      string `json:"provider,omitempty" enum:"github,artifacts,git"`
		Owner         string `json:"owner,omitempty"`
		Name          string `json:"name,omitempty"`
		DefaultBranch string `json:"default_branch,omitempty"`
		SecretName    string `json:"secret_name,omitempty"`
	}
}

type RepositoryResponse struct {
	Body sqlcgen.GitRepository
}

type DeleteRepositoryInput struct {
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
}

type DeleteRepositoryResponse struct {
	Body struct {
		Owner   string `json:"owner"`
		Repo    string `json:"repo"`
		Removed bool   `json:"removed"`
	}
}

type SyncGitOrgInput struct {
	Owner string `path:"owner"`
}

type SyncGitOrgResponse struct {
	Body struct {
		Owner        string                  `json:"owner"`
		Synced       int                     `json:"synced"`
		Repositories []sqlcgen.GitRepository `json:"repositories"`
	}
}

type RepoTreeEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

type RepoTreeInput struct {
	Owner  string `path:"owner"`
	Repo   string `path:"repo"`
	Path   string `query:"path"`
	Ref    string `query:"ref"`
	Branch string `query:"branch"`
}

type RepoBranchesInput struct {
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
}

type RepoBranchesResponse struct {
	Body struct {
		Owner         string   `json:"owner"`
		Repo          string   `json:"repo"`
		DefaultBranch string   `json:"default_branch"`
		Branches      []string `json:"branches"`
	}
}

type RepoTreeResponse struct {
	Body struct {
		Owner   string          `json:"owner"`
		Repo    string          `json:"repo"`
		Path    string          `json:"path"`
		Entries []RepoTreeEntry `json:"entries"`
	}
}

type RepoFileInput struct {
	Owner  string `path:"owner"`
	Repo   string `path:"repo"`
	Path   string `query:"path" required:"true"`
	Ref    string `query:"ref"`
	Branch string `query:"branch"`
}

type RepoFileResponse struct {
	Body struct {
		Owner   string `json:"owner"`
		Repo    string `json:"repo"`
		Path    string `json:"path"`
		Size    int64  `json:"size"`
		Content string `json:"content"`
	}
}

type RepoPullsInput struct {
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
}

type PullsResponse struct {
	Body struct {
		Pulls []PullRequestView `json:"pulls"`
	}
}

type BoardsResponse struct {
	Body struct {
		Boards []BoardSummary `json:"boards"`
	}
}

type CreateBoardInput struct {
	Body struct {
		Title              string `json:"title" minLength:"1"`
		IssueKey           string `json:"issue_key,omitempty"`
		CoordinatorAgentID string `json:"coordinator_agent_id,omitempty"`
		Model              string `json:"model,omitempty"`
		RepoRef            string `json:"repo_ref,omitempty"`
		InitialPrompt      string `json:"initial_prompt,omitempty"`
		IncludeMonitor     bool   `json:"include_monitor,omitempty"`
	}
}

type BoardIDInput struct {
	BoardID string `path:"id"`
}

type BoardDetailResponse struct {
	Body BoardDetail
}

type BoardResponse struct {
	Body sqlcgen.ActorsBoard
}

type CreateBoardPostInput struct {
	BoardID string `path:"id"`
	Body    struct {
		SenderName string `json:"sender_name,omitempty"`
		Body       string `json:"body" minLength:"1"`
	}
}

type BoardPostResponse struct {
	Body PostToBoardResult
}

type AddBoardMemberInput struct {
	BoardID string `path:"id"`
	Body    struct {
		RosterName string `json:"roster_name" minLength:"1"`
		AgentID    string `json:"agent_id,omitempty"`
		Role       string `json:"role,omitempty"`
		Model      string `json:"model,omitempty"`
		RepoRef    string `json:"repo_ref,omitempty"`
		Brief      string `json:"brief,omitempty"`
		SenderName string `json:"sender_name,omitempty"`
	}
}

type AddBoardMemberResponse struct {
	Body struct {
		Member BoardMemberView          `json:"member"`
		Post   *sqlcgen.ActorsBoardPost `json:"post,omitempty"`
		Woken  []string                 `json:"woken"`
	}
}

type KillBoardMemberInput struct {
	BoardID    string `path:"id"`
	RosterName string `path:"name"`
}

type KillBoardMemberResponse struct {
	Body sqlcgen.ActorsBoardMember
}

type PromoteThreadBoardInput struct {
	ThreadID string `path:"id"`
	Body     struct {
		Title    string `json:"title,omitempty"`
		IssueKey string `json:"issue_key,omitempty"`
	}
}

type ThreadMessagesInput struct {
	ThreadID string `path:"id"`
}

type SendThreadMessageInput struct {
	ThreadID string `path:"id"`
	Body     struct {
		Content string `json:"content" minLength:"1"`
	}
}

func isRepoNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"not connected",
		"not found",
		"does not exist",
		"unknown repository",
		"status 404",
		"http 404",
		"(404)",
		" 404",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (s *Server) NewHumaAPI(mux *http.ServeMux) huma.API {
	cfg := huma.DefaultConfig("Flockr API", "1.0.0")
	api := humago.New(mux, cfg)

	huma.Get(api, "/api/v1/projects", func(ctx context.Context, _ *struct{}) (*ProjectsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListProjects(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &ProjectsResponse{}
		out.Body.Projects = items
		return out, nil
	})

	huma.Post(api, "/api/v1/projects", func(ctx context.Context, in *CreateProjectInput) (*ProjectResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		item, err := s.PG.CreateProject(ctx, sqlcgen.CreateProjectParams{
			ID:      uuid.NewString(),
			Key:     in.Body.Key,
			Name:    in.Body.Name,
			RepoRef: in.Body.RepoRef,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		_ = s.PG.BindProjectSkillGroup(ctx, sqlcgen.BindProjectSkillGroupParams{
			ProjectID: item.ID,
			GroupID:   "global",
		})
		return &ProjectResponse{Body: item}, nil
	})

	huma.Post(api, "/api/v1/projects/{id}/skill-groups", func(ctx context.Context, in *BindProjectSkillGroupInput) (*SkillGroupsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		if err := s.PG.BindProjectSkillGroup(ctx, sqlcgen.BindProjectSkillGroupParams{
			ProjectID: in.ProjectID,
			GroupID:   in.Body.GroupID,
		}); err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		groups, err := s.PG.ListProjectSkillGroups(ctx, in.ProjectID)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &SkillGroupsResponse{}
		out.Body.Groups = groups
		return out, nil
	})

	huma.Get(api, "/api/v1/issues", func(ctx context.Context, in *ListIssuesInput) (*IssuesResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, truncated, err := s.listIssues(ctx, issueFilter{Project: in.Project, State: in.State, Priority: in.Priority, Kind: in.Kind, Parent: in.Parent, Limit: in.Limit})
		if err != nil {
			return nil, err
		}
		out := &IssuesResponse{}
		out.Body.Issues = items
		out.Body.Truncated = truncated
		return out, nil
	})

	huma.Post(api, "/api/v1/issues", func(ctx context.Context, in *CreateIssueInput) (*IssueResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		parentID, err := s.resolveParentIssue(ctx, in.Body.Parent)
		if err != nil {
			return nil, err
		}
		item, err := s.PG.CreateIssue(ctx, sqlcgen.CreateIssueParams{
			ID:              uuid.NewString(),
			Key:             in.Body.Key,
			ProjectID:       in.Body.ProjectID,
			Title:           in.Body.Title,
			Body:            in.Body.Body,
			Kind:            in.Body.Kind,
			State:           "todo",
			Priority:        in.Body.Priority,
			Branch:          in.Body.Branch,
			EstimateMinutes: in.Body.EstimateMinutes,
			ParentID:        parentID,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &IssueResponse{Body: item}, nil
	})

	huma.Patch(api, "/api/v1/issues/{id}", func(ctx context.Context, in *UpdateIssueInput) (*IssueResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		idOrKey := strings.TrimSpace(in.ID)
		if idOrKey == "" {
			return nil, huma.Error400BadRequest("missing issue id or key")
		}
		body := in.Body
		prURL := strings.TrimSpace(body.PrURL)
		if body.State == nil && prURL == "" && body.Priority == nil && body.Kind == nil && !body.EstimateMinutes.Set && !body.Parent.Set {
			return nil, huma.Error400BadRequest("nothing to update")
		}
		params := sqlcgen.UpdateIssueParams{
			IDOrKey:         idOrKey,
			State:           body.State,
			PrUrl:           &prURL,
			Priority:        body.Priority,
			Kind:            body.Kind,
			SetEstimate:     body.EstimateMinutes.Set,
			EstimateMinutes: body.EstimateMinutes.Value,
			SetParent:       body.Parent.Set,
		}
		if body.Parent.Value != nil {
			parentID, err := s.resolveParentIssue(ctx, *body.Parent.Value)
			if err != nil {
				return nil, err
			}
			params.ParentID = parentID
		}
		item, err := s.PG.UpdateIssue(ctx, params)
		if err != nil {
			return nil, issueWriteError(err)
		}
		return &IssueResponse{Body: item}, nil
	})

	huma.Get(api, "/api/v1/issues/{id}/comments", func(ctx context.Context, in *ListCommentsInput) (*CommentsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListIssueComments(ctx, in.IssueID)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &CommentsResponse{}
		out.Body.Comments = items
		return out, nil
	})

	huma.Post(api, "/api/v1/issues/{id}/comments", func(ctx context.Context, in *CreateCommentInput) (*CommentResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		mentions, _ := json.Marshal(in.Body.Mentions)
		if len(mentions) == 0 {
			mentions = []byte("[]")
		}
		item, err := s.PG.CreateIssueComment(ctx, sqlcgen.CreateIssueCommentParams{
			ID:       uuid.NewString(),
			IssueID:  in.IssueID,
			Author:   in.Body.Author,
			Body:     in.Body.Body,
			Mentions: mentions,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &CommentResponse{Body: item}, nil
	})

	huma.Get(api, "/api/v1/decisions", func(ctx context.Context, _ *struct{}) (*DecisionsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListOpenDecisions(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &DecisionsResponse{}
		out.Body.Decisions = toDecisions(items)
		return out, nil
	})

	huma.Post(api, "/api/v1/decisions", func(ctx context.Context, in *CreateDecisionInput) (*DecisionResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		item, err := s.createDecision(ctx, in.Body.IssueID, in.Body.RunID, in.Body.Title, in.Body.Context, in.Body.Options, in.Body.Brief, in.Body.Diagram)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &DecisionResponse{Body: toDecision(item)}, nil
	})

	huma.Get(api, "/api/v1/decisions/{id}", func(ctx context.Context, in *GetDecisionInput) (*DecisionResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		item, err := s.getDecision(ctx, in.ID)
		if errors.Is(err, errDecisionNotFound) {
			return nil, huma.Error404NotFound(err.Error())
		}
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		return &DecisionResponse{Body: toDecision(item)}, nil
	})

	huma.Post(api, "/api/v1/decisions/{id}/resolve", func(ctx context.Context, in *ResolveDecisionInput) (*DecisionResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		existing, err := s.getDecision(ctx, in.ID)
		if errors.Is(err, errDecisionNotFound) {
			return nil, huma.Error404NotFound(err.Error())
		}
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		item, err := s.PG.ResolveDecision(ctx, sqlcgen.ResolveDecisionParams{
			ID:     existing.ID,
			Chosen: in.Body.Chosen,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		s.emit("decisions")
		if item.RunID != nil && *item.RunID != "" {
			if origRun, rerr := s.PG.GetRun(ctx, *item.RunID); rerr == nil {
				if ag, aerr := s.PG.GetAgent(ctx, origRun.AgentID); aerr == nil {
					wakePrompt := fmt.Sprintf("[Decision Inbox Resolved] \"%s\" -> The user chose: %q. Continue your work based on this decision.", item.Title, item.Chosen)
					wakeRunID := uuid.NewString()
					_, _ = s.PG.CreateRun(ctx, sqlcgen.CreateRunParams{
						RequestID: wakeRunID,
						AgentID:   ag.ID,
						ThreadID:  origRun.ThreadID,
						Prompt:    wakePrompt,
						Status:    "running",
					})
					_, _ = s.PG.InsertMessage(ctx, sqlcgen.InsertMessageParams{
						ThreadID:  origRun.ThreadID,
						RunID:     &wakeRunID,
						Role:      "user",
						Content:   wakePrompt,
						ToolCalls: []byte("[]"),
					})
					s.startAgentTurn(ag, origRun.ThreadID, wakeRunID, wakePrompt)
				}
			}
		}
		return &DecisionResponse{Body: toDecision(item)}, nil
	})

	huma.Get(api, "/api/v1/docs", func(ctx context.Context, in *ListDocsInput) (*DocsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		var (
			items []sqlcgen.CoreDoc
			err   error
		)
		if strings.TrimSpace(in.GroupID) != "" {
			items, err = s.PG.ListDocsByGroup(ctx, strings.TrimSpace(in.GroupID))
		} else {
			items, err = s.PG.ListDocs(ctx)
		}
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &DocsResponse{}
		out.Body.Docs = items
		return out, nil
	})

	huma.Post(api, "/api/v1/docs", func(ctx context.Context, in *UpsertDocInput) (*DocResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		groupID := strings.TrimSpace(in.Body.GroupID)
		storage := strings.TrimSpace(in.Body.Storage)
		if storage == "" {
			storage = "postgres"
		}
		mimeType := strings.TrimSpace(in.Body.MimeType)
		if mimeType == "" {
			mimeType = "text/markdown"
		}
		sizeBytes := in.Body.SizeBytes
		if sizeBytes == 0 {
			sizeBytes = int64(len(in.Body.Body))
		}
		author := strings.TrimSpace(in.Body.Author)
		if author == "" {
			author = "simon"
		}
		doc, err := docs.Write(ctx, s.PGPool, sqlcgen.UpsertDocParams{
			Path:      in.Body.Path,
			GroupID:   groupID,
			Storage:   storage,
			MimeType:  mimeType,
			SizeBytes: sizeBytes,
			R2Key:     in.Body.R2Key,
			Body:      in.Body.Body,
			UpdatedBy: author,
		}, in.Body.Message)
		if errors.Is(err, docs.ErrSkillLocked) {
			return nil, huma.Error403Forbidden(err.Error())
		}
		if errors.Is(err, docs.ErrBadPublish) {
			return nil, huma.Error400BadRequest(err.Error())
		}
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		s.emit("docs")
		return &DocResponse{Body: doc}, nil
	})

	huma.Get(api, "/api/v1/docs/lint", func(ctx context.Context, _ *struct{}) (*SkillLintResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListDocs(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		return &SkillLintResponse{Body: LintSkillDocs(items)}, nil
	})

	huma.Get(api, "/api/v1/docs/revisions", func(ctx context.Context, in *ListDocRevisionsInput) (*DocRevisionsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		p := strings.TrimPrefix(strings.TrimSpace(in.Path), "/")
		var revs []sqlcgen.CoreDocRevision
		var err error
		if in.Version > 0 || !in.Before.IsZero() {
			revs, err = s.PG.FindDocRevision(ctx, sqlcgen.FindDocRevisionParams{Path: p, Version: in.Version, Before: in.Before})
		} else {
			revs, err = s.PG.ListDocRevisions(ctx, p)
		}
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &DocRevisionsResponse{}
		out.Body.Revisions = revs
		return out, nil
	})

	huma.Post(api, "/api/v1/docs/revert", func(ctx context.Context, in *RevertDocInput) (*DocResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		p := strings.TrimPrefix(strings.TrimSpace(in.Body.Path), "/")
		cur, err := s.PG.GetDoc(ctx, p)
		if err != nil {
			return nil, huma.Error404NotFound("document not found")
		}
		revs, err := s.PG.ListDocRevisions(ctx, p)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		var target *sqlcgen.CoreDocRevision
		for i := range revs {
			if revs[i].Version == in.Body.Version {
				target = &revs[i]
				break
			}
		}
		if target == nil {
			return nil, huma.Error404NotFound("revision not found")
		}
		author := strings.TrimSpace(in.Body.Author)
		if author == "" {
			author = "simon"
		}
		doc, err := docs.Write(ctx, s.PGPool, sqlcgen.UpsertDocParams{
			Path:      cur.Path,
			GroupID:   cur.GroupID,
			Storage:   cur.Storage,
			MimeType:  cur.MimeType,
			SizeBytes: int64(len(target.Body)),
			R2Key:     cur.R2Key,
			Body:      target.Body,
			UpdatedBy: author,
		}, fmt.Sprintf("Reverted to v%d", in.Body.Version))
		if errors.Is(err, docs.ErrSkillLocked) {
			return nil, huma.Error403Forbidden(err.Error())
		}
		if errors.Is(err, docs.ErrBadPublish) {
			return nil, huma.Error400BadRequest(err.Error())
		}
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		s.emit("docs")
		return &DocResponse{Body: doc}, nil
	})

	huma.Get(api, "/api/v1/skill-groups", func(ctx context.Context, _ *struct{}) (*SkillGroupListResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListSkillGroups(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		projects, err := s.PG.ListSkillGroupProjects(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &SkillGroupListResponse{}
		out.Body.Groups = items
		out.Body.Projects = projects
		return out, nil
	})

	huma.Post(api, "/api/v1/skill-groups", func(ctx context.Context, in *UpsertSkillGroupInput) (*SkillGroupResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		item, err := s.PG.UpsertSkillGroup(ctx, sqlcgen.UpsertSkillGroupParams{
			ID:          strings.TrimSpace(in.Body.ID),
			Name:        strings.TrimSpace(in.Body.Name),
			Description: in.Body.Description,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &SkillGroupResponse{Body: item}, nil
	})

	huma.Get(api, "/api/v1/integrations", func(ctx context.Context, _ *struct{}) (*IntegrationsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		s.ensureDefaultIntegrations(ctx)
		items, err := s.PG.ListIntegrations(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &IntegrationsResponse{}
		out.Body.Integrations = make([]IntegrationView, 0, len(items))
		for _, it := range items {
			out.Body.Integrations = append(out.Body.Integrations, s.integrationView(it))
		}
		return out, nil
	})

	huma.Post(api, "/api/v1/integrations/detect", func(ctx context.Context, in *DetectIntegrationInput) (*DetectIntegrationResponse, error) {
		det, err := codemode.DetectIntegration(ctx, nil, strings.TrimSpace(in.Body.URL))
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &DetectIntegrationResponse{Body: det}, nil
	})

	huma.Post(api, "/api/v1/integrations", func(ctx context.Context, in *UpsertIntegrationInput) (*IntegrationResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		kind := strings.ToLower(strings.TrimSpace(in.Body.Kind))
		if kind == "api" {
			kind = "openapi"
		}
		rawURL := strings.TrimSpace(in.Body.URL)
		baseURL := strings.TrimSpace(in.Body.BaseURL)
		specURL := strings.TrimSpace(in.Body.SpecURL)
		specFormat := strings.TrimSpace(in.Body.SpecFormat)
		desc := strings.TrimSpace(in.Body.Description)

		if (in.Body.AutoDetect || kind == "") && !codemode.IsTemplated(rawURL) {
			if det, err := codemode.DetectIntegration(ctx, nil, rawURL); err == nil {
				if kind == "" {
					kind = det.Kind
				}
				if baseURL == "" {
					baseURL = det.URL
				}
				if specURL == "" {
					specURL = det.SpecURL
				}
				if specFormat == "" {
					specFormat = det.SpecFormat
				}
				if desc == "" {
					desc = det.Description
				}
			} else if kind == "" {
				return nil, huma.Error400BadRequest(err.Error())
			}
		}
		if kind == "" {
			kind = "openapi"
		}
		if baseURL == "" {
			baseURL = rawURL
		}
		if specFormat == "" {
			specFormat = kind
		}
		var auth codemode.AuthConfig
		if in.Body.AuthJSON != nil {
			auth = codemode.NormalizeAuth(*in.Body.AuthJSON, in.Body.SecretName)
		} else {
			auth = codemode.NormalizeAuth(codemode.AuthConfig{}, in.Body.SecretName)
		}
		enabled := true
		if in.Body.Enabled != nil {
			enabled = *in.Body.Enabled
		}
		cfg := codemode.ConnectorConfig{
			Name:        strings.ToLower(strings.TrimSpace(in.Body.Name)),
			Kind:        kind,
			URL:         baseURL,
			BaseURL:     baseURL,
			SpecURL:     specURL,
			SpecFormat:  specFormat,
			Auth:        auth,
			Origins:     in.Body.Origins,
			Description: desc,
			SecretName:  strings.TrimSpace(in.Body.SecretName),
			Enabled:     enabled,
		}
		item, err := s.PG.UpsertIntegration(ctx, connectorConfigToUpsertParams(cfg))
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		invalidateIntegrationCache()
		return &IntegrationResponse{Body: s.integrationView(item)}, nil
	})

	huma.Delete(api, "/api/v1/integrations/{name}", func(ctx context.Context, in *DeleteIntegrationInput) (*DeleteIntegrationResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		name := strings.ToLower(strings.TrimSpace(in.Name))
		if err := s.PG.DeleteIntegration(ctx, name); err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		invalidateIntegrationCache()
		out := &DeleteIntegrationResponse{}
		out.Body.Name = name
		out.Body.Removed = true
		return out, nil
	})

	huma.Get(api, "/api/v1/secrets", func(ctx context.Context, _ *struct{}) (*SecretsStatusResponse, error) {
		if s.Secrets == nil {
			return &SecretsStatusResponse{Body: secrets.Status{Names: []string{}, Source: "unconfigured"}}, nil
		}
		return &SecretsStatusResponse{Body: s.Secrets.Status()}, nil
	})

	huma.Post(api, "/api/v1/secrets/sync", func(ctx context.Context, _ *struct{}) (*SecretsStatusResponse, error) {
		if s.Secrets == nil {
			return nil, huma.Error503ServiceUnavailable("secrets store is not configured")
		}
		st, err := s.Secrets.Sync(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		s.syncBuiltinIntegrationAvailability(ctx)
		return &SecretsStatusResponse{Body: st}, nil
	})

	huma.Get(api, "/api/v1/agents", func(ctx context.Context, _ *struct{}) (*AgentsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListAgents(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &AgentsResponse{}
		out.Body.Agents = items
		return out, nil
	})

	huma.Post(api, "/api/v1/agents", func(ctx context.Context, in *CreateAgentInput) (*AgentResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		lifecycle := in.Body.Lifecycle
		if lifecycle == "" {
			lifecycle = "always_on"
		}
		sandboxMode := in.Body.SandboxMode
		if sandboxMode == "" {
			sandboxMode = "lazy"
		}
		provider := in.Body.Provider
		if provider == "" {
			provider = "pi"
		}
		model := strings.TrimSpace(in.Body.Model)
		if model == "" {
			fallback, ok := defaultModelForProvider(provider)
			if !ok {
				return nil, huma.Error400BadRequest("model is required")
			}
			model = fallback
		}
		allowedList := defaultAllowedIntegrations(sandboxMode, in.Body.RepoRef, in.Body.AllowedIntegrations)
		allowed, _ := json.Marshal(allowedList)
		if len(allowed) == 0 {
			allowed = []byte("[]")
		}
		item, err := s.PG.CreateAgent(ctx, sqlcgen.CreateAgentParams{
			ID:                  uuid.NewString(),
			Name:                strings.TrimSpace(in.Body.Name),
			Lifecycle:           lifecycle,
			WebhookRule:         in.Body.WebhookRule,
			SandboxMode:         sandboxMode,
			Role:                in.Body.Role,
			Provider:            provider,
			Model:               model,
			RepoRef:             in.Body.RepoRef,
			AllowedIntegrations: allowed,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		s.emit("agents")
		return &AgentResponse{Body: item}, nil
	})

	huma.Delete(api, "/api/v1/agents/{id}", func(ctx context.Context, in *DeleteAgentInput) (*DeleteAgentResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		ag, err := s.PG.GetAgent(ctx, in.AgentID)
		if err != nil {
			return nil, huma.Error404NotFound("agent not found")
		}
		if err := s.deleteAgentByID(ctx, ag); err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &DeleteAgentResponse{}
		out.Body.Deleted = true
		out.Body.ID = ag.ID
		out.Body.Name = ag.Name
		return out, nil
	})

	huma.Patch(api, "/api/v1/agents/{id}", func(ctx context.Context, in *UpdateAgentInput) (*AgentResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		ag, err := s.PG.GetAgent(ctx, in.AgentID)
		if err != nil {
			return nil, huma.Error404NotFound("agent not found")
		}
		provider := ag.Provider
		model := ag.Model
		if in.Body.Provider != nil {
			nextProvider := strings.TrimSpace(*in.Body.Provider)
			if nextProvider == "" {
				return nil, huma.Error400BadRequest("provider cannot be empty")
			}
			provider = nextProvider
		}
		if in.Body.Model != nil {
			nextModel := strings.TrimSpace(*in.Body.Model)
			if nextModel == "" {
				return nil, huma.Error400BadRequest("model cannot be empty")
			}
			model = nextModel
		}
		item, err := s.PG.UpdateAgentConfig(ctx, sqlcgen.UpdateAgentConfigParams{
			ID:       ag.ID,
			Provider: provider,
			Model:    model,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		s.emit("agents")
		return &AgentResponse{Body: item}, nil
	})

	huma.Patch(api, "/api/v1/agents/{id}/capabilities", func(ctx context.Context, in *UpdateAgentCapabilitiesInput) (*AgentResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		raw, _ := json.Marshal(in.Body.AllowedIntegrations)
		if len(raw) == 0 {
			raw = []byte("[]")
		}
		item, err := s.PG.UpdateAgentAllowedIntegrations(ctx, sqlcgen.UpdateAgentAllowedIntegrationsParams{
			ID:                  in.AgentID,
			AllowedIntegrations: raw,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		s.emit("agents")
		return &AgentResponse{Body: item}, nil
	})

	ensureThread := func(ctx context.Context, agentID string) (string, error) {
		threads, err := s.PG.ListAgentThreads(ctx, agentID)
		if err != nil {
			return "", err
		}
		for i := len(threads) - 1; i >= 0; i-- {
			if strings.TrimSpace(threads[i].IssueKey) == "" {
				return threads[i].ID, nil
			}
		}
		if len(threads) > 0 {
			return threads[len(threads)-1].ID, nil
		}
		t, err := s.PG.CreateThread(ctx, sqlcgen.CreateThreadParams{
			ID:           uuid.NewString(),
			AgentID:      agentID,
			IssueKey:     "",
			Title:        "Main",
			AcpSessionID: "",
		})
		if err != nil {
			return "", err
		}
		return t.ID, nil
	}

	huma.Get(api, "/api/v1/agents/{id}/messages", func(ctx context.Context, in *AgentMessagesInput) (*AgentMessagesResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		tid, err := ensureThread(ctx, in.AgentID)
		if err != nil {
			return nil, huma.Error404NotFound(err.Error())
		}
		msgs, err := s.PG.ListThreadMessages(ctx, tid)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &AgentMessagesResponse{}
		out.Body.ThreadID = tid
		out.Body.Messages = msgs
		return out, nil
	})

	huma.Post(api, "/api/v1/agents/{id}/messages", func(ctx context.Context, in *SendAgentMessageInput) (*SendAgentMessageResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		ag, err := s.PG.GetAgent(ctx, in.AgentID)
		if err != nil {
			return nil, huma.Error404NotFound("agent not found")
		}
		tid, err := ensureThread(ctx, ag.ID)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		runID := uuid.NewString()
		_, err = s.PG.CreateRun(ctx, sqlcgen.CreateRunParams{
			RequestID: runID,
			AgentID:   ag.ID,
			ThreadID:  tid,
			Prompt:    in.Body.Content,
			Status:    "running",
		})
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		msg, err := s.PG.InsertMessage(ctx, sqlcgen.InsertMessageParams{
			ThreadID:   tid,
			RunID:      &runID,
			Role:       "user",
			Content:    in.Body.Content,
			ToolCalls:  []byte("[]"),
			ToolCallID: "",
			Tokens:     0,
		})
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}

		s.startAgentTurn(ag, tid, runID, in.Body.Content)

		out := &SendAgentMessageResponse{}
		out.Body.ThreadID = tid
		out.Body.RunID = runID
		out.Body.Message = msg
		return out, nil
	})

	huma.Get(api, "/api/v1/agents/{id}/diff", func(ctx context.Context, in *AgentDiffInput) (*AgentDiffResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		if s.Sandbox == nil {
			return nil, huma.Error503ServiceUnavailable("sandbox provider is not configured")
		}
		ag, err := s.PG.GetAgent(ctx, in.AgentID)
		if err != nil {
			return nil, huma.Error404NotFound("agent not found")
		}
		repoName := repoNameForAgent(ag)
		cmd := fmt.Sprintf(`DIR="/workspace/%s"; if [ ! -d "$DIR/.git" ]; then DIR=$(find /workspace -maxdepth 2 -name .git -printf '%%h\n' 2>/dev/null | head -n 1); fi; if [ -z "$DIR" ]; then echo "__NO_REPO__"; exit 0; fi; echo "__DIR__$DIR"; BR=$(git -C "$DIR" rev-parse --abbrev-ref HEAD 2>/dev/null); echo "__BRANCH__$BR"; echo "__STATUS__"; ST=$(git -C "$DIR" status --short 2>/dev/null); if [ -n "$ST" ]; then echo "$ST"; else git -C "$DIR" diff --stat main...HEAD 2>/dev/null; fi; echo "__DIFF__"; DF=$(git -C "$DIR" diff HEAD 2>/dev/null); if [ -n "$DF" ]; then echo "$DF"; else git -C "$DIR" diff main...HEAD 2>/dev/null; fi`, repoName)
		res, err := s.Sandbox.Exec(ctx, sandboxKeyForAgent(ag), "", cmd, 20*time.Second)
		if err != nil {
			return nil, huma.Error502BadGateway(err.Error())
		}
		out := &AgentDiffResponse{}
		raw := res.Stdout
		if strings.Contains(raw, "__NO_REPO__") {
			return out, nil
		}
		if i := strings.Index(raw, "__DIR__"); i >= 0 {
			rest := raw[i+7:]
			if nl := strings.Index(rest, "\n"); nl >= 0 {
				out.Body.RepoDir = strings.TrimSpace(rest[:nl])
			}
		}
		if i := strings.Index(raw, "__BRANCH__"); i >= 0 {
			rest := raw[i+10:]
			if nl := strings.Index(rest, "\n"); nl >= 0 {
				out.Body.Branch = strings.TrimSpace(rest[:nl])
			}
		}
		if si := strings.Index(raw, "__STATUS__\n"); si >= 0 {
			rest := raw[si+11:]
			if di := strings.Index(rest, "__DIFF__\n"); di >= 0 {
				out.Body.Status = strings.TrimSpace(rest[:di])
				out.Body.Diff = strings.TrimRight(rest[di+9:], "\n")
			}
		}
		return out, nil
	})

	s.registerTraceRoutes(api)

	huma.Post(api, "/api/v1/spans", func(ctx context.Context, in *CreateSpanInput) (*SpanResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		spanID := strings.TrimSpace(in.Body.SpanID)
		if spanID == "" {
			spanID = uuid.NewString()
		}
		kind := strings.TrimSpace(in.Body.Kind)
		if kind == "" {
			kind = "internal"
		}
		status := strings.TrimSpace(in.Body.Status)
		if status == "" {
			status = "ok"
		}
		attrs, _ := json.Marshal(in.Body.Attributes)
		if len(attrs) == 0 {
			attrs = []byte("{}")
		}
		var agentID, runID *string
		if in.Body.AgentID != "" {
			v := in.Body.AgentID
			agentID = &v
		}
		if in.Body.RunID != "" {
			v := in.Body.RunID
			runID = &v
		}
		item, err := s.PG.InsertSpan(ctx, sqlcgen.InsertSpanParams{
			SpanID:       spanID,
			TraceID:      in.Body.TraceID,
			ParentSpanID: in.Body.ParentSpanID,
			AgentID:      agentID,
			RunID:        runID,
			Name:         in.Body.Name,
			Kind:         kind,
			Status:       status,
			DurationMs:   in.Body.DurationMs,
			Tokens:       in.Body.Tokens,
			Attributes:   attrs,
			StartedAt:    time.Now().UTC(),
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &SpanResponse{Body: item}, nil
	})

	huma.Get(api, "/api/v1/git/orgs", func(ctx context.Context, _ *struct{}) (*GitOrgsResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListGitOrgs(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &GitOrgsResponse{}
		out.Body.Orgs = items
		return out, nil
	})

	huma.Post(api, "/api/v1/git/orgs", func(ctx context.Context, in *UpsertGitOrgInput) (*GitOrgResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		prov := strings.ToLower(strings.TrimSpace(in.Body.Provider))
		if prov == "" {
			prov = "github"
		}
		baseURL := strings.TrimRight(strings.TrimSpace(in.Body.BaseURL), "/")
		if baseURL != "" {
			u, err := url.Parse(baseURL)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return nil, huma.Error400BadRequest("base_url must be a valid http(s) URL")
			}
			baseURL = sanitizeGitURL(baseURL)
		}
		item, err := s.PG.UpsertGitOrg(ctx, sqlcgen.UpsertGitOrgParams{
			Owner:      strings.TrimSpace(in.Body.Owner),
			Provider:   prov,
			SecretName: strings.TrimSpace(in.Body.SecretName),
			BaseUrl:    baseURL,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &GitOrgResponse{Body: item}, nil
	})

	huma.Delete(api, "/api/v1/git/orgs/{owner}", func(ctx context.Context, in *DeleteGitOrgInput) (*DeleteGitOrgResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		owner := strings.TrimSpace(in.Owner)
		if err := s.PG.DeleteGitOrg(ctx, owner); err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &DeleteGitOrgResponse{}
		out.Body.Owner = owner
		out.Body.Removed = true
		return out, nil
	})

	huma.Post(api, "/api/v1/git/orgs/{owner}/sync", func(ctx context.Context, in *SyncGitOrgInput) (*SyncGitOrgResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		org, err := s.PG.GetGitOrg(ctx, strings.TrimSpace(in.Owner))
		if err != nil {
			return nil, huma.Error404NotFound("git org not found")
		}
		if org.Provider == "artifacts" {
			ac := s.newArtifactsClient("", org.SecretName)
			repos, err := ac.ListRepos(ctx, org.Owner)
			if err != nil {
				return nil, huma.Error502BadGateway(err.Error())
			}
			synced := make([]sqlcgen.GitRepository, 0, len(repos))
			for _, r := range repos {
				branch := r.DefaultBranch
				if branch == "" {
					branch = "main"
				}
				cloneURL := r.Remote
				if cloneURL == "" {
					cloneURL = ac.RemoteURL(org.Owner, r.Name)
				}
				saved, uerr := s.PG.UpsertRepository(ctx, sqlcgen.UpsertRepositoryParams{
					Ref:           fmt.Sprintf("artifacts:%s/%s", org.Owner, r.Name),
					Provider:      "artifacts",
					Owner:         org.Owner,
					Name:          r.Name,
					DefaultBranch: branch,
					CloneUrl:      sanitizeGitURL(cloneURL),
					SecretName:    org.SecretName,
				})
				if uerr == nil {
					synced = append(synced, saved)
				}
			}
			out := &SyncGitOrgResponse{}
			out.Body.Owner = org.Owner
			out.Body.Synced = len(synced)
			out.Body.Repositories = synced
			return out, nil
		}
		if org.Provider != "github" {
			return nil, huma.Error400BadRequest("sync currently supports github and artifacts orgs")
		}
		token := s.resolveSecretValue(org.SecretName)
		if token == "" {
			return nil, huma.Error400BadRequest("secret " + org.SecretName + " is not synced in Infisical store")
		}
		ghBase := strings.TrimRight(strings.TrimSpace(s.githubAPIBase), "/")
		if ghBase == "" {
			ghBase = "https://api.github.com"
		}
		type ghRepoItem struct {
			Name          string `json:"name"`
			DefaultBranch string `json:"default_branch"`
			CloneURL      string `json:"clone_url"`
			Owner         struct {
				Login string `json:"login"`
			} `json:"owner"`
		}
		var ghRepos []ghRepoItem
		client := &http.Client{Timeout: 15 * time.Second}
		for page := 1; page <= 50; page++ {
			endpoint := fmt.Sprintf("%s/user/repos?per_page=100&page=%d&affiliation=owner,organization_member", ghBase, page)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return nil, huma.Error500InternalServerError(err.Error())
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Accept", "application/vnd.github+json")
			resp, err := client.Do(req)
			if err != nil {
				return nil, huma.Error502BadGateway(err.Error())
			}
			if resp.StatusCode >= 300 {
				resp.Body.Close()
				return nil, huma.Error502BadGateway(fmt.Sprintf("github api returned %d", resp.StatusCode))
			}
			var pageRepos []ghRepoItem
			decErr := json.NewDecoder(resp.Body).Decode(&pageRepos)
			resp.Body.Close()
			if decErr != nil {
				return nil, huma.Error502BadGateway(decErr.Error())
			}
			ghRepos = append(ghRepos, pageRepos...)
			if len(pageRepos) < 100 {
				break
			}
		}
		var synced []sqlcgen.GitRepository
		for _, r := range ghRepos {
			if !strings.EqualFold(r.Owner.Login, org.Owner) {
				continue
			}
			branch := r.DefaultBranch
			if branch == "" {
				branch = "main"
			}
			saved, uerr := s.PG.UpsertRepository(ctx, sqlcgen.UpsertRepositoryParams{
				Ref:           fmt.Sprintf("github:%s/%s", r.Owner.Login, r.Name),
				Provider:      "github",
				Owner:         r.Owner.Login,
				Name:          r.Name,
				DefaultBranch: branch,
				CloneUrl:      sanitizeGitURL(r.CloneURL),
				SecretName:    org.SecretName,
			})
			if uerr == nil {
				synced = append(synced, saved)
			}
		}
		out := &SyncGitOrgResponse{}
		out.Body.Owner = org.Owner
		out.Body.Synced = len(synced)
		out.Body.Repositories = synced
		return out, nil
	})

	huma.Get(api, "/api/v1/repos", func(ctx context.Context, _ *struct{}) (*RepositoriesResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.PG.ListRepositories(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &RepositoriesResponse{}
		out.Body.Repositories = items
		return out, nil
	})

	huma.Post(api, "/api/v1/repos", func(ctx context.Context, in *RegisterRepositoryInput) (*RepositoryResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		rawURL := strings.TrimSpace(in.Body.CloneURL)
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, huma.Error400BadRequest("clone_url must be a valid http(s) git URL")
		}
		cleanURL := sanitizeGitURL(rawURL)
		spec := parseRepoRefSpec(cleanURL)
		provider := strings.ToLower(strings.TrimSpace(in.Body.Provider))
		if provider == "" {
			provider = spec.Provider
		}
		if provider == "" {
			provider = "git"
		}
		owner := strings.TrimSpace(in.Body.Owner)
		if owner == "" {
			owner = spec.Owner
		}
		if owner == "" {
			owner = u.Hostname()
		}
		name := strings.TrimSuffix(strings.TrimSpace(in.Body.Name), ".git")
		if name == "" {
			name = spec.Repo
		}
		if name == "" {
			return nil, huma.Error400BadRequest("could not infer repository name from clone_url; specify name")
		}
		branch := strings.TrimSpace(in.Body.DefaultBranch)
		if branch == "" {
			branch = "main"
		}
		saved, uerr := s.PG.UpsertRepository(ctx, sqlcgen.UpsertRepositoryParams{
			Ref:           fmt.Sprintf("%s:%s/%s", provider, owner, name),
			Provider:      provider,
			Owner:         owner,
			Name:          name,
			DefaultBranch: branch,
			CloneUrl:      cleanURL,
			SecretName:    strings.TrimSpace(in.Body.SecretName),
		})
		if uerr != nil {
			return nil, huma.Error400BadRequest(uerr.Error())
		}
		return &RepositoryResponse{Body: saved}, nil
	})

	huma.Delete(api, "/api/v1/repos/{owner}/{repo}", func(ctx context.Context, in *DeleteRepositoryInput) (*DeleteRepositoryResponse, error) {
		if s.PG == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		owner := strings.TrimSpace(in.Owner)
		repo := strings.TrimSpace(in.Repo)
		if err := s.PG.DeleteRepository(ctx, sqlcgen.DeleteRepositoryParams{
			Owner: owner,
			Name:  repo,
		}); err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &DeleteRepositoryResponse{}
		out.Body.Owner = owner
		out.Body.Repo = repo
		out.Body.Removed = true
		return out, nil
	})

	huma.Get(api, "/api/v1/repos/{owner}/{repo}/branches", func(ctx context.Context, in *RepoBranchesInput) (*RepoBranchesResponse, error) {
		defaultBranch, branches, err := s.listRemoteBranches(ctx, in.Owner, in.Repo)
		if err != nil {
			if isRepoNotFoundError(err) {
				return nil, huma.Error404NotFound(err.Error())
			}
			return nil, huma.Error502BadGateway(err.Error())
		}
		out := &RepoBranchesResponse{}
		out.Body.Owner = in.Owner
		out.Body.Repo = in.Repo
		out.Body.DefaultBranch = defaultBranch
		out.Body.Branches = branches
		return out, nil
	})

	huma.Get(api, "/api/v1/repos/{owner}/{repo}/tree", func(ctx context.Context, in *RepoTreeInput) (*RepoTreeResponse, error) {
		ref := strings.TrimSpace(in.Ref)
		if ref == "" {
			ref = strings.TrimSpace(in.Branch)
		}
		entries, err := s.readRepoTree(ctx, in.Owner, in.Repo, ref, in.Path)
		if err != nil {
			if strings.Contains(err.Error(), "traversal") || strings.Contains(err.Error(), "invalid path") {
				return nil, huma.Error400BadRequest(err.Error())
			}
			if isRepoNotFoundError(err) {
				return nil, huma.Error404NotFound(err.Error())
			}
			return nil, huma.Error502BadGateway(err.Error())
		}
		out := &RepoTreeResponse{}
		out.Body.Owner = in.Owner
		out.Body.Repo = in.Repo
		out.Body.Path = strings.Trim(strings.TrimSpace(in.Path), "/")
		out.Body.Entries = entries
		return out, nil
	})

	huma.Get(api, "/api/v1/repos/{owner}/{repo}/file", func(ctx context.Context, in *RepoFileInput) (*RepoFileResponse, error) {
		ref := strings.TrimSpace(in.Ref)
		if ref == "" {
			ref = strings.TrimSpace(in.Branch)
		}
		cleanPath, content, size, err := s.readRepoFile(ctx, in.Owner, in.Repo, ref, in.Path)
		if err != nil {
			if strings.Contains(err.Error(), "traversal") || strings.Contains(err.Error(), "invalid path") || strings.Contains(err.Error(), "required") {
				return nil, huma.Error400BadRequest(err.Error())
			}
			if isRepoNotFoundError(err) {
				return nil, huma.Error404NotFound(err.Error())
			}
			return nil, huma.Error502BadGateway(err.Error())
		}
		out := &RepoFileResponse{}
		out.Body.Owner = in.Owner
		out.Body.Repo = in.Repo
		out.Body.Path = cleanPath
		out.Body.Size = size
		out.Body.Content = content
		return out, nil
	})

	huma.Get(api, "/api/v1/repos/{owner}/{repo}/pulls", func(ctx context.Context, in *RepoPullsInput) (*PullsResponse, error) {
		pulls, err := s.listRepoPullRequests(ctx, in.Owner, in.Repo)
		if err != nil {
			return nil, huma.Error502BadGateway(err.Error())
		}
		out := &PullsResponse{}
		out.Body.Pulls = pulls
		return out, nil
	})

	huma.Get(api, "/api/v1/pulls", func(ctx context.Context, _ *struct{}) (*PullsResponse, error) {
		pulls, err := s.listAllOpenPullRequests(ctx)
		if err != nil {
			return nil, huma.Error502BadGateway(err.Error())
		}
		out := &PullsResponse{}
		out.Body.Pulls = pulls
		return out, nil
	})

	huma.Get(api, "/api/v1/boards", func(ctx context.Context, _ *struct{}) (*BoardsResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		items, err := s.ListBoardSummaries(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &BoardsResponse{}
		out.Body.Boards = items
		return out, nil
	})

	huma.Post(api, "/api/v1/boards", func(ctx context.Context, in *CreateBoardInput) (*BoardDetailResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		detail, err := s.CreateBoard(ctx, CreateBoardRequest{
			Title:              in.Body.Title,
			IssueKey:           in.Body.IssueKey,
			CoordinatorAgentID: in.Body.CoordinatorAgentID,
			Model:              in.Body.Model,
			RepoRef:            in.Body.RepoRef,
			InitialPrompt:      in.Body.InitialPrompt,
			IncludeMonitor:     in.Body.IncludeMonitor,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &BoardDetailResponse{Body: *detail}, nil
	})

	huma.Get(api, "/api/v1/boards/{id}", func(ctx context.Context, in *BoardIDInput) (*BoardDetailResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		detail, err := s.GetBoardDetail(ctx, in.BoardID)
		if err != nil {
			return nil, huma.Error404NotFound(err.Error())
		}
		return &BoardDetailResponse{Body: *detail}, nil
	})

	huma.Post(api, "/api/v1/boards/{id}/posts", func(ctx context.Context, in *CreateBoardPostInput) (*BoardPostResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		res, err := s.PostToBoard(ctx, in.BoardID, in.Body.SenderName, in.Body.Body)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &BoardPostResponse{Body: *res}, nil
	})

	huma.Post(api, "/api/v1/boards/{id}/members", func(ctx context.Context, in *AddBoardMemberInput) (*AddBoardMemberResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		member, postRes, err := s.AddBoardMember(ctx, in.BoardID, AddBoardMemberRequest{
			RosterName: in.Body.RosterName,
			AgentID:    in.Body.AgentID,
			Role:       in.Body.Role,
			Model:      in.Body.Model,
			RepoRef:    in.Body.RepoRef,
			Brief:      in.Body.Brief,
			SenderName: in.Body.SenderName,
		})
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		out := &AddBoardMemberResponse{}
		out.Body.Member = *member
		out.Body.Woken = []string{}
		if postRes != nil {
			p := postRes.Post
			out.Body.Post = &p
			out.Body.Woken = postRes.Woken
		}
		return out, nil
	})

	huma.Delete(api, "/api/v1/boards/{id}/members/{name}", func(ctx context.Context, in *KillBoardMemberInput) (*KillBoardMemberResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		killed, err := s.KillBoardMember(ctx, in.BoardID, in.RosterName)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &KillBoardMemberResponse{Body: *killed}, nil
	})

	huma.Post(api, "/api/v1/boards/{id}/done", func(ctx context.Context, in *BoardIDInput) (*BoardResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		board, err := s.MarkBoardDone(ctx, in.BoardID)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &BoardResponse{Body: *board}, nil
	})

	huma.Post(api, "/api/v1/threads/{id}/promote-board", func(ctx context.Context, in *PromoteThreadBoardInput) (*BoardDetailResponse, error) {
		if s.getBoardStore() == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		detail, err := s.PromoteThreadToBoard(ctx, in.ThreadID, in.Body.Title, in.Body.IssueKey)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &BoardDetailResponse{Body: *detail}, nil
	})

	huma.Get(api, "/api/v1/threads/{id}/messages", func(ctx context.Context, in *ThreadMessagesInput) (*AgentMessagesResponse, error) {
		bs := s.getBoardStore()
		if bs == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		if _, err := bs.GetThread(ctx, in.ThreadID); err != nil {
			return nil, huma.Error404NotFound("thread not found")
		}
		msgs, err := bs.ListThreadMessages(ctx, in.ThreadID)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		out := &AgentMessagesResponse{}
		out.Body.ThreadID = in.ThreadID
		out.Body.Messages = msgs
		return out, nil
	})

	huma.Post(api, "/api/v1/threads/{id}/messages", func(ctx context.Context, in *SendThreadMessageInput) (*SendAgentMessageResponse, error) {
		bs := s.getBoardStore()
		if bs == nil {
			return nil, huma.Error503ServiceUnavailable("DATABASE_URL is not configured")
		}
		thread, err := bs.GetThread(ctx, in.ThreadID)
		if err != nil {
			return nil, huma.Error404NotFound("thread not found")
		}
		ag, err := bs.GetAgent(ctx, thread.AgentID)
		if err != nil {
			return nil, huma.Error404NotFound("agent not found")
		}
		runID := uuid.NewString()
		var msg sqlcgen.ActorsMessage
		err = bs.WithBoardTx(ctx, func(tx BoardTx) error {
			if _, rerr := tx.CreateRun(ctx, sqlcgen.CreateRunParams{
				RequestID: runID,
				AgentID:   ag.ID,
				ThreadID:  thread.ID,
				Prompt:    in.Body.Content,
				Status:    "running",
			}); rerr != nil {
				return rerr
			}
			m, merr := tx.InsertMessage(ctx, sqlcgen.InsertMessageParams{
				ThreadID:   thread.ID,
				RunID:      &runID,
				Role:       "user",
				Content:    in.Body.Content,
				ToolCalls:  []byte("[]"),
				ToolCallID: "",
				Tokens:     0,
			})
			if merr != nil {
				return merr
			}
			msg = m
			return nil
		})
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		if s.boardDispatch != nil {
			s.boardDispatch(ag, thread.ID, runID, in.Body.Content, nil)
		} else {
			s.startAgentTurn(ag, thread.ID, runID, in.Body.Content)
		}
		s.emit("agent-messages")
		out := &SendAgentMessageResponse{}
		out.Body.ThreadID = thread.ID
		out.Body.RunID = runID
		out.Body.Message = msg
		return out, nil
	})

	s.registerRepoHistory(api)
	s.registerAgentConfig(api)
	s.registerSnapper(api)

	return api
}

func OpenAPISpecJSON() ([]byte, error) {
	s := &Server{}
	api := s.NewHumaAPI(http.NewServeMux())
	return api.OpenAPI().MarshalJSON()
}
