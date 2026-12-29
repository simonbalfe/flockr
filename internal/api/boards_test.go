package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

type memBoardStore struct {
	mu       sync.Mutex
	nowFn    func() time.Time
	agents   map[string]sqlcgen.ActorsAgent
	threads  map[string]sqlcgen.ActorsThread
	runs     map[string]sqlcgen.ActorsRun
	messages map[string][]sqlcgen.ActorsMessage
	boards   map[string]sqlcgen.ActorsBoard
	members  map[string]map[string]sqlcgen.ActorsBoardMember
	posts    map[string][]sqlcgen.ActorsBoardPost
	nextMsg  int64
	nextPost int64
}

func newMemBoardStore(nowFn func() time.Time) *memBoardStore {
	return &memBoardStore{
		nowFn:    nowFn,
		agents:   map[string]sqlcgen.ActorsAgent{},
		threads:  map[string]sqlcgen.ActorsThread{},
		runs:     map[string]sqlcgen.ActorsRun{},
		messages: map[string][]sqlcgen.ActorsMessage{},
		boards:   map[string]sqlcgen.ActorsBoard{},
		members:  map[string]map[string]sqlcgen.ActorsBoardMember{},
		posts:    map[string][]sqlcgen.ActorsBoardPost{},
	}
}

func (m *memBoardStore) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (m *memBoardStore) WithBoardTx(_ context.Context, fn func(tx BoardTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn(&memBoardTx{s: m})
}

func (m *memBoardStore) ListBoards(_ context.Context) ([]sqlcgen.ActorsBoard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]sqlcgen.ActorsBoard, 0, len(m.boards))
	for _, b := range m.boards {
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b sqlcgen.ActorsBoard) int {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if b.UpdatedAt.After(a.UpdatedAt) {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *memBoardStore) GetBoard(_ context.Context, id string) (sqlcgen.ActorsBoard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.boards[id]
	if !ok {
		return sqlcgen.ActorsBoard{}, pgx.ErrNoRows
	}
	return b, nil
}

func (m *memBoardStore) ListBoardMembers(_ context.Context, boardID string) ([]sqlcgen.ActorsBoardMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listMembersLocked(boardID), nil
}

func (m *memBoardStore) listMembersLocked(boardID string) []sqlcgen.ActorsBoardMember {
	bm := m.members[boardID]
	out := make([]sqlcgen.ActorsBoardMember, 0, len(bm))
	for _, v := range bm {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b sqlcgen.ActorsBoardMember) int {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if b.CreatedAt.Before(a.CreatedAt) {
			return 1
		}
		return strings.Compare(a.RosterName, b.RosterName)
	})
	return out
}

func (m *memBoardStore) GetBoardMemberByThread(_ context.Context, threadID string) (sqlcgen.ActorsBoardMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, bm := range m.members {
		for _, member := range bm {
			if member.ThreadID == threadID {
				return member, nil
			}
		}
	}
	return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
}

func (m *memBoardStore) ListBoardPosts(_ context.Context, boardID string) ([]sqlcgen.ActorsBoardPost, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	posts := m.posts[boardID]
	out := make([]sqlcgen.ActorsBoardPost, len(posts))
	copy(out, posts)
	return out, nil
}

func (m *memBoardStore) ListDueMonitorBoards(_ context.Context) ([]sqlcgen.ActorsBoard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	var out []sqlcgen.ActorsBoard
	for _, b := range m.boards {
		if b.Status == "active" && b.MonitorWakeAt != nil && !b.MonitorWakeAt.After(now) {
			out = append(out, b)
		}
	}
	return out, nil
}

func (m *memBoardStore) GetAgent(_ context.Context, id string) (sqlcgen.ActorsAgent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ag, ok := m.agents[id]
	if !ok {
		return sqlcgen.ActorsAgent{}, pgx.ErrNoRows
	}
	return ag, nil
}

func (m *memBoardStore) ListAgents(_ context.Context) ([]sqlcgen.ActorsAgent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]sqlcgen.ActorsAgent, 0, len(m.agents))
	for _, a := range m.agents {
		out = append(out, a)
	}
	return out, nil
}

func (m *memBoardStore) GetThread(_ context.Context, id string) (sqlcgen.ActorsThread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	th, ok := m.threads[id]
	if !ok {
		return sqlcgen.ActorsThread{}, pgx.ErrNoRows
	}
	return th, nil
}

func (m *memBoardStore) ListThreadMessages(_ context.Context, threadID string) ([]sqlcgen.ActorsMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs := m.messages[threadID]
	out := make([]sqlcgen.ActorsMessage, len(msgs))
	copy(out, msgs)
	return out, nil
}

type memBoardTx struct {
	s *memBoardStore
}

func (t *memBoardTx) GetBoardForUpdate(_ context.Context, id string) (sqlcgen.ActorsBoard, error) {
	b, ok := t.s.boards[id]
	if !ok {
		return sqlcgen.ActorsBoard{}, pgx.ErrNoRows
	}
	return b, nil
}

func (t *memBoardTx) GetBoardByCoordinatorThread(_ context.Context, coordinatorThreadID *string) (sqlcgen.ActorsBoard, error) {
	if coordinatorThreadID == nil {
		return sqlcgen.ActorsBoard{}, pgx.ErrNoRows
	}
	for _, b := range t.s.boards {
		if b.CoordinatorThreadID != nil && *b.CoordinatorThreadID == *coordinatorThreadID {
			return b, nil
		}
	}
	return sqlcgen.ActorsBoard{}, pgx.ErrNoRows
}

func (t *memBoardTx) CreateBoard(_ context.Context, arg sqlcgen.CreateBoardParams) (sqlcgen.ActorsBoard, error) {
	now := t.s.now()
	b := sqlcgen.ActorsBoard{
		ID:                  arg.ID,
		Title:               arg.Title,
		IssueKey:            arg.IssueKey,
		CoordinatorThreadID: arg.CoordinatorThreadID,
		Status:              arg.Status,
		MonitorWakeAt:       arg.MonitorWakeAt,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	t.s.boards[b.ID] = b
	if t.s.members[b.ID] == nil {
		t.s.members[b.ID] = map[string]sqlcgen.ActorsBoardMember{}
	}
	return b, nil
}

func (t *memBoardTx) UpdateBoardStatus(_ context.Context, arg sqlcgen.UpdateBoardStatusParams) (sqlcgen.ActorsBoard, error) {
	b, ok := t.s.boards[arg.ID]
	if !ok {
		return sqlcgen.ActorsBoard{}, pgx.ErrNoRows
	}
	b.Status = arg.Status
	b.MonitorWakeAt = arg.MonitorWakeAt
	b.UpdatedAt = t.s.now()
	t.s.boards[arg.ID] = b
	return b, nil
}

func (t *memBoardTx) TouchBoardMonitorWake(_ context.Context, arg sqlcgen.TouchBoardMonitorWakeParams) error {
	b, ok := t.s.boards[arg.ID]
	if !ok {
		return pgx.ErrNoRows
	}
	b.MonitorWakeAt = arg.MonitorWakeAt
	b.UpdatedAt = t.s.now()
	t.s.boards[arg.ID] = b
	return nil
}

func (t *memBoardTx) ListBoardMembersForUpdate(_ context.Context, boardID string) ([]sqlcgen.ActorsBoardMember, error) {
	return t.s.listMembersLocked(boardID), nil
}

func (t *memBoardTx) GetBoardMember(_ context.Context, arg sqlcgen.GetBoardMemberParams) (sqlcgen.ActorsBoardMember, error) {
	bm := t.s.members[arg.BoardID]
	if bm == nil {
		return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
	}
	member, ok := bm[arg.RosterName]
	if !ok {
		return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
	}
	return member, nil
}

func (t *memBoardTx) GetBoardMemberByThread(_ context.Context, threadID string) (sqlcgen.ActorsBoardMember, error) {
	for _, bm := range t.s.members {
		for _, member := range bm {
			if member.ThreadID == threadID {
				return member, nil
			}
		}
	}
	return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
}

func (t *memBoardTx) UpsertBoardMember(_ context.Context, arg sqlcgen.UpsertBoardMemberParams) (sqlcgen.ActorsBoardMember, error) {
	if t.s.members[arg.BoardID] == nil {
		t.s.members[arg.BoardID] = map[string]sqlcgen.ActorsBoardMember{}
	}
	existing, ok := t.s.members[arg.BoardID][arg.RosterName]
	if ok {
		existing.AgentID = arg.AgentID
		existing.ThreadID = arg.ThreadID
		existing.Role = arg.Role
		existing.State = arg.State
		t.s.members[arg.BoardID][arg.RosterName] = existing
		return existing, nil
	}
	member := sqlcgen.ActorsBoardMember{
		BoardID:     arg.BoardID,
		RosterName:  arg.RosterName,
		AgentID:     arg.AgentID,
		ThreadID:    arg.ThreadID,
		Role:        arg.Role,
		State:       arg.State,
		LastReadSeq: arg.LastReadSeq,
		CreatedAt:   t.s.now(),
	}
	t.s.members[arg.BoardID][arg.RosterName] = member
	return member, nil
}

func (t *memBoardTx) UpdateBoardMemberState(_ context.Context, arg sqlcgen.UpdateBoardMemberStateParams) (sqlcgen.ActorsBoardMember, error) {
	bm := t.s.members[arg.BoardID]
	if bm == nil {
		return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
	}
	member, ok := bm[arg.RosterName]
	if !ok {
		return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
	}
	member.State = arg.State
	member.LastReadSeq = arg.LastReadSeq
	bm[arg.RosterName] = member
	return member, nil
}

func (t *memBoardTx) KillBoardMember(_ context.Context, arg sqlcgen.KillBoardMemberParams) (sqlcgen.ActorsBoardMember, error) {
	bm := t.s.members[arg.BoardID]
	if bm == nil {
		return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
	}
	member, ok := bm[arg.RosterName]
	if !ok {
		return sqlcgen.ActorsBoardMember{}, pgx.ErrNoRows
	}
	member.State = "killed"
	bm[arg.RosterName] = member
	return member, nil
}

func (t *memBoardTx) MaxBoardPostSeq(_ context.Context, boardID string) (int32, error) {
	posts := t.s.posts[boardID]
	if len(posts) == 0 {
		return 0, nil
	}
	return posts[len(posts)-1].Seq, nil
}

func (t *memBoardTx) InsertBoardPost(_ context.Context, arg sqlcgen.InsertBoardPostParams) (sqlcgen.ActorsBoardPost, error) {
	t.s.nextPost++
	mentions := make([]string, len(arg.Mentions))
	copy(mentions, arg.Mentions)
	post := sqlcgen.ActorsBoardPost{
		ID:         t.s.nextPost,
		BoardID:    arg.BoardID,
		Seq:        arg.Seq,
		SenderName: arg.SenderName,
		Mentions:   mentions,
		Body:       arg.Body,
		CreatedAt:  t.s.now(),
	}
	t.s.posts[arg.BoardID] = append(t.s.posts[arg.BoardID], post)
	return post, nil
}

func (t *memBoardTx) ListBoardPostsAfter(_ context.Context, arg sqlcgen.ListBoardPostsAfterParams) ([]sqlcgen.ActorsBoardPost, error) {
	var out []sqlcgen.ActorsBoardPost
	for _, p := range t.s.posts[arg.BoardID] {
		if p.Seq > arg.Seq {
			out = append(out, p)
		}
	}
	return out, nil
}

func (t *memBoardTx) GetAgent(_ context.Context, id string) (sqlcgen.ActorsAgent, error) {
	ag, ok := t.s.agents[id]
	if !ok {
		return sqlcgen.ActorsAgent{}, pgx.ErrNoRows
	}
	return ag, nil
}

func (t *memBoardTx) ListAgents(_ context.Context) ([]sqlcgen.ActorsAgent, error) {
	out := make([]sqlcgen.ActorsAgent, 0, len(t.s.agents))
	for _, a := range t.s.agents {
		out = append(out, a)
	}
	return out, nil
}

func (t *memBoardTx) CreateAgent(_ context.Context, arg sqlcgen.CreateAgentParams) (sqlcgen.ActorsAgent, error) {
	for _, existing := range t.s.agents {
		if existing.Name == arg.Name {
			return sqlcgen.ActorsAgent{}, fmt.Errorf("duplicate agent name %q", arg.Name)
		}
	}
	ag := sqlcgen.ActorsAgent{
		ID:                  arg.ID,
		Name:                arg.Name,
		Lifecycle:           arg.Lifecycle,
		WebhookRule:         arg.WebhookRule,
		SandboxMode:         arg.SandboxMode,
		Role:                arg.Role,
		Provider:            arg.Provider,
		Model:               arg.Model,
		RepoRef:             arg.RepoRef,
		AllowedIntegrations: arg.AllowedIntegrations,
		CreatedAt:           t.s.now(),
	}
	t.s.agents[ag.ID] = ag
	return ag, nil
}

func (t *memBoardTx) GetThread(_ context.Context, id string) (sqlcgen.ActorsThread, error) {
	th, ok := t.s.threads[id]
	if !ok {
		return sqlcgen.ActorsThread{}, pgx.ErrNoRows
	}
	return th, nil
}

func (t *memBoardTx) ListAgentThreads(_ context.Context, agentID string) ([]sqlcgen.ActorsThread, error) {
	var out []sqlcgen.ActorsThread
	for _, th := range t.s.threads {
		if th.AgentID == agentID {
			out = append(out, th)
		}
	}
	return out, nil
}

func (t *memBoardTx) CreateThread(_ context.Context, arg sqlcgen.CreateThreadParams) (sqlcgen.ActorsThread, error) {
	th := sqlcgen.ActorsThread{
		ID:           arg.ID,
		AgentID:      arg.AgentID,
		IssueKey:     arg.IssueKey,
		Title:        arg.Title,
		AcpSessionID: arg.AcpSessionID,
		CreatedAt:    t.s.now(),
	}
	t.s.threads[th.ID] = th
	return th, nil
}

func (t *memBoardTx) CreateRun(_ context.Context, arg sqlcgen.CreateRunParams) (sqlcgen.ActorsRun, error) {
	now := t.s.now()
	run := sqlcgen.ActorsRun{
		RequestID: arg.RequestID,
		AgentID:   arg.AgentID,
		ThreadID:  arg.ThreadID,
		Prompt:    arg.Prompt,
		Status:    arg.Status,
		CreatedAt: now,
		UpdatedAt: now,
	}
	t.s.runs[run.RequestID] = run
	return run, nil
}

func (t *memBoardTx) InsertMessage(_ context.Context, arg sqlcgen.InsertMessageParams) (sqlcgen.ActorsMessage, error) {
	t.s.nextMsg++
	msg := sqlcgen.ActorsMessage{
		ID:         t.s.nextMsg,
		ThreadID:   arg.ThreadID,
		RunID:      arg.RunID,
		Role:       arg.Role,
		Content:    arg.Content,
		ToolCalls:  arg.ToolCalls,
		ToolCallID: arg.ToolCallID,
		Tokens:     arg.Tokens,
		CreatedAt:  t.s.now(),
	}
	t.s.messages[arg.ThreadID] = append(t.s.messages[arg.ThreadID], msg)
	return msg, nil
}

type recordedDispatch struct {
	Agent    sqlcgen.ActorsAgent
	ThreadID string
	ReqID    string
	Prompt   string
	Board    *BoardTurnMeta
}

func newTestBoardServer(now *time.Time) (*Server, *memBoardStore, *[]recordedDispatch, *sync.Mutex) {
	nowFn := func() time.Time { return *now }
	ms := newMemBoardStore(nowFn)
	var dispMu sync.Mutex
	var dispatches []recordedDispatch
	srv := &Server{
		boardStore: ms,
		nowFn:      nowFn,
		boardDispatch: func(agent sqlcgen.ActorsAgent, threadID, reqID, prompt string, board *BoardTurnMeta) {
			dispMu.Lock()
			dispatches = append(dispatches, recordedDispatch{
				Agent:    agent,
				ThreadID: threadID,
				ReqID:    reqID,
				Prompt:   prompt,
				Board:    board,
			})
			dispMu.Unlock()
		},
	}
	return srv, ms, &dispatches, &dispMu
}

func TestParseBoardMentions(t *testing.T) {
	got := parseBoardMentions("Hey @Backend and @verifier, skip foo@bar.com, ping @backend and @ALL!")
	want := []string{"backend", "verifier", "all"}
	if !slices.Equal(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	if empty := parseBoardMentions("plain text without tags"); len(empty) != 0 {
		t.Fatalf("expected empty slice, got %v", empty)
	}
}

func TestBoardMentionWakeAndUnreadBatching(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	srv, _, dispatches, dispMu := newTestBoardServer(&now)

	detail, err := srv.CreateBoard(ctx, CreateBoardRequest{Title: "auth-refactor", IssueKey: "MAE-42"})
	if err != nil {
		t.Fatal(err)
	}
	boardID := detail.Board.ID

	if _, _, err := srv.AddBoardMember(ctx, boardID, AddBoardMemberRequest{RosterName: "backend"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.AddBoardMember(ctx, boardID, AddBoardMemberRequest{RosterName: "verifier"}); err != nil {
		t.Fatal(err)
	}

	res1, err := srv.PostToBoard(ctx, boardID, "coordinator", "Starting work, no mentions yet.")
	if err != nil {
		t.Fatal(err)
	}
	if res1.Post.Seq != 1 || len(res1.Woken) != 0 {
		t.Fatalf("expected seq=1 woken=[], got seq=%d woken=%v", res1.Post.Seq, res1.Woken)
	}

	res2, err := srv.PostToBoard(ctx, boardID, "coordinator", "@backend fix token lock, also @coordinator self-tag ignored")
	if err != nil {
		t.Fatal(err)
	}
	if res2.Post.Seq != 2 || !slices.Equal(res2.Woken, []string{"backend"}) {
		t.Fatalf("expected seq=2 woken=[backend], got seq=%d woken=%v", res2.Post.Seq, res2.Woken)
	}

	dispMu.Lock()
	if len(*dispatches) != 1 {
		dispMu.Unlock()
		t.Fatalf("expected 1 dispatch, got %d", len(*dispatches))
	}
	d1 := (*dispatches)[0]
	dispMu.Unlock()

	if d1.Board == nil || d1.Board.RosterName != "backend" || d1.Board.ReadUpToSeq != 2 {
		t.Fatalf("unexpected board meta: %+v", d1.Board)
	}
	if !strings.Contains(d1.Prompt, "#1 @coordinator:") || !strings.Contains(d1.Prompt, "#2 @coordinator:") {
		t.Fatalf("expected unread posts #1 and #2 in prompt, got:\n%s", d1.Prompt)
	}

	if err := srv.OnBoardRunComplete(ctx, boardID, "backend", 2); err != nil {
		t.Fatal(err)
	}

	afterComplete, err := srv.GetBoardDetail(ctx, boardID)
	if err != nil {
		t.Fatal(err)
	}
	var backendMember BoardMemberView
	for _, m := range afterComplete.Members {
		if m.RosterName == "backend" {
			backendMember = m
		}
	}
	if backendMember.State != "waiting" || backendMember.LastReadSeq != 2 {
		t.Fatalf("expected backend waiting at seq 2, got state=%s last_read=%d", backendMember.State, backendMember.LastReadSeq)
	}

	res3, err := srv.PostToBoard(ctx, boardID, "coordinator", "@all sync check")
	if err != nil {
		t.Fatal(err)
	}
	if res3.Post.Seq != 3 || !slices.Equal(res3.Woken, []string{"backend", "verifier"}) {
		t.Fatalf("expected seq=3 woken=[backend verifier], got seq=%d woken=%v", res3.Post.Seq, res3.Woken)
	}

	dispMu.Lock()
	if len(*dispatches) != 3 {
		dispMu.Unlock()
		t.Fatalf("expected 3 total dispatches, got %d", len(*dispatches))
	}
	dBackend2 := (*dispatches)[1]
	dVerifier1 := (*dispatches)[2]
	dispMu.Unlock()

	if strings.Contains(dBackend2.Prompt, "#1 ") || strings.Contains(dBackend2.Prompt, "#2 ") || !strings.Contains(dBackend2.Prompt, "#3 @coordinator:") {
		t.Fatalf("expected backend second wake to include ONLY #3, got:\n%s", dBackend2.Prompt)
	}
	if !strings.Contains(dVerifier1.Prompt, "#1 ") || !strings.Contains(dVerifier1.Prompt, "#2 ") || !strings.Contains(dVerifier1.Prompt, "#3 ") {
		t.Fatalf("expected verifier first wake to include #1..#3, got:\n%s", dVerifier1.Prompt)
	}
}

func TestBoardDoubleDispatchPreventionWhileWorking(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	srv, _, dispatches, dispMu := newTestBoardServer(&now)

	detail, err := srv.CreateBoard(ctx, CreateBoardRequest{Title: "lock-test"})
	if err != nil {
		t.Fatal(err)
	}
	boardID := detail.Board.ID
	if _, _, err := srv.AddBoardMember(ctx, boardID, AddBoardMemberRequest{RosterName: "backend"}); err != nil {
		t.Fatal(err)
	}

	if _, err := srv.PostToBoard(ctx, boardID, "coordinator", "@backend first task"); err != nil {
		t.Fatal(err)
	}
	res2, err := srv.PostToBoard(ctx, boardID, "coordinator", "@backend second task while working")
	if err != nil {
		t.Fatal(err)
	}
	res3, err := srv.PostToBoard(ctx, boardID, "coordinator", "@backend third task while working")
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Woken) != 0 || len(res3.Woken) != 0 {
		t.Fatalf("expected zero wakes while backend is working, got %v and %v", res2.Woken, res3.Woken)
	}

	dispMu.Lock()
	if len(*dispatches) != 1 {
		dispMu.Unlock()
		t.Fatalf("expected exactly 1 dispatch while working, got %d", len(*dispatches))
	}
	dispMu.Unlock()

	if err := srv.OnBoardRunComplete(ctx, boardID, "backend", 1); err != nil {
		t.Fatal(err)
	}

	dispMu.Lock()
	if len(*dispatches) != 2 {
		dispMu.Unlock()
		t.Fatalf("expected follow-up dispatch on completion for queued mentions, got %d", len(*dispatches))
	}
	d2 := (*dispatches)[1]
	dispMu.Unlock()

	if d2.Board == nil || d2.Board.ReadUpToSeq != 3 {
		t.Fatalf("expected follow-up read_up_to_seq=3, got %+v", d2.Board)
	}
	if strings.Contains(d2.Prompt, "#1 ") || !strings.Contains(d2.Prompt, "#2 ") || !strings.Contains(d2.Prompt, "#3 ") {
		t.Fatalf("expected batched unread posts #2 and #3 only, got:\n%s", d2.Prompt)
	}

	if err := srv.OnBoardRunComplete(ctx, boardID, "backend", 3); err != nil {
		t.Fatal(err)
	}
	finalDetail, err := srv.GetBoardDetail(ctx, boardID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range finalDetail.Members {
		if m.RosterName == "backend" {
			if m.State != "waiting" || m.LastReadSeq != 3 {
				t.Fatalf("expected backend waiting at seq 3, got state=%s last_read=%d", m.State, m.LastReadSeq)
			}
		}
	}
}

func TestBoardWatchdogDebounceAndStallNudge(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	srv, _, dispatches, dispMu := newTestBoardServer(&now)

	detail, err := srv.CreateBoard(ctx, CreateBoardRequest{Title: "watchdog-test", IncludeMonitor: true})
	if err != nil {
		t.Fatal(err)
	}
	boardID := detail.Board.ID
	if _, _, err := srv.AddBoardMember(ctx, boardID, AddBoardMemberRequest{RosterName: "backend"}); err != nil {
		t.Fatal(err)
	}

	if _, err := srv.PostToBoard(ctx, boardID, "coordinator", "@backend start work"); err != nil {
		t.Fatal(err)
	}

	now = now.Add(6 * time.Minute)
	nudged, err := srv.RunBoardMonitorTick(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if nudged != 0 {
		t.Fatalf("expected 0 nudges while backend is working, got %d", nudged)
	}

	if err := srv.OnBoardRunComplete(ctx, boardID, "backend", 1); err != nil {
		t.Fatal(err)
	}

	now = now.Add(4 * time.Minute)
	nudged, err = srv.RunBoardMonitorTick(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if nudged != 0 {
		t.Fatalf("expected 0 nudges before 5m idle window, got %d", nudged)
	}

	now = now.Add(2 * time.Minute)
	nudged, err = srv.RunBoardMonitorTick(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if nudged != 1 {
		t.Fatalf("expected 1 watchdog nudge when all members waiting past wake_at, got %d", nudged)
	}

	dispMu.Lock()
	last := (*dispatches)[len(*dispatches)-1]
	dispMu.Unlock()
	if last.Board == nil || last.Board.RosterName != "monitor" {
		t.Fatalf("expected @monitor to be woken by watchdog, got %+v", last.Board)
	}

	now = now.Add(10 * time.Minute)
	nudgedAgain, err := srv.RunBoardMonitorTick(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if nudgedAgain != 0 {
		t.Fatalf("expected debounced watchdog not to re-nudge before next post, got %d", nudgedAgain)
	}
}

func TestBoardToolsAndHTTPAPI(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	srv, ms, dispatches, dispMu := newTestBoardServer(&now)

	existingAgentID := uuid.NewString()
	existingThreadID := uuid.NewString()
	_ = ms.WithBoardTx(ctx, func(tx BoardTx) error {
		_, err := tx.CreateAgent(ctx, sqlcgen.CreateAgentParams{
			ID:                  existingAgentID,
			Name:                "lead",
			Lifecycle:           "always_on",
			SandboxMode:         "lazy",
			Provider:            "pi",
			Model:               "google-ai-ultra/gemini-4-neon",
			AllowedIntegrations: []byte(`["docs","agents"]`),
		})
		if err != nil {
			return err
		}
		_, err = tx.CreateThread(ctx, sqlcgen.CreateThreadParams{
			ID:       existingThreadID,
			AgentID:  existingAgentID,
			IssueKey: "MAE-99",
			Title:    "Auth Refactor",
		})
		return err
	})

	mux := http.NewServeMux()
	srv.NewHumaAPI(mux)

	promoteReq := httptest.NewRequest(http.MethodPost, "/api/v1/threads/"+existingThreadID+"/promote-board", bytes.NewBufferString(`{}`))
	promoteReq.Header.Set("Content-Type", "application/json")
	promoteRec := httptest.NewRecorder()
	mux.ServeHTTP(promoteRec, promoteReq)
	if promoteRec.Code != http.StatusOK {
		t.Fatalf("promote-board failed (%d): %s", promoteRec.Code, promoteRec.Body.String())
	}
	var promoted BoardDetail
	if err := json.Unmarshal(promoteRec.Body.Bytes(), &promoted); err != nil {
		t.Fatal(err)
	}
	if promoted.Board.Title != "mae-99" || len(promoted.Members) != 1 || promoted.Members[0].RosterName != "coordinator" {
		t.Fatalf("unexpected promoted board: %+v", promoted)
	}

	coordAgent, _ := ms.GetAgent(ctx, existingAgentID)
	addOut, err := srv.execFlockrTool(ctx, coordAgent, existingThreadID, "run-1", llm.ToolCall{
		ID: "tc-1",
		Function: llm.ToolFunction{
			Name:      "swarm_manage",
			Arguments: `{"action":"add","name":"backend","brief":"Own internal/auth and fix refresh race."}`,
		},
	})
	if err != nil {
		t.Fatalf("swarm_manage add failed: %v", err)
	}
	if !strings.Contains(addOut, "added @backend") || !strings.Contains(addOut, "posted #1") {
		t.Fatalf("unexpected swarm_manage add output: %s", addOut)
	}

	detail, err := srv.GetBoardDetail(ctx, promoted.Board.ID)
	if err != nil {
		t.Fatal(err)
	}
	var backendView BoardMemberView
	for _, m := range detail.Members {
		if m.RosterName == "backend" {
			backendView = m
		}
	}
	backendAgent, _ := ms.GetAgent(ctx, backendView.AgentID)

	if _, err := srv.execFlockrTool(ctx, backendAgent, backendView.ThreadID, "run-2", llm.ToolCall{
		ID: "tc-2",
		Function: llm.ToolFunction{
			Name:      "swarm_manage",
			Arguments: `{"action":"done"}`,
		},
	}); err == nil {
		t.Fatalf("expected non-coordinator swarm_manage call to fail")
	}

	postOut, err := srv.execFlockrTool(ctx, backendAgent, backendView.ThreadID, "run-2", llm.ToolCall{
		ID: "tc-3",
		Function: llm.ToolFunction{
			Name:      "board_post",
			Arguments: `{"body":"Fixed lock scope. @coordinator ready to review."}`,
		},
	})
	if err != nil {
		t.Fatalf("board_post failed: %v", err)
	}
	if !strings.Contains(postOut, "posted #2") || !strings.Contains(postOut, "coordinator") {
		t.Fatalf("unexpected board_post output: %s", postOut)
	}

	if _, err := srv.execFlockrTool(ctx, coordAgent, existingThreadID, "run-3", llm.ToolCall{
		ID: "tc-4",
		Function: llm.ToolFunction{
			Name:      "swarm_manage",
			Arguments: `{"action":"kill","name":"backend"}`,
		},
	}); err != nil {
		t.Fatalf("swarm_manage kill failed: %v", err)
	}

	dmReq := httptest.NewRequest(http.MethodPost, "/api/v1/threads/"+backendView.ThreadID+"/messages", bytes.NewBufferString(`{"content":"private steer"}`))
	dmReq.Header.Set("Content-Type", "application/json")
	dmRec := httptest.NewRecorder()
	mux.ServeHTTP(dmRec, dmReq)
	if dmRec.Code != http.StatusOK {
		t.Fatalf("thread DM failed (%d): %s", dmRec.Code, dmRec.Body.String())
	}

	doneReq := httptest.NewRequest(http.MethodPost, "/api/v1/boards/"+promoted.Board.ID+"/done", nil)
	doneRec := httptest.NewRecorder()
	mux.ServeHTTP(doneRec, doneReq)
	if doneRec.Code != http.StatusOK {
		t.Fatalf("board done failed (%d): %s", doneRec.Code, doneRec.Body.String())
	}

	var wg sync.WaitGroup
	detail2, _ := srv.CreateBoard(ctx, CreateBoardRequest{Title: "race-board"})
	for i := range 8 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, _ = srv.PostToBoard(ctx, detail2.Board.ID, "simon", fmt.Sprintf("concurrent post %d", n))
		}(i)
	}
	wg.Wait()
	racePosts, _ := ms.ListBoardPosts(ctx, detail2.Board.ID)
	if len(racePosts) != 8 {
		t.Fatalf("expected 8 sequential posts, got %d", len(racePosts))
	}
	for i, p := range racePosts {
		if int(p.Seq) != i+1 {
			t.Fatalf("expected seq %d, got %d", i+1, p.Seq)
		}
	}

	dispMu.Lock()
	if len(*dispatches) < 3 {
		dispMu.Unlock()
		t.Fatalf("expected at least 3 dispatches across workflow, got %d", len(*dispatches))
	}
	dispMu.Unlock()
}
