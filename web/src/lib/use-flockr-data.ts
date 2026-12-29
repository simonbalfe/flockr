import { isPreview, previewData } from "./preview";
import { useMemo } from "react";
import { eq, useLiveQuery } from "@tanstack/react-db";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api/v1";
import {
  agentsCollection,
  boardMembersCollection,
  boardPostsCollection,
  boardsCollection,
  decisionsCollection,
  issuesCollection,
  type RunRow,
  threadsCollection,
} from "../db/collections";
import { extractAvailableSkills, type BoardSummary } from "./flockr-helpers";

export interface DataState {
  loading: boolean;
  error: string | null;
  retry: () => void;
}

function queryState(query: { isLoading: boolean; isError: boolean; refetch: () => Promise<unknown> }, label: string): DataState {
  return {
    loading: query.isLoading,
    error: query.isError ? `Could not load ${label}.` : null,
    retry: () => void query.refetch(),
  };
}

function liveState(label: string, ...queries: { isLoading: boolean; isLoadingError: boolean; isCrashed: boolean }[]): DataState {
  return {
    loading: queries.some((q) => q.isLoading),
    error: queries.some((q) => q.isLoadingError || q.isCrashed) ? `Lost connection to ${label}.` : null,
    retry: () => window.location.reload(),
  };
}

export const useFlockrData = isPreview ? () => previewData : useLiveData;

function useLiveData() {
  const docsQ = useQuery({
    queryKey: ["v1", "docs"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/docs");
      if (error || !data) throw new Error("Failed to load docs");
      return data.docs ?? [];
    },
  });

  const groupsQ = useQuery({
    queryKey: ["v1", "skill-groups"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/skill-groups");
      if (error || !data) throw new Error("Request failed");
      return data;
    },
  });

  const projectsQ = useQuery({
    queryKey: ["v1", "projects"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/projects");
      if (error || !data) throw new Error("Request failed");
      return data.projects ?? [];
    },
  });

  const integrationsQ = useQuery({
    queryKey: ["v1", "integrations"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/integrations");
      if (error || !data) throw new Error("Request failed");
      return data.integrations ?? [];
    },
  });

  const secretsQ = useQuery({
    queryKey: ["v1", "secrets"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/secrets");
      if (error || !data) throw new Error("Request failed");
      return data;
    },
  });

  const gitOrgsQ = useQuery({
    queryKey: ["v1", "git-orgs"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/git/orgs");
      if (error || !data) throw new Error("Request failed");
      return data.orgs ?? [];
    },
  });

  const reposQ = useQuery({
    queryKey: ["v1", "repos"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/repos");
      if (error || !data) throw new Error("Request failed");
      return data.repositories ?? [];
    },
  });

  const spansQ = useQuery({
    queryKey: ["v1", "spans"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/spans");
      if (error || !data) throw new Error("Request failed");
      return data.spans ?? [];
    },
  });

  const liveDecisionsQ = useLiveQuery({
    queryKey: ["decisions", "open"],
    query: (q) =>
      q
        .from({ d: decisionsCollection })
        .where(({ d }) => eq(d.status, "open"))
        .orderBy(({ d }) => d.created_at, "desc"),
  });

  const liveIssuesQ = useLiveQuery({
    queryKey: ["issues"],
    query: (q) => q.from({ i: issuesCollection }).orderBy(({ i }) => i.updated_at, "desc"),
  });

  const liveAgentsQ = useLiveQuery({
    queryKey: ["agents"],
    query: (q) => q.from({ a: agentsCollection }).orderBy(({ a }) => a.created_at, "asc"),
  });

  const liveBoardsQ = useLiveQuery({
    queryKey: ["boards"],
    query: (q) =>
      q
        .from({ b: boardsCollection })
        .orderBy(({ b }) => b.updated_at, "desc")
        .orderBy(({ b }) => b.created_at, "desc"),
  });

  const liveAllBoardMembersQ = useLiveQuery({
    queryKey: ["board-members-all"],
    query: (q) => q.from({ m: boardMembersCollection }),
  });

  const liveAllBoardPostsQ = useLiveQuery({
    queryKey: ["board-posts-all"],
    query: (q) => q.from({ p: boardPostsCollection }),
  });

  const threadsQ = useLiveQuery({
    queryKey: ["threads"],
    query: (q) => q.from({ t: threadsCollection }).orderBy(({ t }) => t.created_at, "asc"),
  });


  const liveBoards = liveBoardsQ.data;
  const liveAllBoardMembers = liveAllBoardMembersQ.data;
  const liveAllBoardPosts = liveAllBoardPostsQ.data;
  const boards: BoardSummary[] = useMemo(() => {
    const memberStats = new Map<string, { count: number; working: number }>();
    for (const m of liveAllBoardMembers ?? []) {
      if (m.state === "killed") continue;
      const cur = memberStats.get(m.board_id) ?? { count: 0, working: 0 };
      cur.count += 1;
      if (m.state === "working") cur.working += 1;
      memberStats.set(m.board_id, cur);
    }
    const postStats = new Map<string, { count: number; lastSeq: number }>();
    for (const p of liveAllBoardPosts ?? []) {
      const cur = postStats.get(p.board_id) ?? { count: 0, lastSeq: 0 };
      cur.count += 1;
      if (p.seq > cur.lastSeq) cur.lastSeq = p.seq;
      postStats.set(p.board_id, cur);
    }
    return (liveBoards ?? []).map((b) => {
      const ms = memberStats.get(b.id) ?? { count: 0, working: 0 };
      const ps = postStats.get(b.id) ?? { count: 0, lastSeq: 0 };
      return {
        id: b.id,
        title: b.title,
        issue_key: b.issue_key,
        coordinator_thread_id: b.coordinator_thread_id,
        status: b.status,
        monitor_wake_at: b.monitor_wake_at,
        created_at: b.created_at,
        updated_at: b.updated_at,
        member_count: ms.count,
        working_count: ms.working,
        post_count: ps.count,
        last_post_seq: ps.lastSeq,
      };
    });
  }, [liveBoards, liveAllBoardMembers, liveAllBoardPosts]);

  const docs = docsQ.data ?? [];
  const availableSkills = useMemo(() => extractAvailableSkills(docs), [docs]);

  return {
    states: {
      docs: queryState(docsQ, "files"),
      groups: queryState(groupsQ, "skill groups"),
      projects: queryState(projectsQ, "projects"),
      integrations: queryState(integrationsQ, "integrations"),
      secrets: queryState(secretsQ, "secret names"),
      gitOrgs: queryState(gitOrgsQ, "Git accounts"),
      repos: queryState(reposQ, "repositories"),
      spans: queryState(spansQ, "traces"),
      decisions: liveState("decisions", liveDecisionsQ),
      issues: liveState("issues", liveIssuesQ),
      agents: liveState("agents", liveAgentsQ),
      boards: liveState("boards", liveBoardsQ, liveAllBoardMembersQ, liveAllBoardPostsQ),
      runs: liveState("runs"),
      threads: liveState("threads", threadsQ),
    },
    runs: [] as RunRow[],
    threads: threadsQ.data ?? [],
    docs,
    groups: groupsQ.data?.groups ?? [],
    groupProjects: groupsQ.data?.projects ?? [],
    projects: projectsQ.data ?? [],
    integrations: integrationsQ.data ?? [],
    secrets: secretsQ.data,
    gitOrgs: gitOrgsQ.data ?? [],
    repos: reposQ.data ?? [],
    spans: spansQ.data ?? [],
    decisions: liveDecisionsQ.data ?? [],
    issues: liveIssuesQ.data ?? [],
    agents: liveAgentsQ.data ?? [],
    boards,
    availableSkills,
  };
}
