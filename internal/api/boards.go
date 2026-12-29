package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simonbalfe/flockr/internal/llm"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
	"github.com/simonbalfe/flockr/pkg/sandbox"
)

const (
	boardMonitorDelay    = 5 * time.Minute
	boardMonitorInterval = 30 * time.Second
)

var (
	boardMentionRe    = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_])@([a-zA-Z0-9][a-zA-Z0-9_-]{0,31})`)
	boardRosterNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

type BoardTurnMeta struct {
	BoardID     string `json:"board_id"`
	RosterName  string `json:"roster_name"`
	ReadUpToSeq int32  `json:"read_up_to_seq"`
}

type boardDispatchJob struct {
	Agent       sqlcgen.ActorsAgent
	ThreadID    string
	RunID       string
	Prompt      string
	BoardID     string
	RosterName  string
	ReadUpToSeq int32
}

type BoardMemberView struct {
	BoardID     string    `json:"board_id"`
	RosterName  string    `json:"roster_name"`
	AgentID     string    `json:"agent_id"`
	ThreadID    string    `json:"thread_id"`
	Role        string    `json:"role"`
	State       string    `json:"state"`
	LastReadSeq int32     `json:"last_read_seq"`
	CreatedAt   time.Time `json:"created_at"`
	AgentName   string    `json:"agent_name"`
	Model       string    `json:"model"`
	Provider    string    `json:"provider"`
	RepoRef     string    `json:"repo_ref"`
	SandboxMode string    `json:"sandbox_mode"`
}

type BoardSummary struct {
	ID                  string     `json:"id"`
	Title               string     `json:"title"`
	IssueKey            string     `json:"issue_key"`
	CoordinatorThreadID *string    `json:"coordinator_thread_id"`
	Status              string     `json:"status"`
	MonitorWakeAt       *time.Time `json:"monitor_wake_at"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	MemberCount         int        `json:"member_count"`
	WorkingCount        int        `json:"working_count"`
	PostCount           int        `json:"post_count"`
	LastPostSeq         int32      `json:"last_post_seq"`
}

type BoardDetail struct {
	Board   sqlcgen.ActorsBoard       `json:"board"`
	Members []BoardMemberView         `json:"members"`
	Posts   []sqlcgen.ActorsBoardPost `json:"posts"`
}

type PostToBoardResult struct {
	Post  sqlcgen.ActorsBoardPost `json:"post"`
	Woken []string                `json:"woken"`
}

type CreateBoardRequest struct {
	Title              string
	IssueKey           string
	CoordinatorAgentID string
	Model              string
	RepoRef            string
	InitialPrompt      string
	IncludeMonitor     bool
}

type AddBoardMemberRequest struct {
	RosterName string
	AgentID    string
	Role       string
	Model      string
	RepoRef    string
	Brief      string
	SenderName string
}

type BoardTx interface {
	GetBoardForUpdate(ctx context.Context, id string) (sqlcgen.ActorsBoard, error)
	GetBoardByCoordinatorThread(ctx context.Context, coordinatorThreadID *string) (sqlcgen.ActorsBoard, error)
	CreateBoard(ctx context.Context, arg sqlcgen.CreateBoardParams) (sqlcgen.ActorsBoard, error)
	UpdateBoardStatus(ctx context.Context, arg sqlcgen.UpdateBoardStatusParams) (sqlcgen.ActorsBoard, error)
	TouchBoardMonitorWake(ctx context.Context, arg sqlcgen.TouchBoardMonitorWakeParams) error
	ListBoardMembersForUpdate(ctx context.Context, boardID string) ([]sqlcgen.ActorsBoardMember, error)
	GetBoardMember(ctx context.Context, arg sqlcgen.GetBoardMemberParams) (sqlcgen.ActorsBoardMember, error)
	GetBoardMemberByThread(ctx context.Context, threadID string) (sqlcgen.ActorsBoardMember, error)
	UpsertBoardMember(ctx context.Context, arg sqlcgen.UpsertBoardMemberParams) (sqlcgen.ActorsBoardMember, error)
	UpdateBoardMemberState(ctx context.Context, arg sqlcgen.UpdateBoardMemberStateParams) (sqlcgen.ActorsBoardMember, error)
	KillBoardMember(ctx context.Context, arg sqlcgen.KillBoardMemberParams) (sqlcgen.ActorsBoardMember, error)
	MaxBoardPostSeq(ctx context.Context, boardID string) (int32, error)
	InsertBoardPost(ctx context.Context, arg sqlcgen.InsertBoardPostParams) (sqlcgen.ActorsBoardPost, error)
	ListBoardPostsAfter(ctx context.Context, arg sqlcgen.ListBoardPostsAfterParams) ([]sqlcgen.ActorsBoardPost, error)
	GetAgent(ctx context.Context, id string) (sqlcgen.ActorsAgent, error)
	ListAgents(ctx context.Context) ([]sqlcgen.ActorsAgent, error)
	CreateAgent(ctx context.Context, arg sqlcgen.CreateAgentParams) (sqlcgen.ActorsAgent, error)
	GetThread(ctx context.Context, id string) (sqlcgen.ActorsThread, error)
	ListAgentThreads(ctx context.Context, agentID string) ([]sqlcgen.ActorsThread, error)
	CreateThread(ctx context.Context, arg sqlcgen.CreateThreadParams) (sqlcgen.ActorsThread, error)
	CreateRun(ctx context.Context, arg sqlcgen.CreateRunParams) (sqlcgen.ActorsRun, error)
	InsertMessage(ctx context.Context, arg sqlcgen.InsertMessageParams) (sqlcgen.ActorsMessage, error)
}

type BoardStore interface {
	WithBoardTx(ctx context.Context, fn func(tx BoardTx) error) error
	ListBoards(ctx context.Context) ([]sqlcgen.ActorsBoard, error)
	GetBoard(ctx context.Context, id string) (sqlcgen.ActorsBoard, error)
	ListBoardMembers(ctx context.Context, boardID string) ([]sqlcgen.ActorsBoardMember, error)
	GetBoardMemberByThread(ctx context.Context, threadID string) (sqlcgen.ActorsBoardMember, error)
	ListBoardPosts(ctx context.Context, boardID string) ([]sqlcgen.ActorsBoardPost, error)
	ListDueMonitorBoards(ctx context.Context) ([]sqlcgen.ActorsBoard, error)
	GetAgent(ctx context.Context, id string) (sqlcgen.ActorsAgent, error)
	ListAgents(ctx context.Context) ([]sqlcgen.ActorsAgent, error)
	GetThread(ctx context.Context, id string) (sqlcgen.ActorsThread, error)
	ListThreadMessages(ctx context.Context, threadID string) ([]sqlcgen.ActorsMessage, error)
}

type pgBoardStore struct {
	pool    *pgxpool.Pool
	queries *sqlcgen.Queries
}

func (p *pgBoardStore) WithBoardTx(ctx context.Context, fn func(tx BoardTx) error) error {
	if p.pool == nil {
		return fn(p.queries)
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(p.queries.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *pgBoardStore) ListBoards(ctx context.Context) ([]sqlcgen.ActorsBoard, error) {
	return p.queries.ListBoards(ctx)
}

func (p *pgBoardStore) GetBoard(ctx context.Context, id string) (sqlcgen.ActorsBoard, error) {
	return p.queries.GetBoard(ctx, id)
}

func (p *pgBoardStore) ListBoardMembers(ctx context.Context, boardID string) ([]sqlcgen.ActorsBoardMember, error) {
	return p.queries.ListBoardMembers(ctx, boardID)
}

func (p *pgBoardStore) GetBoardMemberByThread(ctx context.Context, threadID string) (sqlcgen.ActorsBoardMember, error) {
	return p.queries.GetBoardMemberByThread(ctx, threadID)
}

func (p *pgBoardStore) ListBoardPosts(ctx context.Context, boardID string) ([]sqlcgen.ActorsBoardPost, error) {
	return p.queries.ListBoardPosts(ctx, boardID)
}

func (p *pgBoardStore) ListDueMonitorBoards(ctx context.Context) ([]sqlcgen.ActorsBoard, error) {
	return p.queries.ListDueMonitorBoards(ctx)
}

func (p *pgBoardStore) GetAgent(ctx context.Context, id string) (sqlcgen.ActorsAgent, error) {
	return p.queries.GetAgent(ctx, id)
}

func (p *pgBoardStore) ListAgents(ctx context.Context) ([]sqlcgen.ActorsAgent, error) {
	return p.queries.ListAgents(ctx)
}

func (p *pgBoardStore) GetThread(ctx context.Context, id string) (sqlcgen.ActorsThread, error) {
	return p.queries.GetThread(ctx, id)
}

func (p *pgBoardStore) ListThreadMessages(ctx context.Context, threadID string) ([]sqlcgen.ActorsMessage, error) {
	return p.queries.ListThreadMessages(ctx, threadID)
}

func (s *Server) getBoardStore() BoardStore {
	if s.boardStore != nil {
		return s.boardStore
	}
	if s.PG == nil {
		return nil
	}
	return &pgBoardStore{pool: s.PGPool, queries: s.PG}
}

func (s *Server) boardNow() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) dispatchBoardTurn(job boardDispatchJob) {
	meta := &BoardTurnMeta{
		BoardID:     job.BoardID,
		RosterName:  job.RosterName,
		ReadUpToSeq: job.ReadUpToSeq,
	}
	if s.boardDispatch != nil {
		s.boardDispatch(job.Agent, job.ThreadID, job.RunID, job.Prompt, meta)
		return
	}
	s.startBoardAgentTurn(job.Agent, job.ThreadID, job.RunID, job.Prompt, meta)
}

func stripCodeSpans(body string) string {
	var out strings.Builder
	out.Grow(len(body))
	inFence := false
	inInline := false
	for i := 0; i < len(body); i++ {
		if !inInline && i+2 < len(body) && body[i] == '`' && body[i+1] == '`' && body[i+2] == '`' {
			inFence = !inFence
			i += 2
			out.WriteByte(' ')
			continue
		}
		if !inFence && body[i] == '`' {
			inInline = !inInline
			out.WriteByte(' ')
			continue
		}
		if !inFence && !inInline {
			out.WriteByte(body[i])
		}
	}
	return out.String()
}

func parseBoardMentions(body string) []string {
	matches := boardMentionRe.FindAllStringSubmatch(stripCodeSpans(body), -1)
	if len(matches) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(m[1]))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

func normalizeRosterName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if !boardRosterNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid roster name %q (use lowercase letters, digits, - or _)", raw)
	}
	switch name {
	case "all", "system":
		return "", fmt.Errorf("roster name %q is reserved", name)
	}
	return name, nil
}

func normalizeSenderName(raw string) string {
	s := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if s == "" {
		return "simon"
	}
	return s
}

func boardSlug(title string) string {
	lower := strings.ToLower(strings.TrimSpace(title))
	var sb strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			prevDash = false
		} else if !prevDash && sb.Len() > 0 {
			sb.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(sb.String(), "-")
	if slug == "" {
		return "board"
	}
	if len(slug) > 24 {
		slug = strings.TrimRight(slug[:24], "-")
	}
	return slug
}

func uniqueBoardAgentName(existing []sqlcgen.ActorsAgent, boardTitle, rosterName string) string {
	taken := make(map[string]struct{}, len(existing))
	for _, a := range existing {
		taken[strings.ToLower(a.Name)] = struct{}{}
	}
	base := fmt.Sprintf("%s-%s", boardSlug(boardTitle), rosterName)
	if _, exists := taken[strings.ToLower(base)]; !exists {
		return base
	}
	for range 8 {
		candidate := fmt.Sprintf("%s-%s", base, uuid.NewString()[:6])
		if _, exists := taken[strings.ToLower(candidate)]; !exists {
			return candidate
		}
	}
	return fmt.Sprintf("%s-%s", base, uuid.NewString())
}

func postMentionsMember(mentions []string, senderName, rosterName string) bool {
	if strings.EqualFold(senderName, rosterName) {
		return false
	}
	target := strings.ToLower(rosterName)
	for _, m := range mentions {
		lm := strings.ToLower(m)
		if lm == target || (lm == "all" && target != "monitor") {
			return true
		}
	}
	return false
}

func formatBoardWakePrompt(board sqlcgen.ActorsBoard, member sqlcgen.ActorsBoardMember, unread []sqlcgen.ActorsBoardPost) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("[Board #%s | You are @%s]\n", board.Title, member.RosterName))
	if len(unread) > 0 {
		sb.WriteString(fmt.Sprintf("Unread board posts (#%d..#%d):\n", unread[0].Seq, unread[len(unread)-1].Seq))
		for _, p := range unread {
			sb.WriteString(fmt.Sprintf("#%d @%s: %s\n", p.Seq, p.SenderName, p.Body))
		}
	}
	sb.WriteString("\nPost handoffs and updates to the shared board using board_post(body) and tag the next @member (or @coordinator). Your final text response stays in your private thread.")
	return sb.String()
}

func (s *Server) stopSandboxIfUnshared(ctx context.Context, ag sqlcgen.ActorsAgent) {
	if s.Sandbox == nil {
		return
	}
	sbxKey := sandboxKeyForAgent(ag)
	shared := false
	if s.PG != nil {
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
	}
	if shared {
		return
	}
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

func (s *Server) enrichBoardMembers(ctx context.Context, bs BoardStore, members []sqlcgen.ActorsBoardMember) []BoardMemberView {
	agents, _ := bs.ListAgents(ctx)
	byID := make(map[string]sqlcgen.ActorsAgent, len(agents))
	for _, a := range agents {
		byID[a.ID] = a
	}
	views := make([]BoardMemberView, 0, len(members))
	for _, m := range members {
		ag := byID[m.AgentID]
		views = append(views, BoardMemberView{
			BoardID:     m.BoardID,
			RosterName:  m.RosterName,
			AgentID:     m.AgentID,
			ThreadID:    m.ThreadID,
			Role:        m.Role,
			State:       m.State,
			LastReadSeq: m.LastReadSeq,
			CreatedAt:   m.CreatedAt,
			AgentName:   ag.Name,
			Model:       ag.Model,
			Provider:    ag.Provider,
			RepoRef:     ag.RepoRef,
			SandboxMode: ag.SandboxMode,
		})
	}
	return views
}

func (s *Server) ListBoardSummaries(ctx context.Context) ([]BoardSummary, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, fmt.Errorf("board store is not configured")
	}
	boards, err := bs.ListBoards(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BoardSummary, 0, len(boards))
	for _, b := range boards {
		members, _ := bs.ListBoardMembers(ctx, b.ID)
		posts, _ := bs.ListBoardPosts(ctx, b.ID)
		working := 0
		activeMembers := 0
		for _, m := range members {
			if m.State != "killed" {
				activeMembers++
			}
			if m.State == "working" {
				working++
			}
		}
		var lastSeq int32
		if len(posts) > 0 {
			lastSeq = posts[len(posts)-1].Seq
		}
		out = append(out, BoardSummary{
			ID:                  b.ID,
			Title:               b.Title,
			IssueKey:            b.IssueKey,
			CoordinatorThreadID: b.CoordinatorThreadID,
			Status:              b.Status,
			MonitorWakeAt:       b.MonitorWakeAt,
			CreatedAt:           b.CreatedAt,
			UpdatedAt:           b.UpdatedAt,
			MemberCount:         activeMembers,
			WorkingCount:        working,
			PostCount:           len(posts),
			LastPostSeq:         lastSeq,
		})
	}
	return out, nil
}

func (s *Server) GetBoardDetail(ctx context.Context, boardID string) (*BoardDetail, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, fmt.Errorf("board store is not configured")
	}
	board, err := bs.GetBoard(ctx, boardID)
	if err != nil {
		return nil, err
	}
	members, err := bs.ListBoardMembers(ctx, boardID)
	if err != nil {
		return nil, err
	}
	posts, err := bs.ListBoardPosts(ctx, boardID)
	if err != nil {
		return nil, err
	}
	if posts == nil {
		posts = []sqlcgen.ActorsBoardPost{}
	}
	return &BoardDetail{
		Board:   board,
		Members: s.enrichBoardMembers(ctx, bs, members),
		Posts:   posts,
	}, nil
}

func (s *Server) CreateBoard(ctx context.Context, req CreateBoardRequest) (*BoardDetail, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, fmt.Errorf("board store is not configured")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, fmt.Errorf("title is required")
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = llm.DefaultModel
	}
	repoRef := strings.TrimSpace(req.RepoRef)
	issueKey := strings.TrimSpace(req.IssueKey)
	wakeAt := s.boardNow().Add(boardMonitorDelay)

	var boardID string
	err := bs.WithBoardTx(ctx, func(tx BoardTx) error {
		var coordAgent sqlcgen.ActorsAgent
		var err error
		if strings.TrimSpace(req.CoordinatorAgentID) != "" {
			coordAgent, err = tx.GetAgent(ctx, strings.TrimSpace(req.CoordinatorAgentID))
			if err != nil {
				return fmt.Errorf("coordinator agent not found: %w", err)
			}
		} else {
			existing, lerr := tx.ListAgents(ctx)
			if lerr != nil {
				return lerr
			}
			allowedJSON, _ := json.Marshal(defaultAllowedIntegrations("lazy", repoRef, nil))
			coordAgent, err = tx.CreateAgent(ctx, sqlcgen.CreateAgentParams{
				ID:                  uuid.NewString(),
				Name:                uniqueBoardAgentName(existing, title, "coordinator"),
				Lifecycle:           "spawn_per_key",
				WebhookRule:         "",
				SandboxMode:         "lazy",
				Role:                fmt.Sprintf("Swarm coordinator for board #%s", title),
				Provider:            "pi",
				Model:               model,
				RepoRef:             repoRef,
				AllowedIntegrations: allowedJSON,
			})
			if err != nil {
				return err
			}
		}

		coordThread, err := tx.CreateThread(ctx, sqlcgen.CreateThreadParams{
			ID:           uuid.NewString(),
			AgentID:      coordAgent.ID,
			IssueKey:     issueKey,
			Title:        fmt.Sprintf("#%s (@coordinator)", title),
			AcpSessionID: "",
		})
		if err != nil {
			return err
		}

		board, err := tx.CreateBoard(ctx, sqlcgen.CreateBoardParams{
			ID:                  uuid.NewString(),
			Title:               title,
			IssueKey:            issueKey,
			CoordinatorThreadID: &coordThread.ID,
			Status:              "active",
			MonitorWakeAt:       &wakeAt,
		})
		if err != nil {
			return err
		}
		boardID = board.ID

		if _, err := tx.UpsertBoardMember(ctx, sqlcgen.UpsertBoardMemberParams{
			BoardID:     board.ID,
			RosterName:  "coordinator",
			AgentID:     coordAgent.ID,
			ThreadID:    coordThread.ID,
			Role:        "coordinator",
			State:       "waiting",
			LastReadSeq: 0,
		}); err != nil {
			return err
		}

		if req.IncludeMonitor {
			existing, lerr := tx.ListAgents(ctx)
			if lerr != nil {
				return lerr
			}
			allowedJSON, _ := json.Marshal([]string{"docs"})
			monitorModel := strings.TrimSpace(coordAgent.Model)
			if monitorModel == "" {
				fallback, ok := defaultModelForProvider(coordAgent.Provider)
				if !ok {
					return fmt.Errorf("model is required for provider %s", coordAgent.Provider)
				}
				monitorModel = fallback
			}
			monAgent, merr := tx.CreateAgent(ctx, sqlcgen.CreateAgentParams{
				ID:                  uuid.NewString(),
				Name:                uniqueBoardAgentName(existing, title, "monitor"),
				Lifecycle:           "spawn_per_key",
				WebhookRule:         "",
				SandboxMode:         "none",
				Role:                fmt.Sprintf("Watchdog monitor for board #%s. When woken on stall, read the feed and tag the one member who can unblock progress or @coordinator to close.", title),
				Provider:            coordAgent.Provider,
				Model:               monitorModel,
				RepoRef:             "",
				AllowedIntegrations: allowedJSON,
			})
			if merr != nil {
				return merr
			}
			monThread, terr := tx.CreateThread(ctx, sqlcgen.CreateThreadParams{
				ID:           uuid.NewString(),
				AgentID:      monAgent.ID,
				IssueKey:     issueKey,
				Title:        fmt.Sprintf("#%s (@monitor)", title),
				AcpSessionID: "",
			})
			if terr != nil {
				return terr
			}
			if _, uerr := tx.UpsertBoardMember(ctx, sqlcgen.UpsertBoardMemberParams{
				BoardID:     board.ID,
				RosterName:  "monitor",
				AgentID:     monAgent.ID,
				ThreadID:    monThread.ID,
				Role:        "monitor",
				State:       "waiting",
				LastReadSeq: 0,
			}); uerr != nil {
				return uerr
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	if prompt := strings.TrimSpace(req.InitialPrompt); prompt != "" {
		mentions := parseBoardMentions(prompt)
		body := prompt
		if !slices.Contains(mentions, "coordinator") && !slices.Contains(mentions, "all") {
			body = "@coordinator " + prompt
		}
		if _, err := s.PostToBoard(ctx, boardID, "simon", body); err != nil {
			return nil, err
		}
	}

	s.emit("boards")
	s.emit("agents")
	return s.GetBoardDetail(ctx, boardID)
}

func (s *Server) PromoteThreadToBoard(ctx context.Context, threadID, title, issueKey string) (*BoardDetail, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, fmt.Errorf("board store is not configured")
	}
	var boardID string
	wakeAt := s.boardNow().Add(boardMonitorDelay)
	err := bs.WithBoardTx(ctx, func(tx BoardTx) error {
		thread, err := tx.GetThread(ctx, threadID)
		if err != nil {
			return fmt.Errorf("thread not found: %w", err)
		}
		if existing, berr := tx.GetBoardByCoordinatorThread(ctx, &thread.ID); berr == nil && existing.Status == "active" {
			boardID = existing.ID
			return nil
		}
		ag, err := tx.GetAgent(ctx, thread.AgentID)
		if err != nil {
			return fmt.Errorf("thread agent not found: %w", err)
		}
		boardTitle := strings.TrimSpace(title)
		if boardTitle == "" {
			if strings.TrimSpace(thread.IssueKey) != "" {
				boardTitle = strings.ToLower(strings.TrimSpace(thread.IssueKey))
			} else if strings.TrimSpace(thread.Title) != "" && !strings.EqualFold(strings.TrimSpace(thread.Title), "Main") {
				boardTitle = strings.TrimSpace(thread.Title)
			} else {
				boardTitle = ag.Name + "-swarm"
			}
		}
		key := strings.TrimSpace(issueKey)
		if key == "" {
			key = thread.IssueKey
		}
		board, err := tx.CreateBoard(ctx, sqlcgen.CreateBoardParams{
			ID:                  uuid.NewString(),
			Title:               boardTitle,
			IssueKey:            key,
			CoordinatorThreadID: &thread.ID,
			Status:              "active",
			MonitorWakeAt:       &wakeAt,
		})
		if err != nil {
			return err
		}
		boardID = board.ID
		_, err = tx.UpsertBoardMember(ctx, sqlcgen.UpsertBoardMemberParams{
			BoardID:     board.ID,
			RosterName:  "coordinator",
			AgentID:     ag.ID,
			ThreadID:    thread.ID,
			Role:        "coordinator",
			State:       "waiting",
			LastReadSeq: 0,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.emit("boards")
	return s.GetBoardDetail(ctx, boardID)
}

func (s *Server) AddBoardMember(ctx context.Context, boardID string, req AddBoardMemberRequest) (*BoardMemberView, *PostToBoardResult, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, nil, fmt.Errorf("board store is not configured")
	}
	rosterName, err := normalizeRosterName(req.RosterName)
	if err != nil {
		return nil, nil, err
	}
	role := strings.TrimSpace(req.Role)
	if role == "" {
		if rosterName == "monitor" {
			role = "monitor"
		} else {
			role = "worker"
		}
	}

	var member sqlcgen.ActorsBoardMember
	var memberAgent sqlcgen.ActorsAgent
	err = bs.WithBoardTx(ctx, func(tx BoardTx) error {
		board, err := tx.GetBoardForUpdate(ctx, boardID)
		if err != nil {
			return fmt.Errorf("board not found: %w", err)
		}
		if board.Status == "done" {
			return fmt.Errorf("board is already done")
		}

		members, err := tx.ListBoardMembersForUpdate(ctx, boardID)
		if err != nil {
			return err
		}
		var coordAgent *sqlcgen.ActorsAgent
		for _, m := range members {
			if m.RosterName == rosterName && m.State != "killed" {
				return fmt.Errorf("member @%s already exists on this board", rosterName)
			}
			if m.Role == "coordinator" || m.RosterName == "coordinator" {
				if ag, aerr := tx.GetAgent(ctx, m.AgentID); aerr == nil {
					coordAgent = &ag
				}
			}
		}

		if strings.TrimSpace(req.AgentID) != "" {
			ag, aerr := tx.GetAgent(ctx, strings.TrimSpace(req.AgentID))
			if aerr != nil {
				return fmt.Errorf("agent not found: %w", aerr)
			}
			memberAgent = ag
		} else {
			existing, lerr := tx.ListAgents(ctx)
			if lerr != nil {
				return lerr
			}
			provider := "pi"
			if coordAgent != nil && strings.TrimSpace(coordAgent.Provider) != "" {
				provider = coordAgent.Provider
			}
			model := strings.TrimSpace(req.Model)
			if model == "" && coordAgent != nil && strings.TrimSpace(coordAgent.Model) != "" {
				model = coordAgent.Model
			}
			if model == "" {
				fallback, ok := defaultModelForProvider(provider)
				if !ok {
					return fmt.Errorf("model is required for provider %s", provider)
				}
				model = fallback
			}
			repoRef := strings.TrimSpace(req.RepoRef)
			if repoRef == "" && coordAgent != nil {
				repoRef = coordAgent.RepoRef
			}
			sandboxMode := "lazy"
			allowed := defaultAllowedIntegrations(sandboxMode, repoRef, nil)
			if role == "monitor" {
				sandboxMode = "none"
				repoRef = ""
				allowed = []string{"docs"}
			}
			allowedJSON, _ := json.Marshal(allowed)
			agentRole := strings.TrimSpace(req.Brief)
			if agentRole == "" {
				agentRole = fmt.Sprintf("Board member @%s on #%s", rosterName, board.Title)
			}
			ag, cerr := tx.CreateAgent(ctx, sqlcgen.CreateAgentParams{
				ID:                  uuid.NewString(),
				Name:                uniqueBoardAgentName(existing, board.Title, rosterName),
				Lifecycle:           "spawn_per_key",
				WebhookRule:         "",
				SandboxMode:         sandboxMode,
				Role:                agentRole,
				Provider:            provider,
				Model:               model,
				RepoRef:             repoRef,
				AllowedIntegrations: allowedJSON,
			})
			if cerr != nil {
				return cerr
			}
			memberAgent = ag
		}

		thread, terr := tx.CreateThread(ctx, sqlcgen.CreateThreadParams{
			ID:           uuid.NewString(),
			AgentID:      memberAgent.ID,
			IssueKey:     board.IssueKey,
			Title:        fmt.Sprintf("#%s (@%s)", board.Title, rosterName),
			AcpSessionID: "",
		})
		if terr != nil {
			return terr
		}

		member, err = tx.UpsertBoardMember(ctx, sqlcgen.UpsertBoardMemberParams{
			BoardID:     board.ID,
			RosterName:  rosterName,
			AgentID:     memberAgent.ID,
			ThreadID:    thread.ID,
			Role:        role,
			State:       "waiting",
			LastReadSeq: 0,
		})
		return err
	})
	if err != nil {
		return nil, nil, err
	}

	var postRes *PostToBoardResult
	if brief := strings.TrimSpace(req.Brief); brief != "" {
		sender := normalizeSenderName(req.SenderName)
		body := brief
		if !slices.Contains(parseBoardMentions(brief), rosterName) {
			body = fmt.Sprintf("@%s %s", rosterName, brief)
		}
		pr, perr := s.PostToBoard(ctx, boardID, sender, body)
		if perr != nil {
			return nil, nil, perr
		}
		postRes = pr
		if updated, gerr := bs.ListBoardMembers(ctx, boardID); gerr == nil {
			for _, m := range updated {
				if m.RosterName == rosterName {
					member = m
					break
				}
			}
		}
	}

	s.emit("boards")
	s.emit("agents")
	view := &BoardMemberView{
		BoardID:     member.BoardID,
		RosterName:  member.RosterName,
		AgentID:     member.AgentID,
		ThreadID:    member.ThreadID,
		Role:        member.Role,
		State:       member.State,
		LastReadSeq: member.LastReadSeq,
		CreatedAt:   member.CreatedAt,
		AgentName:   memberAgent.Name,
		Model:       memberAgent.Model,
		Provider:    memberAgent.Provider,
		RepoRef:     memberAgent.RepoRef,
		SandboxMode: memberAgent.SandboxMode,
	}
	return view, postRes, nil
}

func (s *Server) KillBoardMember(ctx context.Context, boardID, rawName string) (*sqlcgen.ActorsBoardMember, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, fmt.Errorf("board store is not configured")
	}
	rosterName, err := normalizeRosterName(rawName)
	if err != nil {
		return nil, err
	}
	var killed sqlcgen.ActorsBoardMember
	var targetAgent sqlcgen.ActorsAgent
	err = bs.WithBoardTx(ctx, func(tx BoardTx) error {
		if _, berr := tx.GetBoardForUpdate(ctx, boardID); berr != nil {
			return fmt.Errorf("board not found: %w", berr)
		}
		km, kerr := tx.KillBoardMember(ctx, sqlcgen.KillBoardMemberParams{
			BoardID:    boardID,
			RosterName: rosterName,
		})
		if kerr != nil {
			return fmt.Errorf("member @%s not found: %w", rosterName, kerr)
		}
		killed = km
		if ag, aerr := tx.GetAgent(ctx, km.AgentID); aerr == nil {
			targetAgent = ag
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if targetAgent.ID != "" {
		s.stopSandboxIfUnshared(ctx, targetAgent)
	}
	s.emit("boards")
	return &killed, nil
}

func (s *Server) MarkBoardDone(ctx context.Context, boardID string) (*sqlcgen.ActorsBoard, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, fmt.Errorf("board store is not configured")
	}
	var updated sqlcgen.ActorsBoard
	err := bs.WithBoardTx(ctx, func(tx BoardTx) error {
		if _, berr := tx.GetBoardForUpdate(ctx, boardID); berr != nil {
			return fmt.Errorf("board not found: %w", berr)
		}
		b, uerr := tx.UpdateBoardStatus(ctx, sqlcgen.UpdateBoardStatusParams{
			ID:            boardID,
			Status:        "done",
			MonitorWakeAt: nil,
		})
		if uerr != nil {
			return uerr
		}
		updated = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("boards")
	return &updated, nil
}

func (s *Server) PostToBoard(ctx context.Context, boardID, senderName, body string) (*PostToBoardResult, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return nil, fmt.Errorf("board store is not configured")
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return nil, fmt.Errorf("body is required")
	}
	sender := normalizeSenderName(senderName)
	mentions := parseBoardMentions(trimmed)
	wakeAt := s.boardNow().Add(boardMonitorDelay)

	var post sqlcgen.ActorsBoardPost
	var jobs []boardDispatchJob
	woken := []string{}

	err := bs.WithBoardTx(ctx, func(tx BoardTx) error {
		board, err := tx.GetBoardForUpdate(ctx, boardID)
		if err != nil {
			return fmt.Errorf("board not found: %w", err)
		}
		if board.Status == "done" {
			return fmt.Errorf("board is already done")
		}
		maxSeq, err := tx.MaxBoardPostSeq(ctx, boardID)
		if err != nil {
			return err
		}
		nextSeq := maxSeq + 1
		post, err = tx.InsertBoardPost(ctx, sqlcgen.InsertBoardPostParams{
			BoardID:    boardID,
			Seq:        nextSeq,
			SenderName: sender,
			Mentions:   mentions,
			Body:       trimmed,
		})
		if err != nil {
			return err
		}
		if err := tx.TouchBoardMonitorWake(ctx, sqlcgen.TouchBoardMonitorWakeParams{
			ID:            boardID,
			MonitorWakeAt: &wakeAt,
		}); err != nil {
			return err
		}

		members, err := tx.ListBoardMembersForUpdate(ctx, boardID)
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.State != "waiting" {
				continue
			}
			if !postMentionsMember(mentions, sender, m.RosterName) {
				continue
			}
			unread, uerr := tx.ListBoardPostsAfter(ctx, sqlcgen.ListBoardPostsAfterParams{
				BoardID: boardID,
				Seq:     m.LastReadSeq,
			})
			if uerr != nil {
				return uerr
			}
			if len(unread) == 0 {
				unread = []sqlcgen.ActorsBoardPost{post}
			}
			readUpTo := unread[len(unread)-1].Seq
			if _, serr := tx.UpdateBoardMemberState(ctx, sqlcgen.UpdateBoardMemberStateParams{
				BoardID:     boardID,
				RosterName:  m.RosterName,
				State:       "working",
				LastReadSeq: m.LastReadSeq,
			}); serr != nil {
				return serr
			}
			ag, aerr := tx.GetAgent(ctx, m.AgentID)
			if aerr != nil {
				return aerr
			}
			prompt := formatBoardWakePrompt(board, m, unread)
			runID := uuid.NewString()
			if _, rerr := tx.CreateRun(ctx, sqlcgen.CreateRunParams{
				RequestID: runID,
				AgentID:   ag.ID,
				ThreadID:  m.ThreadID,
				Prompt:    prompt,
				Status:    "running",
			}); rerr != nil {
				return rerr
			}
			if _, merr := tx.InsertMessage(ctx, sqlcgen.InsertMessageParams{
				ThreadID:   m.ThreadID,
				RunID:      &runID,
				Role:       "user",
				Content:    prompt,
				ToolCalls:  []byte("[]"),
				ToolCallID: "",
				Tokens:     0,
			}); merr != nil {
				return merr
			}
			jobs = append(jobs, boardDispatchJob{
				Agent:       ag,
				ThreadID:    m.ThreadID,
				RunID:       runID,
				Prompt:      prompt,
				BoardID:     boardID,
				RosterName:  m.RosterName,
				ReadUpToSeq: readUpTo,
			})
			woken = append(woken, m.RosterName)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	s.emit("boards")
	if len(jobs) > 0 {
		s.emit("agent-messages")
	}
	for _, job := range jobs {
		s.dispatchBoardTurn(job)
	}
	return &PostToBoardResult{Post: post, Woken: woken}, nil
}

func (s *Server) OnBoardRunComplete(ctx context.Context, boardID, rosterName string, readUpToSeq int32) error {
	bs := s.getBoardStore()
	if bs == nil {
		return nil
	}
	var nextJob *boardDispatchJob
	now := s.boardNow()
	err := bs.WithBoardTx(ctx, func(tx BoardTx) error {
		board, err := tx.GetBoardForUpdate(ctx, boardID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		member, err := tx.GetBoardMember(ctx, sqlcgen.GetBoardMemberParams{
			BoardID:    boardID,
			RosterName: rosterName,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if member.State == "killed" {
			return nil
		}
		newLastRead := member.LastReadSeq
		if readUpToSeq > newLastRead {
			newLastRead = readUpToSeq
		}
		if board.Status != "active" {
			_, err = tx.UpdateBoardMemberState(ctx, sqlcgen.UpdateBoardMemberStateParams{
				BoardID:     boardID,
				RosterName:  rosterName,
				State:       "waiting",
				LastReadSeq: newLastRead,
			})
			return err
		}

		unread, err := tx.ListBoardPostsAfter(ctx, sqlcgen.ListBoardPostsAfterParams{
			BoardID: boardID,
			Seq:     newLastRead,
		})
		if err != nil {
			return err
		}
		shouldWake := false
		for _, p := range unread {
			if postMentionsMember(p.Mentions, p.SenderName, member.RosterName) {
				shouldWake = true
				break
			}
		}
		if shouldWake {
			if _, serr := tx.UpdateBoardMemberState(ctx, sqlcgen.UpdateBoardMemberStateParams{
				BoardID:     boardID,
				RosterName:  rosterName,
				State:       "working",
				LastReadSeq: newLastRead,
			}); serr != nil {
				return serr
			}
			ag, aerr := tx.GetAgent(ctx, member.AgentID)
			if aerr != nil {
				return aerr
			}
			prompt := formatBoardWakePrompt(board, member, unread)
			runID := uuid.NewString()
			if _, rerr := tx.CreateRun(ctx, sqlcgen.CreateRunParams{
				RequestID: runID,
				AgentID:   ag.ID,
				ThreadID:  member.ThreadID,
				Prompt:    prompt,
				Status:    "running",
			}); rerr != nil {
				return rerr
			}
			if _, merr := tx.InsertMessage(ctx, sqlcgen.InsertMessageParams{
				ThreadID:   member.ThreadID,
				RunID:      &runID,
				Role:       "user",
				Content:    prompt,
				ToolCalls:  []byte("[]"),
				ToolCallID: "",
				Tokens:     0,
			}); merr != nil {
				return merr
			}
			nextJob = &boardDispatchJob{
				Agent:       ag,
				ThreadID:    member.ThreadID,
				RunID:       runID,
				Prompt:      prompt,
				BoardID:     boardID,
				RosterName:  member.RosterName,
				ReadUpToSeq: unread[len(unread)-1].Seq,
			}
			return nil
		}

		if _, serr := tx.UpdateBoardMemberState(ctx, sqlcgen.UpdateBoardMemberStateParams{
			BoardID:     boardID,
			RosterName:  rosterName,
			State:       "waiting",
			LastReadSeq: newLastRead,
		}); serr != nil {
			return serr
		}
		if board.MonitorWakeAt != nil {
			wakeAt := now.Add(boardMonitorDelay)
			_ = tx.TouchBoardMonitorWake(ctx, sqlcgen.TouchBoardMonitorWakeParams{
				ID:            boardID,
				MonitorWakeAt: &wakeAt,
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.emit("boards")
	if nextJob != nil {
		s.emit("agent-messages")
		s.dispatchBoardTurn(*nextJob)
	}
	return nil
}

func (s *Server) RunBoardMonitorTick(ctx context.Context, now time.Time) (int, error) {
	bs := s.getBoardStore()
	if bs == nil {
		return 0, nil
	}
	due, err := bs.ListDueMonitorBoards(ctx)
	if err != nil {
		return 0, err
	}
	nudged := 0
	for _, candidate := range due {
		var job *boardDispatchJob
		err := bs.WithBoardTx(ctx, func(tx BoardTx) error {
			board, berr := tx.GetBoardForUpdate(ctx, candidate.ID)
			if berr != nil {
				return berr
			}
			if board.Status != "active" || board.MonitorWakeAt == nil || board.MonitorWakeAt.After(now) {
				return nil
			}
			members, merr := tx.ListBoardMembersForUpdate(ctx, board.ID)
			if merr != nil {
				return merr
			}
			var monitorMember *sqlcgen.ActorsBoardMember
			var coordMember *sqlcgen.ActorsBoardMember
			for i := range members {
				m := &members[i]
				if m.State == "killed" {
					continue
				}
				if m.State == "working" {
					nextWake := now.Add(boardMonitorDelay)
					return tx.TouchBoardMonitorWake(ctx, sqlcgen.TouchBoardMonitorWakeParams{
						ID:            board.ID,
						MonitorWakeAt: &nextWake,
					})
				}
				if m.RosterName == "monitor" || m.Role == "monitor" {
					monitorMember = m
				}
				if m.RosterName == "coordinator" || m.Role == "coordinator" {
					coordMember = m
				}
			}

			target := monitorMember
			sender := "system"
			body := ""
			if target != nil {
				body = fmt.Sprintf("@%s Watchdog check: all members have been waiting for 5m. Inspect recent posts and tag the blocking member or @coordinator.", target.RosterName)
			} else if coordMember != nil {
				target = coordMember
				sender = "monitor"
				body = fmt.Sprintf("@%s Watchdog check: all members have been waiting for 5m. Tag the next worker to unblock progress or mark the board done.", target.RosterName)
			} else {
				return tx.TouchBoardMonitorWake(ctx, sqlcgen.TouchBoardMonitorWakeParams{
					ID:            board.ID,
					MonitorWakeAt: nil,
				})
			}

			maxSeq, serr := tx.MaxBoardPostSeq(ctx, board.ID)
			if serr != nil {
				return serr
			}
			mentions := parseBoardMentions(body)
			post, perr := tx.InsertBoardPost(ctx, sqlcgen.InsertBoardPostParams{
				BoardID:    board.ID,
				Seq:        maxSeq + 1,
				SenderName: sender,
				Mentions:   mentions,
				Body:       body,
			})
			if perr != nil {
				return perr
			}
			if err := tx.TouchBoardMonitorWake(ctx, sqlcgen.TouchBoardMonitorWakeParams{
				ID:            board.ID,
				MonitorWakeAt: nil,
			}); err != nil {
				return err
			}

			unread, uerr := tx.ListBoardPostsAfter(ctx, sqlcgen.ListBoardPostsAfterParams{
				BoardID: board.ID,
				Seq:     target.LastReadSeq,
			})
			if uerr != nil {
				return uerr
			}
			if len(unread) == 0 {
				unread = []sqlcgen.ActorsBoardPost{post}
			}
			if _, uerr := tx.UpdateBoardMemberState(ctx, sqlcgen.UpdateBoardMemberStateParams{
				BoardID:     board.ID,
				RosterName:  target.RosterName,
				State:       "working",
				LastReadSeq: target.LastReadSeq,
			}); uerr != nil {
				return uerr
			}
			ag, aerr := tx.GetAgent(ctx, target.AgentID)
			if aerr != nil {
				return aerr
			}
			prompt := formatBoardWakePrompt(board, *target, unread)
			runID := uuid.NewString()
			if _, rerr := tx.CreateRun(ctx, sqlcgen.CreateRunParams{
				RequestID: runID,
				AgentID:   ag.ID,
				ThreadID:  target.ThreadID,
				Prompt:    prompt,
				Status:    "running",
			}); rerr != nil {
				return rerr
			}
			if _, merr := tx.InsertMessage(ctx, sqlcgen.InsertMessageParams{
				ThreadID:   target.ThreadID,
				RunID:      &runID,
				Role:       "user",
				Content:    prompt,
				ToolCalls:  []byte("[]"),
				ToolCallID: "",
				Tokens:     0,
			}); merr != nil {
				return merr
			}
			job = &boardDispatchJob{
				Agent:       ag,
				ThreadID:    target.ThreadID,
				RunID:       runID,
				Prompt:      prompt,
				BoardID:     board.ID,
				RosterName:  target.RosterName,
				ReadUpToSeq: unread[len(unread)-1].Seq,
			}
			return nil
		})
		if err != nil {
			continue
		}
		if job != nil {
			nudged++
			s.emit("boards")
			s.emit("agent-messages")
			s.dispatchBoardTurn(*job)
		}
	}
	return nudged, nil
}

func (s *Server) StartBoardMonitor(ctx context.Context) {
	if s.getBoardStore() == nil {
		return
	}
	s.monitorOnce.Do(func() {
		s.monitorStop = make(chan struct{})
		go func() {
			ticker := time.NewTicker(boardMonitorInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-s.monitorStop:
					return
				case <-ticker.C:
					_, _ = s.RunBoardMonitorTick(context.Background(), s.boardNow())
				}
			}
		}()
	})
}

func (s *Server) StopBoardMonitor() {
	if s.monitorStop != nil {
		select {
		case <-s.monitorStop:
		default:
			close(s.monitorStop)
		}
	}
}
