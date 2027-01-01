package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
)

type snapperOp string

const (
	snapperTaskList    snapperOp = "task.list"
	snapperTaskGet     snapperOp = "task.get"
	snapperCommentList snapperOp = "comment.list"
	snapperUserList    snapperOp = "user.list"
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
}

type snapperUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type snapperList struct {
	tasks []SnapperTask
	names map[string]string
	at    time.Time
}

type snapperFlight struct {
	key     string
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	list    snapperList
	err     error
}

type snapperState struct {
	mu     sync.Mutex
	key    string
	list   snapperList
	flight *snapperFlight
}

func (s *Server) registerSnapper(api huma.API) {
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
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return errors.New("Snapper refused the token in SNAPPER_API_TOKEN")
	case resp.StatusCode == http.StatusNotFound && op != snapperTaskList:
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

func (s *Server) snapperTasks(ctx context.Context, client snapperClient) (snapperList, error) {
	st := &s.snapper
	key := client.key()
	st.mu.Lock()
	if st.key == key && time.Since(st.list.at) < snapperCacheTTL {
		list := st.list
		st.mu.Unlock()
		return list, nil
	}
	flight := st.flight
	if flight == nil || flight.key != key {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapperListTimeout)
		flight = &snapperFlight{key: key, done: make(chan struct{}), cancel: cancel}
		st.flight = flight
		go s.runSnapperFlight(fetchCtx, client, flight)
	}
	flight.waiters++
	st.mu.Unlock()

	select {
	case <-flight.done:
		return flight.list, flight.err
	case <-ctx.Done():
		st.mu.Lock()
		defer st.mu.Unlock()
		flight.waiters--
		if flight.waiters == 0 {
			flight.cancel()
			if st.flight == flight {
				st.flight = nil
			}
		}
		return snapperList{}, errors.New("the request ended before Snapper answered")
	}
}

func (s *Server) runSnapperFlight(ctx context.Context, client snapperClient, flight *snapperFlight) {
	defer flight.cancel()
	list, err := fetchSnapperList(ctx, client)
	st := &s.snapper
	st.mu.Lock()
	defer st.mu.Unlock()
	flight.list = list
	flight.err = err
	if st.flight == flight {
		st.flight = nil
		if err == nil {
			st.key, st.list = flight.key, flight.list
		}
	}
	close(flight.done)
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
			list := snapperList{tasks: make([]SnapperTask, len(rows)), names: client.userNames(ctx)}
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
	for _, user := range append(got.Former, got.Users...) {
		names[user.ID] = user.Name
	}
	return names
}

func (s *Server) snapperNames(ctx context.Context, client snapperClient) map[string]string {
	st := &s.snapper
	st.mu.Lock()
	var names map[string]string
	if st.key == client.key() && time.Since(st.list.at) < snapperCacheTTL {
		names = st.list.names
	}
	st.mu.Unlock()
	if names == nil {
		names = client.userNames(ctx)
	}
	return names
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
