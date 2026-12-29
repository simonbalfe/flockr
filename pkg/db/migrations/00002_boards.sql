-- +goose Up
CREATE TABLE IF NOT EXISTS actors.boards (
  id UUID PRIMARY KEY,
  title TEXT NOT NULL,
  issue_key TEXT NOT NULL DEFAULT '',
  coordinator_thread_id UUID REFERENCES actors.threads(id) ON DELETE SET NULL,
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'done')),
  monitor_wake_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_actors_boards_status_wake ON actors.boards (status, monitor_wake_at);

CREATE TABLE IF NOT EXISTS actors.board_members (
  board_id UUID NOT NULL REFERENCES actors.boards(id) ON DELETE CASCADE,
  roster_name TEXT NOT NULL,
  agent_id UUID NOT NULL REFERENCES actors.agents(id) ON DELETE CASCADE,
  thread_id UUID NOT NULL REFERENCES actors.threads(id) ON DELETE CASCADE,
  role TEXT NOT NULL DEFAULT 'worker',
  state TEXT NOT NULL DEFAULT 'waiting' CHECK (state IN ('working', 'waiting', 'killed')),
  last_read_seq INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (board_id, roster_name)
);

CREATE INDEX IF NOT EXISTS idx_actors_board_members_thread ON actors.board_members (thread_id);
CREATE INDEX IF NOT EXISTS idx_actors_board_members_agent ON actors.board_members (agent_id);

CREATE TABLE IF NOT EXISTS actors.board_posts (
  id BIGSERIAL PRIMARY KEY,
  board_id UUID NOT NULL REFERENCES actors.boards(id) ON DELETE CASCADE,
  seq INT NOT NULL,
  sender_name TEXT NOT NULL,
  mentions TEXT[] NOT NULL DEFAULT '{}',
  body TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE (board_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_actors_board_posts_board_seq ON actors.board_posts (board_id, seq);

-- +goose Down
DROP TABLE IF EXISTS actors.board_posts;
DROP TABLE IF EXISTS actors.board_members;
DROP TABLE IF EXISTS actors.boards;
