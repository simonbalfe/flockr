package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

const (
	snapperDefaultURL     = "https://snapper.sh"
	snapperPageSize       = 200
	snapperMaxPages       = 50
	snapperCacheTTL       = 30 * time.Second
	snapperRequestTimeout = 15 * time.Second
	snapperListTimeout    = time.Minute
	snapperMaxBytes       = 32 << 20
	snapperTitleRunes     = 300
	snapperContextRunes   = 4000
)

type snapperOp string

const (
	snapperTaskList    snapperOp = "task.list"
	snapperTaskGet     snapperOp = "task.get"
	snapperCommentList snapperOp = "comment.list"
	snapperUserList    snapperOp = "user.list"
	snapperMe          snapperOp = "me.get"
	snapperApproval    snapperOp = "approval.list"
	snapperTaskUnblock snapperOp = "task.unblock"
)

var (
	snapperIdentifier  = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,5}-\d+$`)
	errSnapperNotFound = errors.New("Snapper has no such task")
)

type SnapperTask struct {
	ID         string  `json:"id"`
	Identifier string  `json:"identifier"`
	Title      string  `json:"title"`
	Status     string  `json:"status"`
	Kind       string  `json:"kind"`
	ParentID   *string `json:"parent_id"`
	Priority   *string `json:"priority"`
	Category   *string `json:"category"`
	System     *string `json:"system"`
	Assignee   *string `json:"assignee"`
	DueDate    *string `json:"due_date"`
	UpdatedAt  string  `json:"updated_at"`
	URL        string  `json:"url"`
}

type SnapperPull struct {
	Ref    string  `json:"ref"`
	URL    string  `json:"url"`
	Title  *string `json:"title"`
	State  *string `json:"state"`
	Review string  `json:"review"`
	Checks string  `json:"checks"`
}

type SnapperComment struct {
	ID        string `json:"id"`
	Author    string `json:"author"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

type ListSnapperTasksInput struct {
	IncludeDone bool `query:"include_done"`
}

type SnapperTasksResponse struct {
	Body struct {
		Configured bool          `json:"configured"`
		FetchedAt  *string       `json:"fetched_at"`
		Tasks      []SnapperTask `json:"tasks" nullable:"false"`
	}
}

type GetSnapperTaskInput struct {
	Identifier string `path:"identifier"`
}

type SnapperTaskResponse struct {
	Body struct {
		Task        SnapperTask      `json:"task"`
		Description string           `json:"description"`
		Pulls       []SnapperPull    `json:"pulls" nullable:"false"`
		Comments    []SnapperComment `json:"comments" nullable:"false"`
	}
}

type snapperRow struct {
	ID          string         `json:"id"`
	Identifier  string         `json:"identifier"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Status      string         `json:"status"`
	Kind        string         `json:"kind"`
	ParentID    *string        `json:"parentId"`
	AssigneeID  *string        `json:"assigneeId"`
	DueDate     *string        `json:"dueDate"`
	Fields      map[string]any `json:"fields"`
	UpdatedAt   string         `json:"updatedAt"`
	ArchivedAt  *string        `json:"archivedAt"`

	AssigneeAgentID *string `json:"assigneeAgentId"`
	BlockKind       *string `json:"blockKind"`
	BlockReason     *string `json:"blockReason"`
	BlockedBy       *string `json:"blockedBy"`
	BlockedAt       *string `json:"blockedAt"`
	ReviewerID      *string `json:"reviewerId"`
	ReviewAskedAt   *string `json:"reviewAskedAt"`
}

type ExternalDecision struct {
	Source      string   `json:"source"`
	Kind        string   `json:"kind" enum:"request,question,blocked,review"`
	Task        string   `json:"task"`
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Context     string   `json:"context"`
	Options     []string `json:"options" nullable:"false"`
	Recommended *string  `json:"recommended"`
	AskedBy     *string  `json:"asked_by"`
	AskedAt     string   `json:"asked_at"`
	URL         string   `json:"url"`
}

type SnapperDecisionsResponse struct {
	Body struct {
		Configured bool               `json:"configured"`
		FetchedAt  *string            `json:"fetched_at"`
		Decisions  []ExternalDecision `json:"decisions" nullable:"false"`
	}
}

type AnswerSnapperTaskInput struct {
	Identifier string `path:"identifier"`
	Body       struct {
		Answer string `json:"answer" minLength:"1" maxLength:"20000"`
	}
}

type snapperApprovalRow struct {
	ID        string          `json:"id"`
	AgentName *string         `json:"agentName"`
	Op        string          `json:"op"`
	Input     json.RawMessage `json:"input"`
	Summary   string          `json:"summary"`
	Detail    *string         `json:"detail"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"createdAt"`
	ExpiresAt string          `json:"expiresAt"`
}

type snapperWaiting struct {
	userID    string
	workspace string
	approvals []snapperApprovalRow
	at        time.Time
}

type snapperPage struct {
	Tasks      []snapperRow `json:"tasks"`
	NextCursor *string      `json:"nextCursor"`
}

type snapperClient struct {
	base    string
	token   string
	timeout time.Duration
}

type snapperUsers struct {
	Users  []snapperUser `json:"users"`
	Former []snapperUser `json:"former"`
	Agents []snapperUser `json:"agents"`
}

type snapperUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type snapperList struct {
	tasks []SnapperTask
	rows  []snapperRow
	names map[string]string
	at    time.Time
}

type snapperFlight[T any] struct {
	key     string
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	value   T
	err     error
}

type snapperCache[T any] struct {
	mu     sync.Mutex
	key    string
	value  T
	at     time.Time
	flight *snapperFlight[T]
}

func (s *Server) registerSnapper(api huma.API) {
	huma.Get(api, "/api/v1/snapper/decisions", func(ctx context.Context, _ *struct{}) (*SnapperDecisionsResponse, error) {
		out := &SnapperDecisionsResponse{}
		out.Body.Decisions = []ExternalDecision{}
		client, ok := s.snapperClient()
		if !ok {
			return out, nil
		}
		waiting, err := s.snapperWaiting.get(ctx, client.key(), func(ctx context.Context) (snapperWaiting, error) {
			return fetchSnapperWaiting(ctx, client)
		})
		if err != nil {
			return nil, huma.Error502BadGateway(err.Error())
		}
		list, err := s.snapperTasks(ctx, client)
		if err != nil {
			return nil, huma.Error502BadGateway(err.Error())
		}
		fetched := waiting.at.Format(time.RFC3339)
		out.Body.Configured = true
		out.Body.FetchedAt = &fetched
		out.Body.Decisions = snapperDecisions(client.base, waiting, list, time.Now())
		return out, nil
	})

	huma.Get(api, "/api/v1/snapper/tasks", func(ctx context.Context, in *ListSnapperTasksInput) (*SnapperTasksResponse, error) {
		out := &SnapperTasksResponse{}
		out.Body.Tasks = []SnapperTask{}
		client, ok := s.snapperClient()
		if !ok {
			return out, nil
		}
		list, err := s.snapperTasks(ctx, client)
		if err != nil {
			return nil, huma.Error502BadGateway(err.Error())
		}
		fetched := list.at.Format(time.RFC3339)
		out.Body.Configured = true
		out.Body.FetchedAt = &fetched
		for _, task := range list.tasks {
			if in.IncludeDone || task.Status != "done" {
				out.Body.Tasks = append(out.Body.Tasks, task)
			}
		}
		return out, nil
	})

	huma.Post(api, "/api/v1/snapper/tasks/{identifier}/answer", func(ctx context.Context, in *AnswerSnapperTaskInput) (*struct{}, error) {
		client, ok := s.snapperClient()
		if !ok {
			return nil, huma.Error404NotFound("Snapper is not set up: add SNAPPER_API_TOKEN")
		}
		if !snapperIdentifier.MatchString(in.Identifier) {
			return nil, huma.Error404NotFound(errSnapperNotFound.Error())
		}
		if strings.TrimSpace(in.Body.Answer) == "" {
			return nil, huma.Error422UnprocessableEntity("Write an answer first")
		}
		if err := s.answerSnapperTask(ctx, client, in.Identifier, in.Body.Answer); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	huma.Get(api, "/api/v1/snapper/tasks/{identifier}", func(ctx context.Context, in *GetSnapperTaskInput) (*SnapperTaskResponse, error) {
		client, ok := s.snapperClient()
		if !ok {
			return nil, huma.Error404NotFound("Snapper is not set up: add SNAPPER_API_TOKEN")
		}
		if !snapperIdentifier.MatchString(in.Identifier) {
			return nil, huma.Error404NotFound(errSnapperNotFound.Error())
		}
		out, err := s.snapperTask(ctx, client, in.Identifier)
		if errors.Is(err, errSnapperNotFound) {
			return nil, huma.Error404NotFound(err.Error())
		}
		if err != nil {
			return nil, huma.Error502BadGateway(err.Error())
		}
		return out, nil
	})
}

func (s *Server) answerSnapperTask(ctx context.Context, client snapperClient, identifier, answer string) error {
	var me struct {
		UserID string `json:"userId"`
	}
	if err := client.call(ctx, snapperMe, map[string]any{}, &me); err != nil {
		return huma.Error502BadGateway(err.Error())
	}
	var got struct {
		Task snapperRow `json:"task"`
	}
	err := client.call(ctx, snapperTaskGet, map[string]string{"task": identifier}, &got)
	if errors.Is(err, errSnapperNotFound) {
		return huma.Error404NotFound(err.Error())
	}
	if err != nil {
		return huma.Error502BadGateway(err.Error())
	}
	if !got.Task.asks(me.UserID) {
		s.forgetSnapper()
		return huma.Error409Conflict(identifier + " no longer waits for your answer")
	}
	var done struct{}
	if err := client.call(ctx, snapperTaskUnblock, map[string]string{"task": identifier, "answer": answer}, &done); err != nil {
		return huma.Error502BadGateway(err.Error())
	}
	s.forgetSnapper()
	return nil
}

func (s *Server) forgetSnapper() {
	s.snapper.forget()
	s.snapperWaiting.forget()
}

func (r snapperRow) asks(userID string) bool {
	return r.ArchivedAt == nil && r.Status != "done" && r.BlockedBy != nil && *r.BlockedBy == userID && r.BlockKind != nil && *r.BlockKind == "needs_input"
}

func (s *Server) snapperClient() (snapperClient, bool) {
	token := s.resolveSecretValue("SNAPPER_API_TOKEN")
	base := strings.TrimRight(s.resolveSecretValue("SNAPPER_URL"), "/")
	if base == "" {
		base = snapperDefaultURL
	}
	timeout := s.snapperTimeout
	if timeout == 0 {
		timeout = snapperRequestTimeout
	}
	return snapperClient{base: base, token: token, timeout: timeout}, token != ""
}

func (c snapperClient) key() string {
	return c.base + "\x00" + c.token
}

func (c snapperClient) call(ctx context.Context, op snapperOp, input, out any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/ops/"+string(op), bytes.NewReader(body))
	if err != nil {
		return errors.New("SNAPPER_URL is not a valid address")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New("Snapper did not answer in time")
		}
		return errors.New("Snapper could not be reached")
	}
	defer resp.Body.Close()
	switch {
	case op == snapperTaskUnblock && resp.StatusCode != http.StatusOK:
		return snapperRefusal(resp)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return errors.New("Snapper refused the token in SNAPPER_API_TOKEN")
	case resp.StatusCode == http.StatusNotFound && (op == snapperTaskGet || op == snapperCommentList):
		return errSnapperNotFound
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("Snapper answered with status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, snapperMaxBytes)).Decode(out); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New("Snapper did not answer in time")
		}
		return errors.New("Snapper's answer could not be read")
	}
	return nil
}

func snapperRefusal(resp *http.Response) error {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, snapperMaxBytes)).Decode(&body) != nil || body.Error.Message == "" {
		return fmt.Errorf("Snapper answered with status %d", resp.StatusCode)
	}
	return errors.New("Snapper refused the answer: " + snapperCut(body.Error.Message, snapperTitleRunes))
}

func (c *snapperCache[T]) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.key, c.flight = "", nil
}

func (c *snapperCache[T]) fresh(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != key || time.Since(c.at) >= snapperCacheTTL {
		var none T
		return none, false
	}
	return c.value, true
}

func (c *snapperCache[T]) get(ctx context.Context, key string, fetch func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	if c.key == key && time.Since(c.at) < snapperCacheTTL {
		value := c.value
		c.mu.Unlock()
		return value, nil
	}
	flight := c.flight
	if flight == nil || flight.key != key {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapperListTimeout)
		flight = &snapperFlight[T]{key: key, done: make(chan struct{}), cancel: cancel}
		c.flight = flight
		go c.run(fetchCtx, flight, fetch)
	}
	flight.waiters++
	c.mu.Unlock()

	select {
	case <-flight.done:
		return flight.value, flight.err
	case <-ctx.Done():
		c.mu.Lock()
		defer c.mu.Unlock()
		flight.waiters--
		if flight.waiters == 0 {
			flight.cancel()
			if c.flight == flight {
				c.flight = nil
			}
		}
		var none T
		return none, errors.New("the request ended before Snapper answered")
	}
}

func (c *snapperCache[T]) run(ctx context.Context, flight *snapperFlight[T], fetch func(context.Context) (T, error)) {
	defer flight.cancel()
	value, err := fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	flight.value = value
	flight.err = err
	if c.flight == flight {
		c.flight = nil
		if err == nil {
			c.key, c.value, c.at = flight.key, value, time.Now()
		}
	}
	close(flight.done)
}

func (s *Server) snapperTasks(ctx context.Context, client snapperClient) (snapperList, error) {
	return s.snapper.get(ctx, client.key(), func(ctx context.Context) (snapperList, error) {
		return fetchSnapperList(ctx, client)
	})
}

func fetchSnapperList(ctx context.Context, client snapperClient) (snapperList, error) {
	var rows []snapperRow
	input := map[string]any{"limit": snapperPageSize}
	for range snapperMaxPages {
		var page snapperPage
		if err := client.call(ctx, snapperTaskList, input, &page); err != nil {
			return snapperList{}, err
		}
		rows = append(rows, page.Tasks...)
		if page.NextCursor == nil || *page.NextCursor == "" {
			rows = slices.DeleteFunc(rows, func(r snapperRow) bool { return r.ArchivedAt != nil })
			list := snapperList{tasks: make([]SnapperTask, len(rows)), rows: rows, names: client.userNames(ctx)}
			for i, row := range rows {
				list.tasks[i] = row.task(client.base, list.names)
			}
			list.at = time.Now().UTC()
			return list, ctx.Err()
		}
		input["cursor"] = *page.NextCursor
	}
	return snapperList{}, fmt.Errorf("Snapper has more than %d tasks, too many to list", snapperMaxPages*snapperPageSize)
}

func (c snapperClient) userNames(ctx context.Context) map[string]string {
	var got snapperUsers
	if err := c.call(ctx, snapperUserList, map[string]any{}, &got); err != nil {
		return nil
	}
	names := map[string]string{}
	for _, user := range slices.Concat(got.Former, got.Users, got.Agents) {
		names[user.ID] = user.Name
	}
	return names
}

func (s *Server) snapperNames(ctx context.Context, client snapperClient) map[string]string {
	list, _ := s.snapper.fresh(client.key())
	if list.names != nil {
		return list.names
	}
	return client.userNames(ctx)
}

func (r snapperRow) task(base string, names map[string]string) SnapperTask {
	task := SnapperTask{
		ID:         r.ID,
		Identifier: r.Identifier,
		Title:      r.Title,
		Status:     r.Status,
		Kind:       r.Kind,
		ParentID:   r.ParentID,
		Priority:   snapperField(r.Fields, "priority"),
		Category:   snapperField(r.Fields, "category"),
		System:     snapperField(r.Fields, "system"),
		DueDate:    r.DueDate,
		UpdatedAt:  r.UpdatedAt,
		URL:        base + "/t/" + r.Identifier,
	}
	if r.AssigneeID != nil {
		if name, ok := names[*r.AssigneeID]; ok {
			task.Assignee = &name
		}
	}
	return task
}

func snapperField(fields map[string]any, key string) *string {
	var value string
	switch v := fields[key].(type) {
	case string:
		value = v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if part, ok := item.(string); ok {
				parts = append(parts, part)
			}
		}
		value = strings.Join(parts, ", ")
	}
	if value == "" {
		return nil
	}
	return &value
}

func (s *Server) snapperTask(ctx context.Context, client snapperClient, identifier string) (*SnapperTaskResponse, error) {
	input := map[string]string{"task": identifier}
	var got struct {
		Task  snapperRow    `json:"task"`
		Pulls []SnapperPull `json:"pulls"`
	}
	if err := client.call(ctx, snapperTaskGet, input, &got); err != nil {
		return nil, err
	}
	if got.Task.ArchivedAt != nil {
		return nil, errSnapperNotFound
	}
	var listed struct {
		Comments []struct {
			ID        string `json:"id"`
			Author    string `json:"author"`
			Body      string `json:"body"`
			CreatedAt string `json:"createdAt"`
		} `json:"comments"`
	}
	if err := client.call(ctx, snapperCommentList, input, &listed); err != nil {
		return nil, err
	}
	out := &SnapperTaskResponse{}
	out.Body.Task = got.Task.task(client.base, s.snapperNames(ctx, client))
	out.Body.Description = got.Task.Description
	out.Body.Pulls = append([]SnapperPull{}, got.Pulls...)
	out.Body.Comments = []SnapperComment{}
	for _, c := range listed.Comments {
		out.Body.Comments = append(out.Body.Comments, SnapperComment{ID: c.ID, Author: c.Author, Body: c.Body, CreatedAt: c.CreatedAt})
	}
	return out, nil
}

func fetchSnapperWaiting(ctx context.Context, client snapperClient) (snapperWaiting, error) {
	var me struct {
		UserID    string `json:"userId"`
		Workspace *struct {
			Slug string `json:"slug"`
		} `json:"workspace"`
	}
	if err := client.call(ctx, snapperMe, map[string]any{}, &me); err != nil {
		return snapperWaiting{}, err
	}
	var listed struct {
		Approvals []snapperApprovalRow `json:"approvals"`
	}
	if err := client.call(ctx, snapperApproval, map[string]any{"status": "waiting"}, &listed); err != nil {
		return snapperWaiting{}, err
	}
	waiting := snapperWaiting{userID: me.UserID, approvals: listed.Approvals, at: time.Now().UTC()}
	if me.Workspace != nil {
		waiting.workspace = me.Workspace.Slug
	}
	return waiting, nil
}

func snapperDecisions(base string, waiting snapperWaiting, list snapperList, now time.Time) []ExternalDecision {
	home := base
	if waiting.workspace != "" {
		home += "/w/" + url.PathEscape(waiting.workspace)
	}
	out := []ExternalDecision{}
	asked := map[string]bool{}
	for _, row := range waiting.approvals {
		expires, err := time.Parse(time.RFC3339, row.ExpiresAt)
		if row.Status != "waiting" || (err == nil && !expires.After(now)) {
			continue
		}
		decision, task := row.decision(home)
		if len(decision.Options) > 0 {
			asked[task] = true
		}
		out = append(out, decision)
	}
	for _, row := range list.rows {
		if row.Status == "done" || row.BlockedBy == nil || *row.BlockedBy != waiting.userID || row.BlockKind == nil {
			continue
		}
		if *row.BlockKind != "awaiting_approval" && (*row.BlockKind != "needs_input" || asked[row.Identifier]) {
			continue
		}
		kind := "blocked"
		if row.asks(waiting.userID) {
			kind = "question"
		}
		decision := ExternalDecision{
			Source:  "Snapper",
			Kind:    kind,
			Task:    row.Identifier,
			ID:      row.ID,
			Title:   snapperCut(row.Identifier+": "+row.Title, snapperTitleRunes),
			Options: []string{},
			AskedAt: row.UpdatedAt,
			URL:     home + "/t/" + url.PathEscape(row.Identifier),
		}
		if row.BlockReason != nil {
			decision.Context = snapperCut(*row.BlockReason, snapperContextRunes)
		}
		if row.BlockedAt != nil {
			decision.AskedAt = *row.BlockedAt
		}
		if row.AssigneeAgentID != nil {
			if name, ok := list.names[*row.AssigneeAgentID]; ok {
				decision.AskedBy = &name
			}
		}
		out = append(out, decision)
	}
	for _, row := range list.rows {
		if row.Status != "done" && row.ReviewAskedAt != nil && row.ReviewerID != nil && *row.ReviewerID == waiting.userID {
			out = append(out, ExternalDecision{
				Source:  "Snapper",
				Kind:    "review",
				Task:    row.Identifier,
				ID:      row.ID + ":review",
				Title:   snapperCut("Review "+row.Identifier+": "+row.Title, snapperTitleRunes),
				Options: []string{},
				AskedAt: *row.ReviewAskedAt,
				URL:     home + "/t/" + url.PathEscape(row.Identifier),
			})
		}
	}
	slices.SortStableFunc(out, func(a, b ExternalDecision) int { return cmp.Compare(a.AskedAt, b.AskedAt) })
	return out
}

func (r snapperApprovalRow) decision(home string) (ExternalDecision, string) {
	var input struct {
		Task    string `json:"task"`
		Action  string `json:"action"`
		Options []struct {
			Label string `json:"label"`
		} `json:"options"`
	}
	_ = json.Unmarshal(r.Input, &input)
	out := ExternalDecision{
		Source:  "Snapper",
		Kind:    "request",
		ID:      r.ID,
		Options: []string{},
		AskedBy: r.AgentName,
		AskedAt: r.CreatedAt,
		URL:     home + "/inbox?open=" + url.QueryEscape(r.ID),
	}
	title := r.Summary
	if r.Op == "approval.ask" {
		title = cmp.Or(input.Action, title)
		for _, option := range input.Options {
			out.Options = append(out.Options, snapperCut(option.Label, snapperTitleRunes))
		}
	}
	if len(out.Options) > 0 {
		out.Recommended = &out.Options[0]
	}
	task := strings.ToUpper(input.Task)
	if snapperIdentifier.MatchString(task) && !strings.Contains(title, task) {
		title = task + ": " + title
	}
	if snapperIdentifier.MatchString(task) {
		out.Task = task
	}
	out.Title = snapperCut(title, snapperTitleRunes)
	parts := []string{r.Summary}
	if r.Detail != nil && *r.Detail != "" {
		parts = append(parts, *r.Detail)
	}
	out.Context = snapperCut(strings.Join(parts, "\n\n"), snapperContextRunes)
	return out, task
}

func snapperCut(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
