import { PageHeader } from "./app-kit";
import { CodeBlock } from "./CodeBlock";
import { appFetch, isPreview, previewMembers, previewPosts } from "../lib/preview";
import { Dialog } from "./Dialog";
import { useRecipientState } from "../features/agents/useRecipientState";
import { Fragment, useEffect, useMemo, useRef, useState } from "react";
import { eq, useLiveQuery } from "@tanstack/react-db";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Activity,
  CheckCircle2,
  MessageSquare,
  Plus,
  Send,
  Terminal,
  Trash2,
  UserPlus,
  X,
} from "lucide-react";
import { api } from "../api/v1";
import { defaultModel } from "../lib/flockr-helpers";
import type { components } from "../api/schema.gen";
import {
  boardMembersCollection,
  boardPostsCollection,
  boardsCollection,
  messagesCollection,
  type AgentRow,
  type IssueRow,
} from "../db/collections";

type BoardSummary = components["schemas"]["BoardSummary"];
type BoardMemberView = components["schemas"]["BoardMemberView"];
type ActorsSpan = components["schemas"]["InsertSpanRow"];
type GitRepository = components["schemas"]["GitRepository"];

interface LiveToolCall {
  id: string;
  name: string;
  status: "running" | "done" | "error";
  argsRaw: string;
  result?: string;
  errorText?: string;
}

interface LiveAgentStream {
  runId: string;
  text: string;
  tools: LiveToolCall[];
  finished?: boolean;
}

interface BoardsViewProps {
  boards: BoardSummary[];
  agents: AgentRow[];
  repos: GitRepository[];
  issues: IssueRow[];
  selectedBoardId: string;
  onSelectBoard: (id: string) => void;
  onOpenTrace: (traceId: string) => void;
  onFlash: (msg: string) => void;
  streamByAgent: Record<string, LiveAgentStream>;
  decodeSpanAttrs: (raw: string | undefined) => Record<string, unknown>;
}

function shortModel(model: string): string {
  if (!model) return "default";
  const parts = model.split("/");
  return parts[parts.length - 1] || model;
}

function formatClock(iso: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
}

function formatWakeCountdown(iso: string | null | undefined): string {
  if (!iso) return "idle";
  const diffSec = Math.round((new Date(iso).getTime() - Date.now()) / 1000);
  if (Number.isNaN(diffSec)) return "idle";
  if (diffSec <= 0) return "due now";
  const m = Math.floor(diffSec / 60);
  const s = diffSec % 60;
  return m > 0 ? `+${m}m ${s}s` : `+${s}s`;
}

function renderInlineTokens(text: string) {
  const tokens = text.split(/(`[^`]+`|@[a-zA-Z0-9][a-zA-Z0-9_-]{0,31})/g);
  return tokens.map((tok, i) => {
    if (!tok) return null;
    if (tok.startsWith("`") && tok.endsWith("`") && tok.length > 2) {
      return (
        <code
          key={i}
          className="rounded bg-zinc-100 px-1 py-0.5 font-mono text-[13px] text-zinc-900"
        >
          {tok.slice(1, -1)}
        </code>
      );
    }
    if (tok.startsWith("@") && tok.length > 1) {
      return (
        <span
          key={i}
          className="font-medium text-blue-700"
        >
          {tok}
        </span>
      );
    }
    return <Fragment key={i}>{tok}</Fragment>;
  });
}

function renderFormattedBody(text: string) {
  const parts = text.split(/(```[^\n]*\n[\s\S]*?```)/g);
  return parts.map((part, i) => {
    if (!part) return null;
    if (part.startsWith("```") && part.endsWith("```")) {
      const nl = part.indexOf("\n");
      if (nl !== -1) {
        const lang = part.slice(3, nl).trim();
        const code = part.slice(nl + 1, -3).replace(/\n$/, "");
        return <CodeBlock key={i} code={code} language={lang || null} />;
      }
    }
    return (
      <span key={i} className="whitespace-pre-wrap">
        {renderInlineTokens(part)}
      </span>
    );
  });
}

export function BoardsView({
  boards,
  agents,
  repos,
  issues,
  selectedBoardId,
  onSelectBoard,
  onOpenTrace,
  onFlash,
  streamByAgent,
  decodeSpanAttrs,
}: BoardsViewProps) {
  const qc = useQueryClient();
  const [selectedRoster, setSelectedRoster] = useState<string>("");
  const [filterMember, setFilterMember] = useState<string>("all");
  const [follow, setFollow] = useState<boolean>(true);
  const [rosterOpen, setRosterOpen] = useState(false);
  const [lastSeenByBoard, setLastSeenByBoard] = useState<Record<string, number>>({});

  const [newBoardOpen, setNewBoardOpen] = useState(false);
  const [nbTitle, setNbTitle] = useState("");
  const [nbIssueKey, setNbIssueKey] = useState("");
  const [nbCoordAgentId, setNbCoordAgentId] = useState("");
  const [nbModel, setNbModel] = useState(defaultModel);
  const [nbRepo, setNbRepo] = useState("");
  const [nbCustomRepoMode, setNbCustomRepoMode] = useState(false);
  const [nbBranch, setNbBranch] = useState("");
  const [nbPrompt, setNbPrompt] = useState("");
  const [nbIncludeMonitor, setNbIncludeMonitor] = useState(true);

  const [addMemberOpen, setAddMemberOpen] = useState(false);
  const [amName, setAmName] = useState("");
  const [amRole, setAmRole] = useState<"worker" | "monitor">("worker");
  const [amModel, setAmModel] = useState("");
  const [amRepo, setAmRepo] = useState("");
  const [amCustomRepoMode, setAmCustomRepoMode] = useState(false);
  const [amBranch, setAmBranch] = useState("");
  const [amBrief, setAmBrief] = useState("");

  const sortedRepos = useMemo(
    () => [...repos].sort((a, b) => a.ref.localeCompare(b.ref)),
    [repos]
  );

  const sortedIssues = useMemo(
    () => [...issues].sort((a, b) => a.key.localeCompare(b.key)),
    [issues]
  );

  const selectedNbRepoObj = useMemo(
    () => sortedRepos.find((r) => r.ref === nbRepo) ?? null,
    [sortedRepos, nbRepo]
  );

  const selectedAmRepoObj = useMemo(
    () => sortedRepos.find((r) => r.ref === amRepo) ?? null,
    [sortedRepos, amRepo]
  );

  const nbBranchesQ = useQuery({
    queryKey: ["v1", "repo-branches", selectedNbRepoObj?.owner, selectedNbRepoObj?.name],
    enabled: Boolean(newBoardOpen && selectedNbRepoObj?.owner && selectedNbRepoObj?.name),
    queryFn: async () => {
      const r = selectedNbRepoObj!;
      const res = await appFetch(
        `/api/v1/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.name)}/branches`
      );
      if (!res.ok) return { default_branch: r.default_branch || "main", branches: [r.default_branch || "main"] };
      return (await res.json()) as { default_branch: string; branches: string[] };
    },
  });

  const amBranchesQ = useQuery({
    queryKey: ["v1", "repo-branches", selectedAmRepoObj?.owner, selectedAmRepoObj?.name],
    enabled: Boolean(addMemberOpen && selectedAmRepoObj?.owner && selectedAmRepoObj?.name),
    queryFn: async () => {
      const r = selectedAmRepoObj!;
      const res = await appFetch(
        `/api/v1/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.name)}/branches`
      );
      if (!res.ok) return { default_branch: r.default_branch || "main", branches: [r.default_branch || "main"] };
      return (await res.json()) as { default_branch: string; branches: string[] };
    },
  });

  const feedBottomRef = useRef<HTMLDivElement | null>(null);

  const activeBoardId = useMemo(() => {
    if (selectedBoardId && boards.some((b) => b.id === selectedBoardId)) {
      return selectedBoardId;
    }
    return boards[0]?.id ?? "";
  }, [boards, selectedBoardId]);

  const { data: boardRows } = useLiveQuery({
    queryKey: ["board", activeBoardId],
    query: (q) =>
      !isPreview && activeBoardId
        ? q.from({ b: boardsCollection }).where(({ b }) => eq(b.id, activeBoardId))
        : undefined,
  });

  const { data: rawMembers } = useLiveQuery({
    queryKey: ["board-members", activeBoardId],
    query: (q) =>
      !isPreview && activeBoardId
        ? q
            .from({ m: boardMembersCollection })
            .where(({ m }) => eq(m.board_id, activeBoardId))
            .orderBy(({ m }) => m.created_at, "asc")
            .orderBy(({ m }) => m.roster_name, "asc")
        : undefined,
  });

  const { data: livePosts } = useLiveQuery({
    queryKey: ["board-posts", activeBoardId],
    query: (q) =>
      !isPreview && activeBoardId
        ? q
            .from({ p: boardPostsCollection })
            .where(({ p }) => eq(p.board_id, activeBoardId))
            .orderBy(({ p }) => p.seq, "asc")
        : undefined,
  });

  const board = (isPreview ? boards : boardRows)?.find((row) => row.id === activeBoardId) ?? null;
  const [composer, setComposer] = useRecipientState(activeBoardId, "");


  const agentsById = useMemo(() => {
    const map = new Map<string, AgentRow>();
    for (const a of agents) map.set(a.id, a);
    return map;
  }, [agents]);

  const members: BoardMemberView[] = useMemo(
    () =>
      (isPreview ? previewMembers : rawMembers ?? []).filter((m) => m.board_id === activeBoardId).map((m) => {
        const ag = agentsById.get(m.agent_id);
        return {
          board_id: m.board_id,
          roster_name: m.roster_name,
          agent_id: m.agent_id,
          thread_id: m.thread_id,
          role: m.role,
          state: m.state,
          last_read_seq: m.last_read_seq,
          created_at: m.created_at,
          agent_name: ag?.name ?? m.roster_name,
          model: ag?.model ?? "",
          provider: ag?.provider ?? "",
          repo_ref: ag?.repo_ref ?? "",
          sandbox_mode: ag?.sandbox_mode ?? "lazy",
        };
      }),
    [rawMembers, agentsById, activeBoardId]
  );

  const posts = useMemo(() => isPreview ? previewPosts.filter((post) => post.board_id === activeBoardId) : livePosts ?? [], [livePosts, activeBoardId]);

  useEffect(() => {
    if (!activeBoardId || posts.length === 0) return;
    setLastSeenByBoard((prev) => {
      if (prev[activeBoardId] !== undefined) return prev;
      const latest = posts[posts.length - 1]?.seq ?? 0;
      const initialDivider = posts.length > 1 ? latest - 1 : latest;
      return { ...prev, [activeBoardId]: initialDivider };
    });
  }, [activeBoardId, posts]);

  useEffect(() => {
    if (follow && feedBottomRef.current) {
      feedBottomRef.current.scrollIntoView({ behavior: "smooth" });
    }
  }, [follow, posts.length, activeBoardId]);

  useEffect(() => {
    setRosterOpen(false);
    setFilterMember("all");
    setSelectedRoster("");
  }, [activeBoardId]);

  const selectedMember: BoardMemberView | null = useMemo(() => {
    if (!selectedRoster) return null;
    return members.find((m) => m.roster_name === selectedRoster) ?? null;
  }, [members, selectedRoster]);

  const selectedThreadId = selectedMember?.thread_id ?? "";
  const [dmInput, setDmInput] = useRecipientState(selectedThreadId, "");
  const { data: liveDrawerMsgs } = useLiveQuery({
    queryKey: ["thread-messages", selectedThreadId],
    query: (q) =>
      !isPreview && selectedThreadId
        ? q
            .from({ m: messagesCollection })
            .where(({ m }) => eq(m.thread_id, selectedThreadId))
            .orderBy(({ m }) => m.id, "asc")
        : undefined,
  });
  const drawerMsgs = useMemo(() => liveDrawerMsgs ?? [], [liveDrawerMsgs]);

  const drawerSpansQ = useQuery({
    queryKey: ["v1", "agent-spans", selectedMember?.agent_id],
    enabled: Boolean(selectedMember?.agent_id),
    queryFn: async () => {
      const { data } = await api.GET("/api/v1/spans", {
        params: { query: { agent_id: selectedMember!.agent_id } },
      });
      return data?.spans ?? [];
    },
  });

  const createBoardMut = useMutation({
    mutationFn: async () => {
      const repoRef = nbRepo.trim()
        ? nbBranch.trim()
          ? `${nbRepo.trim()}@${nbBranch.trim()}`
          : nbRepo.trim()
        : undefined;
      const { data, error } = await api.POST("/api/v1/boards", {
        body: {
          title: nbTitle.trim(),
          issue_key: nbIssueKey.trim() || undefined,
          coordinator_agent_id: nbCoordAgentId || undefined,
          model: nbModel.trim() || undefined,
          repo_ref: repoRef,
          initial_prompt: nbPrompt.trim() || undefined,
          include_monitor: nbIncludeMonitor,
        },
      });
      if (error || !data) throw new Error("Failed to create board");
      return data;
    },
    onSuccess: (created) => {
      onSelectBoard(created.board.id);
      setNewBoardOpen(false);
      setNbTitle("");
      setNbIssueKey("");
      setNbRepo("");
      setNbCustomRepoMode(false);
      setNbBranch("");
      setNbPrompt("");
      onFlash(`Created board #${created.board.title}`);
    },
  });

  const postMut = useMutation({
    mutationFn: async ({ id, body }: { id: string; body: string }) => {
      const { data, error } = await api.POST("/api/v1/boards/{id}/posts", {
        params: { path: { id } },
        body: { sender_name: "simon", body },
      });
      if (error || !data) throw new Error("Failed to post to board");
      return data;
    },
    onSuccess: (res, { id, body }) => {
      setComposer((draft) => draft.trim() === body ? "" : draft, id);
      setLastSeenByBoard((prev) => ({ ...prev, [id]: res.post.seq }));
      if (res.woken && res.woken.length > 0) {
        onFlash(`Posted #${res.post.seq} · woken ${res.woken.map((w) => "@" + w).join(", ")}`);
      }
    },
  });

  const addMemberMut = useMutation({
    mutationFn: async () => {
      if (!activeBoardId) throw new Error("No active board");
      const repoRef = amRepo.trim()
        ? amBranch.trim()
          ? `${amRepo.trim()}@${amBranch.trim()}`
          : amRepo.trim()
        : undefined;
      const { data, error } = await api.POST("/api/v1/boards/{id}/members", {
        params: { path: { id: activeBoardId } },
        body: {
          roster_name: amName.trim(),
          role: amRole,
          model: amModel.trim() || undefined,
          repo_ref: repoRef,
          brief: amBrief.trim() || undefined,
          sender_name: "simon",
        },
      });
      if (error || !data) throw new Error("Failed to add member");
      return data;
    },
    onSuccess: (res) => {
      setAddMemberOpen(false);
      setAmName("");
      setAmRepo("");
      setAmCustomRepoMode(false);
      setAmBranch("");
      setAmBrief("");
      onFlash(`Added @${res.member.roster_name} to board`);
    },
  });

  const killMemberMut = useMutation({
    mutationFn: async (rosterName: string) => {
      if (!activeBoardId) throw new Error("No active board");
      const { error } = await api.DELETE("/api/v1/boards/{id}/members/{name}", {
        params: { path: { id: activeBoardId, name: rosterName } },
      });
      if (error) throw new Error("Failed to kill member");
      return rosterName;
    },
    onSuccess: (name) => {
      onFlash(`Killed @${name}`);
    },
  });

  const doneBoardMut = useMutation({
    mutationFn: async () => {
      if (!activeBoardId) throw new Error("No active board");
      const { data, error } = await api.POST("/api/v1/boards/{id}/done", {
        params: { path: { id: activeBoardId } },
      });
      if (error || !data) throw new Error("Failed to close board");
      return data;
    },
    onSuccess: (b) => {
      onFlash(`Board #${b.title} marked done`);
    },
  });

  const sendDmMut = useMutation({
    mutationFn: async ({ member, content }: { member: BoardMemberView; content: string }) => {
      const { data, error } = await api.POST("/api/v1/threads/{id}/messages", {
        params: { path: { id: member.thread_id } },
        body: { content },
      });
      if (error || !data) throw new Error("Failed to send private DM");
      return data;
    },
    onSuccess: (_, { member, content }) => {
      setDmInput((draft) => draft.trim() === content ? "" : draft, member.thread_id);
      qc.invalidateQueries({ queryKey: ["v1", "agent-spans", member.agent_id] });
      onFlash(`Sent private message to @${member.roster_name}`);
    },
  });

  const filteredPosts = useMemo(() => {
    if (filterMember === "all") return posts;
    const target = filterMember.toLowerCase();
    return posts.filter((p) => {
      if (p.sender_name.toLowerCase() === target) return true;
      const mentions = p.mentions ?? [];
      return mentions.some((m) => m.toLowerCase() === target || m.toLowerCase() === "all");
    });
  }, [posts, filterMember]);

  const lastSeenSeq = lastSeenByBoard[activeBoardId] ?? 0;
  const firstNewIdx = useMemo(() => {
    if (filterMember !== "all" || lastSeenSeq <= 0) return -1;
    return filteredPosts.findIndex((p) => p.seq > lastSeenSeq);
  }, [filteredPosts, filterMember, lastSeenSeq]);

  const activeRosterMembers = useMemo(
    () => members.filter((m) => m.state !== "killed"),
    [members]
  );
  const killedRosterMembers = useMemo(
    () => members.filter((m) => m.state === "killed"),
    [members]
  );

  const showRoster = board?.status === "active" || members.length > 0;
  const memberSpans: ActorsSpan[] = drawerSpansQ.data ?? [];
  const latestTraceId = memberSpans[0]?.trace_id ?? "";
  const drawerToolSpans = useMemo(
    () => memberSpans.filter((sp) => sp.name.startsWith("tool.")).slice(0, 12),
    [memberSpans]
  );
  const rawMemberLiveStream = selectedMember ? streamByAgent[selectedMember.agent_id] : undefined;
  const memberLiveStream =
    rawMemberLiveStream &&
    !drawerMsgs.some((m) => m.role === "assistant" && m.run_id === rawMemberLiveStream.runId)
      ? rawMemberLiveStream
      : undefined;

  const normalizedName = amName.trim().replace(/^@/, "").toLowerCase();
  const memberError = !/^[a-z0-9][a-z0-9_-]{0,31}$/.test(normalizedName)
    ? "Start with a letter or number. Use up to 32 letters, digits, hyphens or underscores."
    : ["all", "system"].includes(normalizedName)
      ? "That name is reserved."
      : activeRosterMembers.some((m) => m.roster_name === normalizedName)
        ? "That name is already on this board."
        : "";

  return (
    <>
      <PageHeader
        title={board?.title || "Boards"}
        className="max-w-none"
        subtitle={board && [board.issue_key, board.status === "active" ? "Team board" : "Completed board"].filter(Boolean).join(" · ")}
        actions={board && <>
          {board.status === "active" && (
            <button type="button" disabled={doneBoardMut.isPending} onClick={() => { if (window.confirm(`Mark #${board.title} done and close it to new posts?`)) doneBoardMut.mutate(); }} className="ui-quiet px-2 sm:px-3.5" aria-label="Mark done" title="Mark done">
              <CheckCircle2 size={18} /> <span className="hidden sm:inline">Mark done</span>
            </button>
          )}
          <button type="button" onClick={() => setNewBoardOpen(true)} className="ui-primary">
            <Plus size={16} /> New board
          </button>
        </>}
      />
      <div className="workspace-split relative">
        {board && showRoster && (
          <aside className={`${rosterOpen && !selectedMember ? "flex" : "hidden"} absolute inset-0 z-10 order-last w-full flex-col bg-white lg:static lg:flex lg:w-64 lg:shrink-0 lg:border-l lg:border-zinc-200 xl:w-72`}>
            <div className="flex items-center justify-between gap-2 px-5 pt-4">
              <h2 className="ui-section-title">Members ({activeRosterMembers.length})</h2>
              <button type="button" onClick={() => setRosterOpen(false)} className="ui-icon lg:hidden" aria-label="Close members"><X size={16} /></button>
            </div>
            {activeRosterMembers.length > 0 && <p className="ui-meta px-5 pt-1 pb-3">Choose a member to chat privately.</p>}
            <div className="min-h-0 flex-1 overflow-y-auto px-3 pb-3">
                {activeRosterMembers.map((m) => {
                  const isSelected = selectedRoster === m.roster_name;
                  const isWorking = m.state === "working";
                  const isMonitor = m.role === "monitor" || m.roster_name === "monitor";
                  return (
                    <div key={m.roster_name} className={`mb-1 flex items-center rounded-md ${isSelected ? "bg-blue-50" : "hover:bg-zinc-50"}`}>
                      <button
                        type="button"
                        aria-pressed={isSelected}
                        onClick={() => {
                          setRosterOpen(false);
                          setSelectedRoster(isSelected ? "" : m.roster_name);
                        }}
                        className="flex min-w-0 flex-1 flex-col gap-1 rounded-md px-2 py-3 text-left text-sm"
                      >
                        <span className="flex w-full items-center gap-2">
                          <span className="truncate font-semibold">@{m.roster_name}</span>
                          <span className={isWorking ? "text-[13px] text-blue-700" : "text-[13px] text-zinc-600"}>{m.state}</span>
                        </span>
                        <span className="ui-meta w-full truncate" title={`${shortModel(m.model)} · Read through post #${m.last_read_seq}`}>
                          {isMonitor ? `Wake ${formatWakeCountdown(board.monitor_wake_at)}` : m.agent_name}
                        </span>
                      </button>
                      {m.role !== "coordinator" && board.status === "active" && (
                        <button
                          type="button"
                          aria-label={`Remove @${m.roster_name}`}
                          disabled={killMemberMut.isPending}
                          onClick={() => {
                            if (window.confirm(`Stop @${m.roster_name} and remove them from #${board.title}?`)) killMemberMut.mutate(m.roster_name);
                          }}
                          className="ui-icon text-zinc-500 hover:text-red-700"
                        >
                          <Trash2 size={15} />
                        </button>
                      )}
                    </div>
                  );
                })}

                {killedRosterMembers.length > 0 && (
                  <div className="mt-3">
                    <div className="px-1.5 pb-1 text-[13px] font-semibold text-zinc-400">
                      Removed ({killedRosterMembers.length})
                    </div>
                    {killedRosterMembers.map((m) => (
                      <button type="button"
                        key={m.roster_name}
                        onClick={() => { setRosterOpen(false); setSelectedRoster(m.roster_name); }}
                        className={`mb-1 flex w-full cursor-pointer items-center justify-between rounded-md px-2.5 py-1.5 text-sm text-zinc-400 hover:bg-zinc-50 ${
                          selectedRoster === m.roster_name ? "bg-zinc-100 text-zinc-700" : ""
                        }`}
                      >
                        <span className="font-mono line-through">@{m.roster_name}</span>
                        <span className="text-[13px]">removed</span>
                      </button>
                    ))}
                  </div>
                )}
              </div>

            {board.status === "active" && (
              <button type="button" onClick={() => setAddMemberOpen(true)} className="ui-secondary mx-5 mb-5">
                <UserPlus size={16} /> Add member
              </button>
            )}
          </aside>
        )}

        <div className={`min-w-0 flex-1 flex-col overflow-hidden bg-white ${selectedMember ? "hidden xl:flex" : rosterOpen && showRoster ? "hidden lg:flex" : "flex"}`}>
          {!board && activeBoardId ? (
            <p role="status" className="m-auto text-sm text-zinc-600">Loading board…</p>
          ) : !board ? (
            <div className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-center">
              <div className="flex h-11 w-11 items-center justify-center rounded-full border border-zinc-200 bg-zinc-50 text-zinc-700">
                <MessageSquare className="h-5 w-5" />
              </div>
              <div className="max-w-sm space-y-1">
                <h2 className="text-sm font-bold text-zinc-950">Start a board</h2>
                <p className="text-sm leading-relaxed text-zinc-500">
                  Create a shared conversation and tag agents to give them work.
                </p>
              </div>
              <button
                type="button"
                onClick={() => setNewBoardOpen(true)}
                className="ui-primary"
              >
                <Plus className="h-3.5 w-3.5" />
                New board
              </button>
            </div>
          ) : (
            <>
              <div className="flex shrink-0 flex-wrap items-center gap-2 px-[var(--workspace-gutter)] pt-4">
                {showRoster && <button type="button" onClick={() => setRosterOpen(true)} className="ui-secondary px-2 lg:hidden">
                  Members ({activeRosterMembers.length})
                </button>}
                {posts.length > 0 && <>
                  <select value={filterMember} onChange={(e) => setFilterMember(e.target.value)} aria-label="Filter posts by member" className="ui-field w-auto max-w-28 px-2 sm:max-w-44 sm:px-3">
                    <option value="all">All posts ({posts.length})</option>
                    {activeRosterMembers.map((m) => <option key={m.roster_name} value={m.roster_name}>@{m.roster_name}</option>)}
                  </select>
                  {board.status === "active" && <label className="ui-meta ml-auto flex min-h-10 items-center gap-2">
                    <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} className="size-4 accent-zinc-900" />
                    <span>Follow<span className="sr-only sm:not-sr-only"> new posts</span></span>
                  </label>}
                </>}
              </div>
              <div className="min-h-0 flex-1 overflow-y-auto px-[var(--workspace-gutter)] py-2 [overflow-wrap:anywhere]">
                {filteredPosts.length === 0 ? (
                  <div className="mx-auto max-w-md p-6 text-center text-sm text-zinc-600">
                    {filterMember !== "all" ? (
                      <>No posts involving @{filterMember}. <button type="button" className="underline" onClick={() => setFilterMember("all")}>Show all posts</button></>
                    ) : board.status !== "active" ? "This board closed without any posts."
                      : activeRosterMembers.length ? "Tag a member or @all to start the conversation."
                      : "Open Members and add an agent to start the conversation."}
                  </div>
                ) : (
                  <div className="flex flex-col divide-y divide-zinc-200">
                    {filteredPosts.map((p, idx) => {
                      const knownHandles = new Set<string>([
                        "all",
                        "simon",
                        ...members.map((m) => m.roster_name.toLowerCase()),
                      ]);
                      const senderLower = p.sender_name.toLowerCase();
                      const mentions = (p.mentions ?? []).filter((m) => {
                        const lm = m.toLowerCase();
                        return lm !== senderLower && knownHandles.has(lm) && !p.body.toLowerCase().includes("@" + lm);
                      });
                      return (
                        <Fragment key={p.id}>
                          {idx === firstNewIdx && (
                            <div className="my-1 flex items-center gap-2.5 text-[13px] font-bold text-blue-600">
                              <span className="h-px flex-1 bg-blue-200" />
                              <span>New</span>
                              <span className="h-px flex-1 bg-blue-200" />
                            </div>
                          )}
                          <div className="py-5">
                            <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2 text-sm">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="font-semibold text-zinc-950">
                                  @{p.sender_name}
                                </span>
                                {mentions.length > 0 && (
                                  <>
                                    <span className="text-zinc-400">&rarr;</span>
                                    {mentions.map((m) => (
                                      <span
                                        key={m}
                                        className="font-medium text-blue-700"
                                      >
                                        @{m}
                                      </span>
                                    ))}
                                  </>
                                )}
                              </div>
                              <span className="ui-meta shrink-0">
                                #{p.seq} &middot; {formatClock(p.created_at)}
                              </span>
                            </div>
                            <div className="min-w-0 text-sm leading-relaxed text-zinc-800">
                              {renderFormattedBody(p.body)}
                            </div>
                          </div>
                        </Fragment>
                      );
                    })}
                    <div ref={feedBottomRef} className="border-0" />
                  </div>
                )}
              </div>

              {board.status === "active" && <>
                {postMut.isError && postMut.variables.id === activeBoardId && <p role="alert" className="px-3 text-sm text-red-700">Could not post. Try again.</p>}
                <form
                  className="flex shrink-0 items-center gap-2 border-t border-zinc-200 px-[var(--workspace-gutter)] py-4"
                  onSubmit={(e) => {
                    e.preventDefault();
                    if (!composer.trim() || postMut.isPending) return;
                    postMut.mutate({ id: activeBoardId, body: composer.trim() });
                  }}
                >
                  <input
                    aria-label={`Post to #${board.title}`}
                    value={composer}
                    onChange={(e) => setComposer(e.target.value)}
                    placeholder="Message the team"
                    className="ui-field flex-1"
                  />
                  <button
                    type="submit"
                    disabled={!composer.trim() || postMut.isPending}
                    className="ui-primary"
                  >
                    <Send className="h-3.5 w-3.5" />
                    Post
                  </button>
                </form>
              </>}
            </>
          )}
        </div>

        {selectedMember && (
          <div className="absolute inset-0 z-10 flex min-w-0 flex-col border-l border-zinc-200 bg-zinc-50 [overflow-wrap:anywhere] xl:static xl:w-80 xl:shrink-0">
            <div className="flex items-start justify-between gap-2 border-b border-zinc-200 bg-white px-3.5 py-3">
              <div className="min-w-0">
                <div className="flex items-center gap-1.5 font-mono text-sm font-bold text-zinc-950">
                  <span>@{selectedMember.roster_name}</span>
                  <span className="font-sans font-normal text-zinc-500">(private thread)</span>
                </div>
                <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[13px] text-zinc-500">
                  <span className="truncate font-mono">{selectedMember.agent_name}</span>
                  {latestTraceId && (
                    <button
                      type="button"
                      onClick={() => onOpenTrace(latestTraceId)}
                      className="inline-flex items-center gap-1 font-mono text-[13px] font-semibold text-blue-700 hover:underline"
                    >
                      <Activity className="h-3 w-3" />
                      OTel #{latestTraceId.slice(0, 6)}
                    </button>
                  )}
                </div>
              </div>
              <button
                type="button"
                onClick={() => setSelectedRoster("")}
                aria-label="Close private thread drawer"
                className="rounded p-1 text-zinc-400 hover:bg-zinc-100 hover:text-zinc-900"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            </div>

            <div className="flex-1 space-y-2.5 overflow-y-auto p-3">
              {memberLiveStream && (
                <div className="rounded-lg border border-blue-200 bg-blue-50/70 p-2.5 text-sm">
                  <div className="mb-1 flex items-center gap-1.5 font-mono text-[13px] font-bold uppercase text-blue-700">
                    <span className="h-1.5 w-1.5 rounded-full bg-blue-600 animate-pulse" />
                    Live turn
                  </div>
                  {memberLiveStream.tools.map((tc) => (
                    <div key={tc.id} className="mb-1 font-mono text-[13px] text-zinc-800">
                      {tc.name} ({tc.status})
                    </div>
                  ))}
                  {memberLiveStream.text && (
                    <div className="whitespace-pre-wrap text-[13px] text-zinc-800">
                      {memberLiveStream.text}
                    </div>
                  )}
                </div>
              )}

              {drawerToolSpans.length > 0 && (
                <div className="space-y-1.5">
                  <div className="flex items-center gap-1 text-[13px] font-bold text-zinc-500">
                    <Terminal className="h-3 w-3" />
                    Recent Tool Calls ({drawerToolSpans.length})
                  </div>
                  {drawerToolSpans.slice(0, 5).map((sp) => {
                    const attrs = decodeSpanAttrs(sp.attributes);
                    const output = typeof attrs.output === "string" ? attrs.output : "";
                    return (
                      <div
                        key={sp.span_id}
                        className="rounded-lg border border-zinc-200 bg-white p-2.5 text-sm"
                      >
                        <div className="flex items-center justify-between gap-2 font-mono text-[13px] font-bold text-zinc-950">
                          <span className="truncate">{sp.name.replace(/^tool\./, "")}</span>
                          <span className="shrink-0 text-[13px] font-normal text-zinc-500">
                            {sp.duration_ms}ms
                          </span>
                        </div>
                        {output && (
                          <pre className="mt-1 max-h-20 overflow-hidden whitespace-pre-wrap font-mono text-[13px] leading-4 text-zinc-600">
                            {output.slice(0, 260)}
                          </pre>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}

              <div className="space-y-1.5">
                <div className="text-[13px] font-bold text-zinc-500">
                  Private Thread ({drawerMsgs.length})
                </div>
                {drawerMsgs.length === 0 ? (
                  <div className="rounded-lg border border-zinc-200 bg-white p-3 text-sm text-zinc-500">
                    No private messages yet.
                  </div>
                ) : (
                  drawerMsgs.map((m) => (
                    <div
                      key={m.id}
                      className={`rounded-lg border p-2.5 text-sm ${
                        m.role === "user"
                          ? "border-zinc-300 bg-zinc-100 text-zinc-900"
                          : "border-zinc-200 bg-white text-zinc-800"
                      }`}
                    >
                      <div className="mb-1 flex items-center justify-between font-mono text-[13px] font-semibold uppercase text-zinc-500">
                        <span>{m.role}</span>
                        <span>{formatClock(m.created_at)}</span>
                      </div>
                      <div className="max-h-40 min-w-0 overflow-y-auto text-[13px] leading-relaxed">
                        {renderFormattedBody(m.content)}
                      </div>
                    </div>
                  ))
                )}
              </div>
            </div>

            {sendDmMut.isError && sendDmMut.variables.member.thread_id === selectedThreadId && <p role="alert" className="px-3 text-sm text-red-700">Could not send. Try again.</p>}
            <form
              className="border-t border-zinc-200 bg-white p-3"
              onSubmit={(e) => {
                e.preventDefault();
                if (!dmInput.trim() || sendDmMut.isPending) return;
                sendDmMut.mutate({ member: selectedMember, content: dmInput.trim() });
              }}
            >
              <div className="mb-1.5 text-[13px] font-semibold text-zinc-500">
                Private message to @{selectedMember.roster_name}
              </div>
              <div className="flex items-center gap-1.5">
                <input
                  aria-label={`Private message to @${selectedMember.roster_name}`}
                  value={dmInput}
                  onChange={(e) => setDmInput(e.target.value)}
                  placeholder={`Message @${selectedMember.roster_name}…`}
                  className="ui-field flex-1"
                />
                <button
                  type="submit"
                  disabled={!dmInput.trim() || sendDmMut.isPending}
                  className="ui-primary"
                >
                  Send
                </button>
              </div>
            </form>
          </div>
        )}
      </div>

      {newBoardOpen && (
        <Dialog title="New board" busy={createBoardMut.isPending} onClose={() => setNewBoardOpen(false)}>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              if (nbTitle.trim() && !createBoardMut.isPending) createBoardMut.mutate();
            }}
          >
            <div className="flex flex-col gap-3">
              <div className="grid gap-2.5 sm:grid-cols-2">
                <div>
                  <label htmlFor="nbTitle" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Board Title
                  </label>
                  <input id="nbTitle"
                    pattern=".*\S.*"
                    title="Enter a board title"
                    value={nbTitle}
                    onChange={(e) => setNbTitle(e.target.value)}
                    placeholder="e.g. auth-refactor"
                    required
                    className="ui-field"
                  />
                </div>
                <div>
                  <label htmlFor="nbIssueKey" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Linked Issue (optional)
                  </label>
                  <select id="nbIssueKey"
                    value={nbIssueKey}
                    onChange={(e) => {
                      const key = e.target.value;
                      setNbIssueKey(key);
                      const found = sortedIssues.find((i) => i.key === key);
                      if (found && !nbTitle.trim()) {
                        setNbTitle(found.key.toLowerCase());
                      }
                      if (found?.branch) {
                        setNbBranch(found.branch);
                      }
                    }}
                    className="ui-field"
                  >
                    <option value="">No issue</option>
                    {sortedIssues.map((i) => (
                      <option key={i.id} value={i.key}>
                        {i.key} — {i.title.slice(0, 48)}
                      </option>
                    ))}
                  </select>
                </div>
              </div>

              <div className="grid gap-2.5 sm:grid-cols-2">
                <div>
                  <label htmlFor="nbCoordAgentId" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    @coordinator Agent
                  </label>
                  <select id="nbCoordAgentId"
                    value={nbCoordAgentId}
                    onChange={(e) => setNbCoordAgentId(e.target.value)}
                    className="ui-field"
                  >
                    <option value="">Spawn fresh coordinator</option>
                    {agents.map((a) => (
                      <option key={a.id} value={a.id}>
                        {a.name} ({shortModel(a.model)})
                      </option>
                    ))}
                  </select>
                </div>
                <div>
                  <label htmlFor="nbModel" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Model
                  </label>
                  <input id="nbModel"
                    value={nbModel}
                    onChange={(e) => setNbModel(e.target.value)}
                    className="ui-field"
                  />
                </div>
              </div>

              <div className="grid gap-2.5 sm:grid-cols-2">
                <div>
                  <label htmlFor="nbRepo" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Repo (optional)
                  </label>
                  <select id="nbRepo"
                    value={nbCustomRepoMode ? "__custom__" : nbRepo}
                    onChange={(e) => {
                      const val = e.target.value;
                      if (val === "__custom__") {
                        setNbCustomRepoMode(true);
                        setNbRepo("");
                        setNbBranch("main");
                        return;
                      }
                      setNbCustomRepoMode(false);
                      setNbRepo(val);
                      const found = sortedRepos.find((r) => r.ref === val);
                      setNbBranch(found?.default_branch || (val ? "main" : ""));
                    }}
                    className="ui-field"
                  >
                    <option value="">No repo</option>
                    {sortedRepos.map((r) => (
                      <option key={r.ref} value={r.ref}>
                        {r.owner}/{r.name} ({r.provider})
                      </option>
                    ))}
                    <option value="__custom__">Custom ref or HTTPS URL...</option>
                  </select>
                  {nbCustomRepoMode && (
                    <input
                      value={nbRepo}
                      onChange={(e) => setNbRepo(e.target.value)}
                      placeholder="artifacts:private/flockr or https://..."
                      className="mt-1.5 w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
                    />
                  )}
                </div>
                <div>
                  <label htmlFor="nbBranch" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Start Branch
                  </label>
                  {nbCustomRepoMode ? (
                    <input
                      id="nbBranch"
                      value={nbBranch}
                      onChange={(e) => setNbBranch(e.target.value)}
                      placeholder="main"
                      className="ui-field"
                    />
                  ) : (
                    <select id="nbBranch"
                      value={nbBranch}
                      onChange={(e) => setNbBranch(e.target.value)}
                      disabled={!nbRepo}
                      className="ui-field disabled:bg-zinc-100 disabled:text-zinc-400"
                    >
                      {!nbRepo ? (
                        <option value="">Pick a repo first</option>
                      ) : nbBranchesQ.isLoading ? (
                        <option value={nbBranch || "main"}>Loading branches...</option>
                      ) : (
                        (nbBranchesQ.data?.branches ?? [nbBranch || "main"]).map((b) => (
                          <option key={b} value={b}>
                            {b}
                          </option>
                        ))
                      )}
                    </select>
                  )}
                </div>
              </div>

              <label className="flex items-center gap-2 text-sm text-zinc-700">
                <input
                  type="checkbox"
                  checked={nbIncludeMonitor}
                  onChange={(e) => setNbIncludeMonitor(e.target.checked)}
                />
                <span>Include @monitor watchdog agent (5m stall debounce)</span>
              </label>

              <div>
                <label htmlFor="nbPrompt" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                  Opening Brief to @coordinator (optional)
                </label>
                <textarea id="nbPrompt"
                  value={nbPrompt}
                  onChange={(e) => setNbPrompt(e.target.value)}
                  rows={3}
                  placeholder="Describe the goal; @coordinator will be woken immediately with #1..."
                  className="ui-field"
                />
              </div>

              {createBoardMut.isError && <p role="alert" className="text-sm text-red-700">{createBoardMut.error.message}. Check the details and try again.</p>}
              <div className="flex justify-end gap-2">
                <button
                  type="button"
                  disabled={createBoardMut.isPending}
                  onClick={() => setNewBoardOpen(false)}
                  className="ui-secondary"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={createBoardMut.isPending}
                  className="ui-primary"
                >
                  {createBoardMut.isPending ? "Creating..." : "Create Board"}
                </button>
              </div>
            </div>
          </form>
        </Dialog>
      )}

      {addMemberOpen && (
        <Dialog title="Add board member" busy={addMemberMut.isPending} onClose={() => setAddMemberOpen(false)}>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              if (!memberError && !addMemberMut.isPending) addMemberMut.mutate();
            }}
          >
            <div className="flex flex-col gap-3">
              <div className="grid gap-2.5 sm:grid-cols-2">
                <div>
                  <label htmlFor="amName" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Roster Name
                  </label>
                  <input id="amName"
                    aria-invalid={Boolean(amName && memberError)}
                    aria-describedby="roster-feedback"
                    value={amName}
                    onChange={(e) => setAmName(e.target.value)}
                    placeholder="e.g. backend, verifier"
                    required
                    className="ui-field"
                  />
                  <p id="roster-feedback" role="alert" className="text-sm text-red-700">{amName && memberError}</p>
                </div>
                <div>
                  <label htmlFor="amRole" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Role
                  </label>
                  <select id="amRole"
                    value={amRole}
                    onChange={(e) => setAmRole(e.target.value as "worker" | "monitor")}
                    className="ui-field"
                  >
                    <option value="worker">worker</option>
                    <option value="monitor">monitor</option>
                  </select>
                </div>
              </div>
              <div>
                <label htmlFor="amModel" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                  Model Override (optional)
                </label>
                <input id="amModel"
                  value={amModel}
                  onChange={(e) => setAmModel(e.target.value)}
                  placeholder="Defaults to @coordinator model"
                  className="ui-field"
                />
              </div>
              <div className="grid gap-2.5 sm:grid-cols-2">
                <div>
                  <label htmlFor="amRepo" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Repo Override (optional)
                  </label>
                  <select id="amRepo"
                    value={amCustomRepoMode ? "__custom__" : amRepo}
                    onChange={(e) => {
                      const val = e.target.value;
                      if (val === "__custom__") {
                        setAmCustomRepoMode(true);
                        setAmRepo("");
                        setAmBranch("main");
                        return;
                      }
                      setAmCustomRepoMode(false);
                      setAmRepo(val);
                      const found = sortedRepos.find((r) => r.ref === val);
                      setAmBranch(found?.default_branch || (val ? "main" : ""));
                    }}
                    className="ui-field"
                  >
                    <option value="">Use @coordinator repo</option>
                    {sortedRepos.map((r) => (
                      <option key={r.ref} value={r.ref}>
                        {r.owner}/{r.name} ({r.provider})
                      </option>
                    ))}
                    <option value="__custom__">Custom ref or HTTPS URL...</option>
                  </select>
                  {amCustomRepoMode && (
                    <input
                      value={amRepo}
                      onChange={(e) => setAmRepo(e.target.value)}
                      placeholder="artifacts:private/flockr or https://..."
                      className="mt-1.5 w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
                    />
                  )}
                </div>
                <div>
                  <label htmlFor="amBranch" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                    Branch
                  </label>
                  {amCustomRepoMode ? (
                    <input
                      id="amBranch"
                      value={amBranch}
                      onChange={(e) => setAmBranch(e.target.value)}
                      placeholder="main"
                      className="ui-field"
                    />
                  ) : (
                    <select id="amBranch"
                      value={amBranch}
                      onChange={(e) => setAmBranch(e.target.value)}
                      disabled={!amRepo}
                      className="ui-field disabled:bg-zinc-100 disabled:text-zinc-400"
                    >
                      {!amRepo ? (
                        <option value="">Inherits repo branch</option>
                      ) : amBranchesQ.isLoading ? (
                        <option value={amBranch || "main"}>Loading branches...</option>
                      ) : (
                        (amBranchesQ.data?.branches ?? [amBranch || "main"]).map((b) => (
                          <option key={b} value={b}>
                            {b}
                          </option>
                        ))
                      )}
                    </select>
                  )}
                </div>
              </div>
              <div>
                <label htmlFor="amBrief" className="mb-1 block text-[13px] font-semibold text-zinc-600">
                  Initial Brief (posts @name &lt;brief&gt; to wake)
                </label>
                <textarea id="amBrief"
                  value={amBrief}
                  onChange={(e) => setAmBrief(e.target.value)}
                  rows={3}
                  placeholder="What this worker owns and what done looks like..."
                  className="ui-field"
                />
              </div>
              {addMemberMut.isError && <p role="alert" className="text-sm text-red-700">{addMemberMut.error.message}. Check the details and try again.</p>}
              <div className="flex justify-end gap-2">
                <button
                  type="button"
                  disabled={addMemberMut.isPending}
                  onClick={() => setAddMemberOpen(false)}
                  className="ui-secondary"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  disabled={addMemberMut.isPending || Boolean(amName && memberError)}
                  className="ui-primary"
                >
                  {addMemberMut.isPending ? "Adding..." : "Add Member"}
                </button>
              </div>
            </div>
          </form>
        </Dialog>
      )}
    </>
  );
}
