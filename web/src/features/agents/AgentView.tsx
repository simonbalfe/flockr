import { PageHeader } from "../../components/app-kit";
import { appFetch, isPreview } from "../../lib/preview";
import { useEffect, useMemo, useState } from "react";
import { eq, useLiveQuery } from "@tanstack/react-db";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, RotateCcw, Settings } from "lucide-react";
import { api } from "../../api/v1";
import { messagesCollection, type RunRow, type ThreadRow } from "../../db/collections";
import type {
  AgentRow,
  AvailableSkill,
  IntegrationRow,
  LiveAgentStream,
} from "../../lib/flockr-helpers";
import { AgentChatTab } from "./AgentChatTab";
import { AgentConfigTab } from "./AgentConfigTab";

export interface AgentViewProps {
  activeAgent: AgentRow | null;
  threadIdHint?: string;
  issueKey?: string;
  onSelectThread: (threadId: string) => void;
  threads: ThreadRow[];
  runs: RunRow[];
  liveStream?: LiveAgentStream;
  pendingRun: boolean;
  showTools?: boolean;
  integrations: IntegrationRow[];
  availableSkills: AvailableSkill[];
  onOpenNewAgent: () => void;
  onOpenNewIntegration: () => void;
  onMessageSent: (agentId: string, threadId?: string) => void;
  onClearFinishedStream?: (agentId: string, runId?: string) => void;
  onFlash: (msg: string) => void;
}

export function AgentView({
  activeAgent,
  threadIdHint,
  issueKey,
  onSelectThread,
  threads,
  runs,
  liveStream: agentStream,
  pendingRun: agentPending,
  showTools = true,
  integrations,
  availableSkills,
  onOpenNewAgent,
  onOpenNewIntegration,
  onMessageSent,
  onClearFinishedStream,
  onFlash,
}: AgentViewProps) {
  const qc = useQueryClient();
  const [configOpen, setConfigOpen] = useState(false);
  const [pendingClearedThreadId, setPendingClearedThreadId] = useState("");

  useEffect(() => {
    setConfigOpen(false);
    setPendingClearedThreadId("");
  }, [activeAgent?.id]);

  const activeAgentId = activeAgent?.id ?? "";
  const agentThreads = useMemo(
    () =>
      threads
        .filter((thread) => thread.agent_id === activeAgentId)
        .sort((a, b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime()),
    [threads, activeAgentId]
  );
  const latestDirectThread = useMemo(
    () => agentThreads.find((candidate) => !candidate.issue_key) ?? agentThreads[0],
    [agentThreads]
  );
  const thread = threadIdHint || issueKey
    ? agentThreads.find((candidate) =>
        (!threadIdHint || candidate.id === threadIdHint) && (!issueKey || candidate.issue_key === issueKey)
      )
    : latestDirectThread;
  const activeAgentThreadId = pendingClearedThreadId && !agentThreads.some((t) => t.id === pendingClearedThreadId)
    ? pendingClearedThreadId
    : (thread?.id ?? "");
  useEffect(() => {
    if (pendingClearedThreadId && agentThreads.some((t) => t.id === pendingClearedThreadId)) {
      setPendingClearedThreadId("");
    }
  }, [pendingClearedThreadId, agentThreads]);
  const threadRuns = runs.filter((run) => run.agent_id === activeAgentId && run.thread_id === activeAgentThreadId);
  const latestRun = threadRuns[0];
  const isLatestDirect = Boolean(pendingClearedThreadId) || !thread || thread.id === latestDirectThread?.id;
  const isolated = !isLatestDirect || (!pendingClearedThreadId && !!thread?.issue_key);
  const liveStream = isolated && !threadRuns.some((run) => run.request_id === agentStream?.runId)
    ? undefined
    : agentStream;
  const pendingRun = (!isolated && agentPending) ||
    threadRuns.some((run) => run.status === "running" || run.status === "queued");

  const clearSessionMut = useMutation({
    mutationFn: async (agentId: string) => {
      const res = await appFetch(`/api/v1/agents/${encodeURIComponent(agentId)}/clear`, {
        method: "POST",
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok || !data?.thread_id) {
        throw new Error(data?.error || "Could not clear session");
      }
      return data as { agent_id: string; thread_id: string };
    },
    onSuccess: (data) => {
      setPendingClearedThreadId(data.thread_id);
      onClearFinishedStream?.(data.agent_id);
      onSelectThread("");
      qc.invalidateQueries({ queryKey: ["v1", "agent-spans", data.agent_id] });
      onFlash("Session cleared");
    },
    onError: (err) => {
      onFlash(err instanceof Error ? err.message : "Could not clear session");
    },
  });

  const { data: liveAgentMessages, isLoadingError, isCrashed } = useLiveQuery({
    queryKey: ["agent-messages", activeAgentThreadId],
    query: (q) =>
      !isPreview && activeAgentThreadId
        ? q
            .from({ m: messagesCollection })
            .where(({ m }) => eq(m.thread_id, activeAgentThreadId))
            .orderBy(({ m }) => m.id, "asc")
        : undefined,
  });

  const previewMessages = isPreview ? threadRuns.flatMap((run, index) => {
    const base = { thread_id: run.thread_id, run_id: run.request_id, tool_calls: null, tool_call_id: "", tokens: 0, created_at: run.created_at };
    const messages = [{ ...base, id: index * 2, role: "user", content: run.prompt }];
    if (run.final_answer) messages.push({ ...base, id: index * 2 + 1, role: "assistant", content: run.final_answer });
    return messages;
  }) : null;
  const activeAgentMessages = useMemo(
    () => liveAgentMessages?.filter((message) => message.thread_id === activeAgentThreadId) ?? [],
    [liveAgentMessages, activeAgentThreadId]
  );

  useEffect(() => {
    if (!activeAgent?.id || !onClearFinishedStream) return;
    if (
      liveStream?.finished &&
      activeAgentMessages.some((m) => m.role === "assistant" && m.run_id === liveStream.runId)
    ) {
      onClearFinishedStream(activeAgent.id, liveStream.runId);
      return;
    }
    const lastMsg = activeAgentMessages[activeAgentMessages.length - 1];
    if (!isolated && agentPending && !liveStream && lastMsg && lastMsg.role === "assistant") {
      onClearFinishedStream(activeAgent.id);
    }
  }, [activeAgent?.id, activeAgentMessages, liveStream, isolated, agentPending, onClearFinishedStream]);

  const activeStream =
    liveStream &&
    !activeAgentMessages.some((m) => m.role === "assistant" && m.run_id === liveStream.runId)
      ? liveStream
      : undefined;

  const agentSpansQ = useQuery({
    queryKey: ["v1", "agent-spans", activeAgent?.id],
    enabled: Boolean(activeAgent?.id),
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/spans", {
        params: { query: { agent_id: activeAgent!.id } },
      });
      if (error) throw new Error("Could not load agent activity");
      return data?.spans ?? [];
    },
  });

  const agentSpans = agentSpansQ.data ?? [];

  if (!activeAgent) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 text-center">
        <div className="text-sm font-semibold text-zinc-900">No agents yet</div>
        <button
          type="button"
          onClick={onOpenNewAgent}
          className="ui-primary"
        >
          <Plus className="h-3.5 w-3.5" />
          New agent
        </button>
      </div>
    );
  }

  if ((threadIdHint || issueKey) && !thread) {
    return (
      <div role="status" className="p-6 text-sm text-zinc-700">
        This conversation is unavailable or still syncing. Choose another conversation or try again later.
      </div>
    );
  }

  const status = latestRun?.status.replaceAll("_", " ");
  const conversation = agentThreads.length > 1 ? "" : [thread?.issue_key, thread?.title].filter(Boolean).join(" · ");
  const readyConnectorsCount = integrations.filter((it) => it.ready).length;

  return (
    <div className="relative flex min-h-0 flex-1 overflow-hidden bg-white">
      <div className="workspace-page overflow-hidden">
        <PageHeader
          title={activeAgent.name}
          subtitle={
            <span role="status" className="flex flex-wrap items-center gap-2">
              {status && <span className="inline-flex items-center gap-1.5 capitalize">
                <span aria-hidden className={`size-2 rounded-full ${status === "running" ? "bg-emerald-600" : status === "failed" ? "bg-red-600" : "bg-zinc-400"}`} />
                {status}
              </span>}
              {conversation || (!status && "Direct chat")}
            </span>
          }
          actions={<>
            {agentThreads.length > 1 && (
              <select
                aria-label="Conversation"
                value={activeAgentThreadId}
                onChange={(event) => onSelectThread(event.target.value)}
                className="ui-field w-auto max-w-[min(62vw,18rem)] truncate"
              >
                {agentThreads.map((item) => {
                  const baseLabel = [item.issue_key, item.title].filter(Boolean).join(" · ") || "Direct chat";
                  const label = !item.issue_key && item.id === latestDirectThread?.id
                    ? "Current session"
                    : !item.issue_key && item.created_at
                      ? `Session · ${new Date(item.created_at).toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}`
                      : baseLabel;
                  return (
                    <option key={item.id} value={item.id}>
                      {label}
                    </option>
                  );
                })}
              </select>
            )}
            {!isPreview && (
              <button
                type="button"
                disabled={clearSessionMut.isPending || (isLatestDirect && activeAgentMessages.length === 0 && !pendingRun && !activeStream)}
                onClick={() => clearSessionMut.mutate(activeAgent.id)}
                className="ui-secondary"
                title="Start a fresh empty session without deleting past traces"
                aria-label="Clear session"
              >
                <RotateCcw size={15} className={clearSessionMut.isPending ? "animate-spin" : ""} />
                <span className="hidden sm:inline">{clearSessionMut.isPending ? "Clearing…" : "Clear session"}</span>
              </button>
            )}
            <button type="button" onClick={() => setConfigOpen((v) => !v)}
              className="ui-secondary" aria-expanded={configOpen} aria-label="Agent settings">
              <Settings size={16} />
              <span className="hidden sm:inline">Settings</span>
            </button>
          </>}
        />

        {(isLoadingError || isCrashed) && <p role="alert" className="px-5 py-2 text-sm text-red-800">Messages unavailable. <button className="underline" onClick={() => window.location.reload()}>Reload</button></p>}
        {agentSpansQ.isError && <p role="alert" className="px-5 py-2 text-sm text-amber-800">Could not load activity. <button className="underline" onClick={() => void agentSpansQ.refetch()}>Retry</button></p>}
        {latestRun?.error && <p role="alert" className="max-h-24 overflow-auto bg-red-50 px-5 py-2 text-sm text-red-800 [overflow-wrap:anywhere]">{latestRun.error}</p>}
        <AgentChatTab
          onFlash={onFlash}
          activeAgent={activeAgent}
          threadId={activeAgentThreadId}
          canCancel={!isolated}
          messages={previewMessages ?? activeAgentMessages}
          readOnly={!isPreview && !pendingClearedThreadId && !!thread && thread.id !== latestDirectThread?.id}
          activeStream={activeStream}
          pendingRun={pendingRun}
          showTools={showTools}
          spans={agentSpans}
          spansLoading={agentSpansQ.isLoading}
          availableSkills={availableSkills}
          readyConnectorsCount={readyConnectorsCount}
          onOpenConfig={() => setConfigOpen(true)}
          onMessageSent={onMessageSent}
          onCancelRun={(recipient) => {
            if (!activeStream?.text) onClearFinishedStream?.(recipient);
          }}
        />
      </div>

      {configOpen && (
        <aside className="absolute inset-y-0 right-0 z-20 flex w-full max-w-[360px] shrink-0 flex-col border-l border-zinc-200 bg-white shadow-lg lg:static lg:shadow-none">
          <AgentConfigTab
            activeAgent={activeAgent}
            integrations={integrations}
            availableSkills={availableSkills}
            onOpenNewIntegration={onOpenNewIntegration}
            onClose={() => setConfigOpen(false)}
            onFlash={onFlash}
          />
        </aside>
      )}
    </div>
  );
}
