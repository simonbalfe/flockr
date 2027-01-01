import { FetchError, type Value } from "@electric-sql/client";
import { electricCollectionOptions } from "@tanstack/electric-db-collection";
import { createCollection } from "@tanstack/react-db";

export type AgentRow = {
  id: string;
  name: string;
  lifecycle: string;
  webhook_rule: string;
  sandbox_mode: string;
  role: string;
  provider: string;
  model: string;
  repo_ref: string;
  allowed_integrations: string[] | string;
  created_at: string;
};

export type ThreadRow = {
  id: string;
  agent_id: string;
  issue_key: string;
  title: string;
  acp_session_id: string;
  created_at: string;
};

export type RunRow = {
  request_id: string;
  agent_id: string;
  thread_id: string;
  prompt: string;
  status: string;
  final_answer: string;
  error: string;
  wake_at: string | null;
  created_at: string;
  updated_at: string;
};

export type MessageRow = {
  id: number;
  thread_id: string;
  run_id: string | null;
  role: string;
  content: string;
  tool_calls: Value;
  tool_call_id: string;
  tokens: number;
  created_at: string;
};

export type BoardRow = {
  id: string;
  title: string;
  issue_key: string;
  coordinator_thread_id: string | null;
  status: string;
  monitor_wake_at: string | null;
  created_at: string;
  updated_at: string;
};

export type BoardMemberRow = {
  board_id: string;
  roster_name: string;
  agent_id: string;
  thread_id: string;
  role: string;
  state: string;
  last_read_seq: number;
  created_at: string;
};

export type BoardPostRow = {
  id: number;
  board_id: string;
  seq: number;
  sender_name: string;
  mentions: string[];
  body: string;
  created_at: string;
};

export type IssueRow = {
  id: string;
  key: string;
  project_id: string;
  title: string;
  body: string;
  kind: string;
  state: string;
  priority: string;
  branch: string;
  assignee_agent_id: string | null;
  pr_url: string;
  estimate_minutes: number | null;
  parent_id: string | null;
  created_at: string;
  updated_at: string;
};

export type DecisionOptionDetail = {
  label: string;
  does: string;
  follows: string;
  recommended?: boolean;
  destructive?: boolean;
};

export type DecisionBrief = {
  summary?: string;
  external_write?: string;
  options?: DecisionOptionDetail[];
  risks?: string;
  undo?: string;
};

export type DecisionRow = {
  id: string;
  number?: number | string;
  issue_id: string | null;
  run_id: string | null;
  title: string;
  context: string;
  options: string[] | string;
  brief?: DecisionBrief | string | null;
  chosen: string;
  status: string;
  created_at: string;
  resolved_at: string | null;
  diagram?: string;
};

const shapesUrl =
  typeof window !== "undefined"
    ? `${window.location.origin}/api/v1/shapes`
    : "http://127.0.0.1:8787/api/v1/shapes";

const int8Parser = {
  int8: (value: string) => Number(value),
};

const shapeBackoff = {
  initialDelay: 500,
  maxDelay: 10_000,
  multiplier: 2,
};

const handleShapeError = (error: Error) => {
  if (error instanceof FetchError) {
    if (error.status === 503) return;
    if (error.status >= 400 && error.status < 500 && error.status !== 429) return;
  }
  return {};
};

export const agentsCollection = createCollection(
  electricCollectionOptions<AgentRow>({
    id: "actors-agents",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "actors.agents" },
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.id,
  })
);

export const threadsCollection = createCollection(
  electricCollectionOptions<ThreadRow>({
    id: "actors-threads",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "actors.threads" },
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.id,
  })
);

export const runsCollection = createCollection(
  electricCollectionOptions<RunRow>({
    id: "actors-runs",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "actors.runs" },
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.request_id,
  })
);

export const messagesCollection = createCollection(
  electricCollectionOptions<MessageRow>({
    id: "actors-messages",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "actors.messages" },
      parser: int8Parser,
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.id,
  })
);

export const boardsCollection = createCollection(
  electricCollectionOptions<BoardRow>({
    id: "actors-boards",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "actors.boards" },
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.id,
  })
);

export const boardMembersCollection = createCollection(
  electricCollectionOptions<BoardMemberRow>({
    id: "actors-board-members",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "actors.board_members" },
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => `${item.board_id}:${item.roster_name}`,
  })
);

export const boardPostsCollection = createCollection(
  electricCollectionOptions<BoardPostRow>({
    id: "actors-board-posts",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "actors.board_posts" },
      parser: int8Parser,
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.id,
  })
);

export const issuesCollection = createCollection(
  electricCollectionOptions<IssueRow>({
    id: "work-issues",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "work.issues" },
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.id,
  })
);

export const decisionsCollection = createCollection(
  electricCollectionOptions<DecisionRow>({
    id: "work-decisions",
    shapeOptions: {
      url: shapesUrl,
      params: { table: "work.decisions" },
      backoffOptions: shapeBackoff,
      onError: handleShapeError,
      warnOnHttp: false,
    },
    getKey: (item) => item.id,
  })
);
