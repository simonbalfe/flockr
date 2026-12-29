-- name: GetThread :one
SELECT id, agent_id, issue_key, title, acp_session_id, created_at
FROM actors.threads
WHERE id = $1;

-- name: ListBoards :many
SELECT id, title, issue_key, coordinator_thread_id, status, monitor_wake_at, created_at, updated_at
FROM actors.boards
ORDER BY updated_at DESC, created_at DESC;

-- name: GetBoard :one
SELECT id, title, issue_key, coordinator_thread_id, status, monitor_wake_at, created_at, updated_at
FROM actors.boards
WHERE id = $1;

-- name: GetBoardForUpdate :one
SELECT id, title, issue_key, coordinator_thread_id, status, monitor_wake_at, created_at, updated_at
FROM actors.boards
WHERE id = $1
FOR UPDATE;

-- name: GetBoardByCoordinatorThread :one
SELECT id, title, issue_key, coordinator_thread_id, status, monitor_wake_at, created_at, updated_at
FROM actors.boards
WHERE coordinator_thread_id = $1
ORDER BY created_at DESC
LIMIT 1;

-- name: CreateBoard :one
INSERT INTO actors.boards (id, title, issue_key, coordinator_thread_id, status, monitor_wake_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, title, issue_key, coordinator_thread_id, status, monitor_wake_at, created_at, updated_at;

-- name: UpdateBoardStatus :one
UPDATE actors.boards
SET status = $2, monitor_wake_at = $3, updated_at = NOW()
WHERE id = $1
RETURNING id, title, issue_key, coordinator_thread_id, status, monitor_wake_at, created_at, updated_at;

-- name: TouchBoardMonitorWake :exec
UPDATE actors.boards
SET monitor_wake_at = $2, updated_at = NOW()
WHERE id = $1;

-- name: ListDueMonitorBoards :many
SELECT id, title, issue_key, coordinator_thread_id, status, monitor_wake_at, created_at, updated_at
FROM actors.boards
WHERE status = 'active' AND monitor_wake_at IS NOT NULL AND monitor_wake_at <= NOW()
ORDER BY monitor_wake_at ASC;

-- name: ListBoardMembers :many
SELECT board_id, roster_name, agent_id, thread_id, role, state, last_read_seq, created_at
FROM actors.board_members
WHERE board_id = $1
ORDER BY created_at ASC, roster_name ASC;

-- name: ListBoardMembersForUpdate :many
SELECT board_id, roster_name, agent_id, thread_id, role, state, last_read_seq, created_at
FROM actors.board_members
WHERE board_id = $1
ORDER BY created_at ASC, roster_name ASC
FOR UPDATE;

-- name: GetBoardMember :one
SELECT board_id, roster_name, agent_id, thread_id, role, state, last_read_seq, created_at
FROM actors.board_members
WHERE board_id = $1 AND roster_name = $2;

-- name: GetBoardMemberByThread :one
SELECT board_id, roster_name, agent_id, thread_id, role, state, last_read_seq, created_at
FROM actors.board_members
WHERE thread_id = $1
ORDER BY created_at DESC
LIMIT 1;

-- name: UpsertBoardMember :one
INSERT INTO actors.board_members (board_id, roster_name, agent_id, thread_id, role, state, last_read_seq)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (board_id, roster_name) DO UPDATE
SET agent_id = EXCLUDED.agent_id,
    thread_id = EXCLUDED.thread_id,
    role = EXCLUDED.role,
    state = EXCLUDED.state
RETURNING board_id, roster_name, agent_id, thread_id, role, state, last_read_seq, created_at;

-- name: UpdateBoardMemberState :one
UPDATE actors.board_members
SET state = $3, last_read_seq = $4
WHERE board_id = $1 AND roster_name = $2
RETURNING board_id, roster_name, agent_id, thread_id, role, state, last_read_seq, created_at;

-- name: KillBoardMember :one
UPDATE actors.board_members
SET state = 'killed'
WHERE board_id = $1 AND roster_name = $2
RETURNING board_id, roster_name, agent_id, thread_id, role, state, last_read_seq, created_at;

-- name: MaxBoardPostSeq :one
SELECT COALESCE(MAX(seq), 0)::int AS max_seq
FROM actors.board_posts
WHERE board_id = $1;

-- name: InsertBoardPost :one
INSERT INTO actors.board_posts (board_id, seq, sender_name, mentions, body)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, board_id, seq, sender_name, mentions, body, created_at;

-- name: ListBoardPosts :many
SELECT id, board_id, seq, sender_name, mentions, body, created_at
FROM actors.board_posts
WHERE board_id = $1
ORDER BY seq ASC;

-- name: ListBoardPostsAfter :many
SELECT id, board_id, seq, sender_name, mentions, body, created_at
FROM actors.board_posts
WHERE board_id = $1 AND seq > $2
ORDER BY seq ASC;
