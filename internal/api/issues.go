package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	defaultIssueLimit = 1000
	maxIssueLimit     = 10000
	topLevelParent    = "none"
)

var (
	issueStates     = []string{"todo", "in_progress", "in_review", "done", "cancelled"}
	issuePriorities = []string{"critical", "high", "medium", "low"}
	issueKinds      = []string{"bug", "feature", "tech_debt", "performance", "security"}
)

type clearableEstimate struct {
	Set   bool
	Value *int32
}

func (c *clearableEstimate) UnmarshalJSON(raw []byte) error {
	c.Set = true
	return json.Unmarshal(raw, &c.Value)
}

func (clearableEstimate) Schema(huma.Registry) *huma.Schema {
	minimum, maximum := 1.0, float64(math.MaxInt32)
	schema := &huma.Schema{
		Type:        huma.TypeInteger,
		Format:      "int32",
		Minimum:     &minimum,
		Maximum:     &maximum,
		Nullable:    true,
		Description: "Own estimate in minutes. Omit to keep it, null to clear it.",
	}
	schema.PrecomputeMessages()
	return schema
}

type clearableParent struct {
	Set   bool
	Value *string
}

func (c *clearableParent) UnmarshalJSON(raw []byte) error {
	c.Set = true
	return json.Unmarshal(raw, &c.Value)
}

func (clearableParent) Schema(huma.Registry) *huma.Schema {
	minLength := 1
	schema := &huma.Schema{
		Type:        huma.TypeString,
		MinLength:   &minLength,
		Nullable:    true,
		Description: "Parent issue id or key. Omit to keep it, null to clear it.",
	}
	schema.PrecomputeMessages()
	return schema
}

func (s *Server) resolveParentIssue(ctx context.Context, ref string) (*string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, nil
	}
	parent, err := s.PG.GetIssue(ctx, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error400BadRequest(fmt.Sprintf("parent issue %q not found", ref))
	}
	if err != nil {
		return nil, huma.Error500InternalServerError(err.Error())
	}
	return &parent.ID, nil
}

type issueFilter struct {
	Project  string
	State    string
	Priority string
	Kind     string
	Parent   string
	Limit    int
}

func oneOf(name, value string, allowed []string) (*string, error) {
	if value == "" {
		return nil, nil
	}
	if !slices.Contains(allowed, value) {
		return nil, huma.Error400BadRequest(name + " must be one of " + strings.Join(allowed, ", "))
	}
	return &value, nil
}

func (s *Server) resolveIssueProject(ctx context.Context, ref string) (*string, error) {
	if ref == "" {
		return nil, nil
	}
	projects, err := s.PG.ListProjects(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError(err.Error())
	}
	for _, p := range projects {
		if p.ID == ref || strings.EqualFold(p.Key, ref) {
			return &p.ID, nil
		}
	}
	return nil, huma.Error400BadRequest(fmt.Sprintf("project %q not found", ref))
}

func (s *Server) listIssues(ctx context.Context, filter issueFilter) ([]sqlcgen.ListIssuesRow, bool, error) {
	if filter.Limit == 0 {
		filter.Limit = defaultIssueLimit
	}
	if filter.Limit < 1 || filter.Limit > maxIssueLimit {
		return nil, false, huma.Error400BadRequest(fmt.Sprintf("limit must be from 1 to %d", maxIssueLimit))
	}
	params := sqlcgen.ListIssuesParams{RowLimit: int32(filter.Limit) + 1}
	var err error
	if params.State, err = oneOf("state", filter.State, issueStates); err != nil {
		return nil, false, err
	}
	if params.Priority, err = oneOf("priority", filter.Priority, issuePriorities); err != nil {
		return nil, false, err
	}
	if params.Kind, err = oneOf("kind", filter.Kind, issueKinds); err != nil {
		return nil, false, err
	}
	if params.ProjectID, err = s.resolveIssueProject(ctx, strings.TrimSpace(filter.Project)); err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(filter.Parent) == topLevelParent {
		params.TopLevel = true
	} else if params.ParentID, err = s.resolveParentIssue(ctx, filter.Parent); err != nil {
		return nil, false, err
	}
	items, err := s.PG.ListIssues(ctx, params)
	if err != nil {
		return nil, false, huma.Error500InternalServerError(err.Error())
	}
	if len(items) > filter.Limit {
		return items[:filter.Limit], true, nil
	}
	return items, false, nil
}

func issueWriteError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return huma.Error404NotFound("issue not found")
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")) {
		return huma.Error400BadRequest(pgErr.Message)
	}
	return huma.Error500InternalServerError(err.Error())
}

func formatIssueLines(items []sqlcgen.ListIssuesRow, truncated bool) string {
	if len(items) == 0 {
		return "no issues"
	}
	out := make([]string, 0, len(items)+1)
	if truncated {
		out = append(out, fmt.Sprintf("TRUNCATED: showing only the %d most recently updated matching issues. More exist; narrow the filters or raise limit (max %d).", len(items), maxIssueLimit))
	}
	for _, i := range items {
		line := fmt.Sprintf("%s [%s] priority=%s kind=%s", i.Key, i.State, i.Priority, i.Kind)
		if i.EstimateMinutes != nil {
			line += fmt.Sprintf(" estimate_minutes=%d", *i.EstimateMinutes)
		}
		if i.TotalEstimateMinutes > 0 {
			line += fmt.Sprintf(" total_estimate_minutes=%d", i.TotalEstimateMinutes)
		}
		if i.ParentKey != nil {
			line += " parent=" + *i.ParentKey
		}
		out = append(out, line+" "+i.Title)
	}
	return strings.Join(out, "\n")
}
