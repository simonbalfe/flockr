import { DemoContext, demoMode, useWorkDemo } from "../features/issues/useWorkDemo";
import { lazy, Suspense, useCallback, useEffect, useMemo, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api/v1";
import type { AgentRow } from "../db/collections";
import { decodeSpanAttrs, type ScreenId } from "../lib/flockr-helpers";
import { buildSkills, isSkillPath } from "../lib/skills";
import { useFlockrData } from "../lib/use-flockr-data";
import { useFlockrEvents } from "../lib/use-flockr-events";
import { useExternalDecisions } from "../features/inbox/externalDecisions";
import { NewAgentModal } from "../features/agents/NewAgentModal";
import { LoadingState } from "./app-kit";
import { CommandPalette } from "./CommandPalette";
import { Dialog } from "./Dialog";
import type { Launch } from "../features/issues/AssignWork";
import { Sidebar, navigation, isScreenAvailable } from "./Sidebar";

const WorkView = lazy(() =>
  import("../features/issues/WorkView").then((m) => ({ default: m.WorkView }))
);
const AgentView = lazy(() =>
  import("../features/agents/AgentView").then((m) => ({ default: m.AgentView }))
);
const InboxView = lazy(() =>
  import("../features/inbox/InboxView").then((m) => ({ default: m.InboxView }))
);
const FilesView = lazy(() =>
  import("../features/files/FilesView").then((m) => ({ default: m.FilesView }))
);
const SkillsView = lazy(() =>
  import("../features/skills/SkillsView").then((m) => ({ default: m.SkillsView }))
);
const AgentConfigView = lazy(() =>
  import("../features/agent-config/AgentConfigView").then((m) => ({ default: m.AgentConfigView }))
);
const ReposView = lazy(() =>
  import("../features/repos/ReposView").then((m) => ({ default: m.ReposView }))
);
const IntegrationsView = lazy(() =>
  import("../features/integrations/IntegrationsView").then((m) => ({
    default: m.IntegrationsView,
  }))
);
const AddIntegrationModal = lazy(() =>
  import("../features/integrations/IntegrationsView").then((m) => ({
    default: m.AddIntegrationModal,
  }))
);
const TracesView = lazy(() =>
  import("../features/traces/TracesView").then((m) => ({ default: m.TracesView }))
);
const IssuesView = lazy(() =>
  import("../features/issues/IssuesView").then((m) => ({ default: m.IssuesView }))
);
const BoardsView = lazy(() =>
  import("./boards-view").then((m) => ({ default: m.BoardsView }))
);

const VALID_SCREENS = new Set<ScreenId>(navigation.filter(item => isScreenAvailable(item.id)).map(item => item.id));
const home = demoMode ? "work" : "inbox";

type Source = keyof ReturnType<typeof useFlockrData>["states"];
const sources: Record<ScreenId, Source[]> = {
  work: [],
  config: ["docs"],
  files: ["docs", "groups"],
  skills: ["docs", "groups"],
  inbox: ["decisions"],
  issues: ["issues", "projects", "agents"],
  agents: ["agents", "threads", "runs"],
  boards: ["boards", "agents"],
  integrations: ["integrations", "secrets"],
  repos: ["repos", "gitOrgs", "secrets"],
  traces: ["spans"],
};

function ScreenData({ screen, states, children }: {
  screen: ScreenId;
  states: ReturnType<typeof useFlockrData>["states"];
  children: React.ReactNode;
}) {
  const required = sources[screen].map(key => states[key]);
  const failure = required.find(state => state.error);
  const loading = required.some(state => state.loading);
  const [loaded, setLoaded] = useState(false);
  useEffect(() => {
    if (!failure && !loading) setLoaded(true);
  }, [failure, loading]);
  return (
    <>
      {failure && <div role="alert" className="flex items-center gap-3 bg-amber-50 px-5 py-4 text-sm text-amber-950">
        {failure.error}
        <button type="button" className="font-semibold underline" onClick={failure.retry}>Retry</button>
      </div>}
      {loaded || (!failure && !loading) ? children : !failure && <LoadingState label="Getting workspace data…" />}
    </>
  );
}

const repoList = { ref: "", branch: "", path: "", view: "", commit: "" };

function readUrlState() {
  if (typeof window === "undefined") return { screen: home as ScreenId, repo: repoList, agent: "", board: "", thread: "", doc: "" };
  const params = new URLSearchParams(window.location.search);
  const raw = params.get("screen") ?? (demoMode ? "" : localStorage.getItem("flockr.screen") ?? "");
  return {
    screen: VALID_SCREENS.has(raw as ScreenId) ? (raw as ScreenId) : home,
    repo: raw === "repos" ? {
      ref: params.get("repo") ?? "",
      branch: params.get("branch") ?? "",
      path: params.get("path") ?? "",
      view: params.get("view") ?? "",
      commit: params.get("commit") ?? "",
    } : repoList,
    thread: params.get("thread") ?? "",
    agent: params.get("agent") ?? "",
    board: params.get("board") ?? "",
    doc: params.get("doc") ?? "",
  };
}

export function FlockrApp() {
  const qc = useQueryClient();
  const initialUrl = useMemo(readUrlState, []);

  const [screen, setScreen] = useState<ScreenId>(initialUrl.screen);
  const [repo, setRepo] = useState(initialUrl.repo);
  const [selectedAgentId, setSelectedAgentId] = useState(initialUrl.agent);
  const [threadId, setThreadId] = useState(initialUrl.thread);
  const [issueKey, setIssueKey] = useState("");
  const [selectedBoardId, setSelectedBoardId] = useState(initialUrl.board);
  const [selectedDocPath, setSelectedDocPath] = useState(initialUrl.doc);
  const [editDoc, setEditDoc] = useState(false);
  const [selectedTraceId, setSelectedTraceId] = useState("");
  const [cmdOpen, setCmdOpen] = useState(false);
  const [newAgentInit, setNewAgentInit] = useState<{ repo?: string; name?: string } | null>(null);
  const [newIntOpen, setNewIntOpen] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<AgentRow | null>(null);
  const [toast, setToast] = useState("");

  const source = useFlockrData();
  const demo = useWorkDemo(source);
  const data = demo.data;
  const events = useFlockrEvents(qc);
  const external = useExternalDecisions();

  const flash = useCallback((msg: string) => {
    setToast(msg);
  }, []);

  useEffect(() => {
    if (!toast) return;
    const timer = window.setTimeout(() => setToast(""), 3200);
    return () => window.clearTimeout(timer);
  }, [toast]);

  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    params.set("screen", screen);
    if (!demoMode) localStorage.setItem("flockr.screen", screen);
    if (selectedAgentId) params.set("agent", selectedAgentId);
    else params.delete("agent");
    if (threadId && selectedAgentId) params.set("thread", threadId);
    else params.delete("thread");
    if (selectedBoardId) params.set("board", selectedBoardId);
    else params.delete("board");
    if (selectedDocPath && (screen === "files" || screen === "skills")) params.set("doc", selectedDocPath);
    else params.delete("doc");
    if (screen !== "issues") params.delete("project");
    for (const [key, value] of Object.entries({ repo: repo.ref, branch: repo.branch, path: repo.path, view: repo.view, commit: repo.commit })) {
      if (screen === "repos" && repo.ref && value) params.set(key, value);
      else params.delete(key);
    }
    const nextSearch = `?${params.toString()}`;
    if (window.location.search !== nextSearch) {
      const method = window.location.search.includes("screen=") ? "pushState" : "replaceState";
      window.history[method](null, "", `${window.location.pathname}${nextSearch}`);
    }
  }, [screen, selectedAgentId, selectedBoardId, threadId, repo, selectedDocPath]);

  useEffect(() => {
    const onPopState = () => {
      const next = readUrlState();
      setScreen(next.screen);
      setRepo(next.repo);
      setSelectedAgentId(next.agent);
      setThreadId(next.thread);
      setIssueKey("");
      setSelectedBoardId(next.board);
      setSelectedDocPath(next.doc);
      setEditDoc(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        if (e.repeat || document.querySelector('dialog[open], [role="dialog"], [aria-modal="true"], .fixed.inset-0')) return;
        setCmdOpen(true);
      }
    };
    window.addEventListener("popstate", onPopState);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("popstate", onPopState);
      window.removeEventListener("keydown", onKey);
    };
  }, []);

  const activeAgent = useMemo(() => {
    if (selectedAgentId) {
      const found = data.agents.find((a) => a.id === selectedAgentId);
      return found ?? null;
    }
    return data.agents[0] ?? null;
  }, [data.agents, selectedAgentId]);

  const deleteAgentMut = useMutation({
    mutationFn: async (ag: AgentRow) => {
      if (demoMode) { demo.removeAgent(ag.id); return ag; }
      const { error } = await api.DELETE("/api/v1/agents/{id}", {
        params: { path: { id: ag.id } },
      });
      if (error) throw new Error(`Failed to delete agent ${ag.name}`);
      return ag;
    },
    onSuccess: (ag) => {
      if (selectedAgentId === ag.id) { setSelectedAgentId(""); setThreadId(""); setIssueKey(""); }
      events.clearAgentState(ag.id);
      setScreen(home);
      setDeleteTarget(null);
      flash(`Deleted agent ${ag.name}`);
    },
  });

  const openAgent = (agentId: string, thread = "", issue = "") => {
    setThreadId(thread);
    setIssueKey(issue);
    setSelectedAgentId(agentId);
    setScreen("agents");
  };
  const onAgentLaunched = (result: Launch) => {
    if (demoMode) { setScreen("work"); flash(result.issueKey + " · " + result.agentName + " is working on it"); return; }
    if (["running", "queued"].includes(result.status)) events.markMessageSent(result.agentId, result.threadId);
    openAgent(result.agentId, result.threadId);
    flash(result.issueKey + " · " + result.agentName + " · " + result.status);
  };
  const openDoc = (target: "files" | "skills", path: string, edit = false) => {
    setSelectedDocPath(path);
    setEditDoc(edit);
    setScreen(target);
  };
  const selectScreen = (next: ScreenId) => {
    setSelectedDocPath("");
    setEditDoc(false);
    setScreen(next);
  };
  const openTrace = useCallback((traceId: string) => {
    setSelectedTraceId(traceId);
    setScreen("traces");
  }, []);

  return (
    <DemoContext.Provider value={demo}>
    <div className="flex h-dvh w-full flex-col overflow-hidden md:flex-row bg-white text-zinc-900">
      <Sidebar
        screen={screen}
        onSelectScreen={selectScreen}
        onOpenCommandPalette={() => setCmdOpen(true)}
        decisionsCount={data.decisions.length + external.items.length}
        boards={data.boards}
        selectedBoardId={selectedBoardId}
        onSelectBoard={(boardId) => {
          setSelectedBoardId(boardId);
          setScreen("boards");
        }}
        agents={data.agents}
        activeAgentId={screen === "agents" ? activeAgent?.id ?? "" : ""}
        onSelectAgent={openAgent}
        onNewAgent={() => setNewAgentInit({})}
        onDeleteAgent={(ag) => { deleteAgentMut.reset(); setDeleteTarget(ag); }}
      />

      <main className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-white">

        <ScreenData key={screen} screen={screen} states={data.states}>
        <Suspense fallback={<LoadingState label="Loading view..." />}>
          {screen === "work" && <WorkView data={data} onOpenAgent={openAgent} onFlash={flash} onAgentLaunched={onAgentLaunched} />}
          {screen === "boards" && (
            <BoardsView
              boards={data.boards}
              agents={data.agents}
              repos={data.repos}
              issues={data.issues}
              selectedBoardId={selectedBoardId}
              onSelectBoard={setSelectedBoardId}
              onOpenTrace={openTrace}
              onFlash={flash}
              streamByAgent={events.streamByAgent}
              decodeSpanAttrs={decodeSpanAttrs}
            />
          )}
          {screen === "files" && (
            <FilesView
              docs={data.docs}
              groups={data.groups}
              initialPath={selectedDocPath || undefined}
              initialEdit={editDoc}
              onSelectPath={(path) => openDoc("files", path)}
              onOpenSkills={(path) => openDoc("skills", path)}
              onFlash={flash}
            />
          )}
          {screen === "skills" && (
            <SkillsView
              docs={data.docs}
              groups={data.groups}
              groupProjects={data.groupProjects}
              path={selectedDocPath}
              onOpen={(path) => openDoc("skills", path)}
              onEdit={(path) => openDoc("files", path, true)}
              onFlash={flash}
            />
          )}
          {screen === "inbox" && <InboxView decisions={data.decisions} external={external} onFlash={flash} />}
          {screen === "issues" && (
            <IssuesView
              issues={data.issues}
              agents={data.agents}
              projects={data.projects}
              threads={data.threads}
              runs={data.runs}
              onOpenAgent={openAgent}
              onFlash={flash}
              onAgentLaunched={onAgentLaunched}
            />
          )}
          {screen === "agents" && selectedAgentId && !activeAgent && (
            <div role="status" className="p-6 text-sm">This agent is unavailable or still syncing. <button className="underline" onClick={() => setScreen(home)}>Back to home</button></div>
          )}
          {screen === "agents" && (!selectedAgentId || activeAgent) && (
            <AgentView
              activeAgent={activeAgent}
              onSelectThread={(id: string) => activeAgent && openAgent(activeAgent.id, id)}
              threadIdHint={threadId || undefined}
              issueKey={issueKey || data.threads.find(t => t.id === threadId && t.agent_id === activeAgent?.id)?.issue_key || undefined}
              runs={data.runs}
              threads={data.threads}
              liveStream={activeAgent?.id ? events.streamByAgent[activeAgent.id] : undefined}
              pendingRun={activeAgent?.id ? Boolean(events.pendingAgentRun[activeAgent.id]) : false}
              integrations={data.integrations}
              availableSkills={data.availableSkills}
              onOpenNewAgent={() => setNewAgentInit({})}
              onOpenNewIntegration={() => setNewIntOpen(true)}
              onMessageSent={events.markMessageSent}
              onClearFinishedStream={events.clearFinishedStream}
              onFlash={flash}
            />
          )}
          {screen === "config" && (
            <AgentConfigView
              skillCount={buildSkills(data.docs).length}
              onOpenSkills={() => selectScreen("skills")}
              onOpenRepo={(target) => {
                setRepo({ ...target, commit: "" });
                setScreen("repos");
              }}
            />
          )}
          {screen === "repos" && (
            <ReposView
              location={repo}
              onNavigate={setRepo}
              orgs={data.gitOrgs}
              repos={data.repos}
              secretNames={data.secrets?.names ?? []}
              secretCount={data.secrets?.count}
              onSpawnAgentOnRepo={(repoRef, suggestedName) =>
                setNewAgentInit({ repo: repoRef, name: suggestedName })
              }
              onFlash={flash}
            />
          )}
          {screen === "integrations" && (
            <IntegrationsView integrations={data.integrations} secrets={data.secrets} onFlash={flash} />
          )}
          {screen === "traces" && (
            <TracesView agents={data.agents} runs={data.runs} spans={data.spans} initialTraceId={selectedTraceId || undefined} />
          )}
        </Suspense>
        </ScreenData>
      </main>

      {deleteTarget && (
        <Dialog title={"Delete " + deleteTarget.name + "?"} busy={deleteAgentMut.isPending} onClose={() => setDeleteTarget(null)}>
          <p>This permanently deletes this agent, its conversations, runs and board memberships. This cannot be undone.</p>
          {deleteAgentMut.isError && <p className="mt-3 text-red-700" role="alert">Deletion was not confirmed. Check the agent list before retrying.</p>}
          <div className="mt-5 flex flex-wrap justify-end gap-3">
            <button type="button" className="min-h-11 px-4" disabled={deleteAgentMut.isPending} onClick={() => setDeleteTarget(null)}>Cancel</button>
            <button type="button" className="min-h-11 rounded-lg bg-red-700 px-4 font-semibold text-white" disabled={deleteAgentMut.isPending}
              onClick={() => deleteAgentMut.mutate(deleteTarget)}>{deleteAgentMut.isPending ? "Deleting…" : "Delete agent"}</button>
          </div>
        </Dialog>
      )}

      {newAgentInit && (
        <NewAgentModal
          repos={data.repos}
          availableSkills={data.availableSkills}
          initialRepo={newAgentInit.repo}
          initialName={newAgentInit.name}
          onClose={() => setNewAgentInit(null)}
          onCreated={(ag) => {
            openAgent(ag.id);
          }}
          onFlash={flash}
        />
      )}

      {newIntOpen && (
        <Suspense fallback={null}>
          <AddIntegrationModal
            secrets={data.secrets}
            onClose={() => setNewIntOpen(false)}
            onFlash={flash}
          />
        </Suspense>
      )}

      <CommandPalette
        open={cmdOpen}
        onClose={() => setCmdOpen(false)}
        agents={data.agents}
        boards={data.boards}
        integrations={data.integrations}
        docs={data.docs}
        onNavigate={selectScreen}
        onSelectAgent={openAgent}
        onSelectBoard={(boardId) => {
          setSelectedBoardId(boardId);
          setScreen("boards");
        }}
        onSelectDoc={(path) => openDoc(isSkillPath(path) ? "skills" : "files", path)}
      />

      {toast && (
        <div role="status" className="fixed bottom-4 left-4 right-4 z-40 truncate md:left-60 md:right-auto rounded-md bg-zinc-900 px-3.5 py-2 text-xs font-medium text-white">
          {toast}
        </div>
      )}
    </div>
    </DemoContext.Provider>
  );
}
