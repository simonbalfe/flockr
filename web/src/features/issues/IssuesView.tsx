import { MessageResponse } from "../../components/ai-elements/message";
import { demoMode, useDemo } from "./useWorkDemo";
import { useCallback, useDeferredValue, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { ArrowUpRight, Plus, Search } from "lucide-react";
import { api } from "../../api/v1";
import { defaultModel } from "../../lib/flockr-helpers";
import { EmptyState, LoadingState, PageHeader } from "../../components/app-kit";
import type { AgentRow, IssueRow, ThreadRow, RunRow } from "../../db/collections";

import { Dialog } from "../../components/Dialog";
import { AssignWork, ProjectPicker, field, primary, secondary, type Launch, type Project } from "./AssignWork";
import {
  IssueFieldInputs, KINDS, KindTag, PRIORITIES, PriorityTag, estimateLabel, issueTotals, issueTree, parseHours, subtreeIds, toHoursInput,
  type IssueFieldValues, type IssueKind, type IssuePriority,
} from "./issueFields";
import { IssueList } from "./IssueList";
import { NONE, SNAPPER, STATUSES, byPriority, flockrRows, isClosed, snapperRows, statusLabel, type IssueListRow } from "./issueRows";
import { Failure, SnapperTaskDialog } from "./SnapperTaskDialog";
import { snapperPrefix, useSnapperTasks, webUrl } from "./snapper";

export type IssueAgentLaunchResult = Launch;

export interface IssuesViewProps {
  issues: IssueRow[];
  threads: ThreadRow[];
  runs: RunRow[];
  onOpenAgent: (id: string, threadId: string, issueKey: string) => void;
  agents: AgentRow[];
  projects: Project[];
  onFlash: (msg: string) => void;
  onAgentLaunched: (result: IssueAgentLaunchResult) => void;
}

function apiError(error: { detail?: string; errors?: Array<{ message?: string }> | null } | undefined, fallback: string) {
  const reasons = error?.errors?.map(e => e.message).filter(Boolean).join(", ");
  return new Error([error?.detail ?? fallback, reasons].filter(Boolean).join(": "));
}

interface NewIssueModalProps {
  issues: IssueRow[];
  projects: Project[];
  onClose: () => void;
  onFlash: (msg: string) => void;
}



const TOP_LEVEL = "none";

type Filters = { status: string; priority: string; category: string; group: string; parent: string };
const NO_FILTERS: Filters = { status: "", priority: "", category: "", group: "", parent: "" };
const PROJECT_STORE = "flockr.issues.project";

const repoName = (ref: string) => ref.replace(/^[^:]+:/, "").replace(/@.*$/, "");

function rememberedProject() {
  return new URLSearchParams(window.location.search).get("project")
    ?? (demoMode ? "" : localStorage.getItem(PROJECT_STORE) ?? "");
}

function rememberProject(value: string) {
  if (!demoMode) localStorage.setItem(PROJECT_STORE, value);
  const params = new URLSearchParams(window.location.search);
  if (value) params.set("project", value);
  else params.delete("project");
  window.history.replaceState(null, "", `${window.location.pathname}?${params.toString()}`);
}

function NewIssueModal({ issues, projects, onClose, onFlash }: NewIssueModalProps) {
  const demo = useDemo();
  const [creatingProject, setCreatingProject] = useState(false);
  const [issKey, setIssKey] = useState("");
  const [issTitle, setIssTitle] = useState("");
  const [issBody, setIssBody] = useState("");
  const [values, setValues] = useState<IssueFieldValues>({ priority: "medium", kind: "feature", hours: "", parentId: "" });
  const estimate = parseHours(values.hours);

  const [projectId, setProjectId] = useState(projects.length === 1 ? projects[0].id : "");
  const project = projects.find((p) => p.id === projectId);
  const createIssueMut = useMutation({
    mutationFn: async () => {
      if (!project || !issKey.trim() || !issTitle.trim()) throw new Error("Choose a project and enter a key and title.");
      if (demoMode) return demo.createIssue(project, issKey.trim(), issTitle.trim(), issBody.trim(), {
        priority: values.priority, kind: values.kind, estimate_minutes: estimate ?? null, parent_id: values.parentId || null,
      });
      const { data, error } = await api.POST("/api/v1/issues", {
        body: {
          key: issKey.trim().toUpperCase(),
          project_id: projectId,
          title: issTitle.trim(),
          body: issBody.trim(),
          kind: values.kind as IssueKind,
          priority: values.priority as IssuePriority,
          estimate_minutes: estimate ?? undefined,
          parent: values.parentId || undefined,
          branch: `flockr/${issKey.trim().toUpperCase()}`,
        },
      });
      if (error || !data) throw apiError(error, "Failed to create issue");
      return data;
    },
    onSuccess: (iss) => {
      onClose();
      onFlash(`Created ${iss.key}`);
    },
  });

  return (
    <Dialog title="New issue" onClose={onClose} busy={createIssueMut.isPending || creatingProject}>
      <fieldset disabled={createIssueMut.isPending || creatingProject} className="space-y-4">
        <ProjectPicker onBusy={setCreatingProject} projects={projects} value={projectId} onChange={id => { setProjectId(id); setIssKey(""); setValues({ ...values, parentId: "" }); }} />
        <label className="block">Issue key<input className={field} placeholder={project ? project.key + "-123" : "Key"}
          value={issKey} onChange={e => setIssKey(e.target.value.toUpperCase())} /></label>
        <label className="block">Title<input value={issTitle} onChange={e => setIssTitle(e.target.value)} className={field} /></label>
        <label className="block">Description<textarea value={issBody} onChange={e => setIssBody(e.target.value)} rows={4} className={field} /></label>
        <IssueFieldInputs values={values} onChange={setValues} issues={issues} projectId={projectId} />
        {!/^[A-Z0-9]+(?:-[A-Z0-9]+)*$/.test(issKey) && issKey && <p role="alert" className="text-red-700">Use letters, digits and single hyphens.</p>}
        {createIssueMut.isError && <p role="alert" className="text-red-700">Could not create this issue. {createIssueMut.error.message}</p>}
        <div className="flex justify-end gap-2">
          <button type="button" className={secondary} onClick={onClose}>Cancel</button>
          <button type="button" className={primary} disabled={estimate === undefined || !project || !issTitle.trim() || !/^[A-Z0-9]+(?:-[A-Z0-9]+)*$/.test(issKey) || createIssueMut.isPending} onClick={() => createIssueMut.mutate()}>
            {createIssueMut.isPending ? "Creating…" : "Create issue"}
          </button>
        </div>
      </fieldset>
    </Dialog>
  );
}

function fieldValues(issue: IssueRow): IssueFieldValues {
  return { priority: issue.priority, kind: issue.kind, hours: toHoursInput(issue.estimate_minutes), parentId: issue.parent_id ?? "" };
}

type FieldName = keyof IssueFieldValues;
type FieldEdits = Partial<Record<FieldName, { value: string; from: string }>>;

function EditIssueForm({ issue, issues }: { issue: IssueRow; issues: IssueRow[] }) {
  const demo = useDemo();
  const [edits, setEdits] = useState<FieldEdits>({});
  const [saved, setSaved] = useState<FieldEdits>({});
  const live = fieldValues(issue);
  const shown = (name: FieldName) => edits[name]?.value ?? (saved[name]?.from === live[name] ? saved[name].value : live[name]);
  const values: IssueFieldValues = { priority: shown("priority"), kind: shown("kind"), hours: shown("hours"), parentId: shown("parentId") };
  const change = (next: IssueFieldValues) => {
    const updated = { ...edits };
    for (const name of Object.keys(next) as FieldName[]) {
      if (next[name] === values[name]) continue;
      const from = edits[name]?.from ?? values[name];
      if (next[name] === from) delete updated[name];
      else updated[name] = { value: next[name], from };
    }
    setEdits(updated);
  };
  const estimate = parseHours(values.hours);
  const changes = {
    ...(edits.priority && { priority: edits.priority.value as IssuePriority }),
    ...(edits.kind && { kind: edits.kind.value as IssueKind }),
    ...(edits.hours && estimate !== undefined && estimate !== parseHours(edits.hours.from) && { estimate_minutes: estimate }),
    ...(edits.parentId && { parent: edits.parentId.value || null }),
  };
  const save = useMutation({
    mutationFn: async () => {
      if (demoMode) {
        const { parent, ...rest } = changes;
        demo.updateIssue(issue.id, { ...rest, ...(parent !== undefined && { parent_id: parent }) });
        return;
      }
      const { error } = await api.PATCH("/api/v1/issues/{id}", { params: { path: { id: issue.id } }, body: changes });
      if (error) throw apiError(error, "Failed to save");
    },
    onSuccess: () => {
      setSaved(Object.fromEntries(Object.entries(edits).map(([name, edit]) => [name, { value: edit.value, from: live[name as FieldName] }])));
      setEdits({});
    },
  });
  return (
    <form className="space-y-3 border-t border-zinc-200 pt-4" onSubmit={e => { e.preventDefault(); save.mutate(); }}>
      <fieldset disabled={save.isPending}>
        <IssueFieldInputs values={values} onChange={next => { save.reset(); change(next); }} issues={issues} projectId={issue.project_id} selfId={issue.id} />
      </fieldset>
      {save.isError && <p role="alert" className="text-red-700">{save.error.message}</p>}
      <div className="flex items-center justify-end gap-3">
        {save.isSuccess && <p role="status" className="ui-meta">Saved</p>}
        <button type="submit" className={secondary} disabled={estimate === undefined || !Object.keys(changes).length || save.isPending}>
          {save.isPending ? "Saving…" : "Save changes"}
        </button>
      </div>
    </form>
  );
}

interface RunIssueModalProps {
  issue: IssueRow;
  projects: Project[];
  agents: AgentRow[];
  onClose: () => void;
  onFlash: (msg: string) => void;
  onAgentLaunched: (result: Omit<Launch, "status">) => void;
}

function RunIssueModal({ issue, projects, agents, onClose, onFlash, onAgentLaunched }: RunIssueModalProps) {
  const [runMode, setRunMode] = useState<"ephemeral" | "existing">("ephemeral");
  const [runExistingAgentId, setRunExistingAgentId] = useState(() => agents[0]?.id ?? "");
  const [runModel, setRunModel] = useState(defaultModel);

  const launchIssueAgentMut = useMutation({
    mutationFn: async () => {
      let targetId = runExistingAgentId || agents[0]?.id;
      let targetName = agents.find((a) => a.id === targetId)?.name ?? "agent";
      if (runMode === "ephemeral") {
        const slug = issue.key.toLowerCase().replace(/[^a-z0-9-]/g, "-");
        const existing = agents.find((a) => a.name === slug);
        if (existing) {
          targetId = existing.id;
          targetName = existing.name;
        } else {
          const { data: created, error } = await api.POST("/api/v1/agents", {
            body: {
              name: slug,
              lifecycle: "spawn_per_key",
              webhook_rule: `spawn_per_key: issue ${issue.key}`,
              sandbox_mode: "lazy",
              role: `Ephemeral work session dedicated to solving ${issue.key}: ${issue.title}`,
              provider: "pi",
              model: runModel.trim() || defaultModel,
              repo_ref: projects.find((p) => p.id === issue.project_id)?.repo_ref,
              allowed_integrations: ["docs", "sandbox", "inbox", "issues"],
            },
          });
          if (error || !created) throw new Error("Failed to spawn ephemeral agent");
          targetId = created.id;
          targetName = created.name;
        }
      }
      if (!targetId) throw new Error("No target agent");
      const { data: sent, error } = await api.POST("/api/v1/agents/{id}/messages", {
        params: { path: { id: targetId } },
        body: { content: `Work on ${issue.key}: ${issue.title}${issue.body ? "\n\nSpec: " + issue.body : ""}` },
      });
      if (error || !sent?.thread_id) throw new Error("Run not confirmed. Check the conversation before retrying.");
      return { agentId: targetId, agentName: targetName, issueKey: issue.key, threadId: sent?.thread_id ?? "" };
    },
    onSuccess: (res) => {
      onClose();
      onAgentLaunched(res);
      onFlash(`Started ${res.issueKey} on ${res.agentName}`);
    },
  });

  return (
    <Dialog title={"Run agent on " + issue.key} busy={launchIssueAgentMut.isPending} onClose={onClose}>
      <form onSubmit={(e) => { e.preventDefault(); launchIssueAgentMut.mutate(); }}>
        <div className="flex flex-col gap-3">
          <div className="rounded-md border border-zinc-200 bg-zinc-50 p-2.5 text-xs font-semibold text-zinc-900">
            {issue.title}
          </div>
          <div className="flex flex-col gap-2">
            <label className={`flex cursor-pointer items-start gap-2.5 rounded-md border p-3 ${runMode === "ephemeral" ? "border-zinc-900 bg-zinc-50" : "border-zinc-200"}`}>
              <input
                type="radio"
                name="runMode"
                checked={runMode === "ephemeral"}
                onChange={() => setRunMode("ephemeral")}
                className="mt-0.5"
              />
              <div>
                <div className="text-xs font-bold text-zinc-950">
                  Fresh ephemeral agent (<span className="font-mono">{issue.key.toLowerCase()}</span>)
                </div>
                <div className="text-[11px] text-zinc-500">Dedicated isolated sbx session just for this issue.</div>
              </div>
            </label>
            <label className={`flex cursor-pointer items-start gap-2.5 rounded-md border p-3 ${runMode === "existing" ? "border-zinc-900 bg-zinc-50" : "border-zinc-200"}`}>
              <input
                type="radio"
                name="runMode"
                checked={runMode === "existing"}
                onChange={() => setRunMode("existing")}
                className="mt-0.5"
              />
              <div className="flex-1">
                <div className="text-xs font-bold text-zinc-950">Send to existing agent</div>
                <select
                  disabled={runMode !== "existing"}
                  value={runExistingAgentId}
                  onChange={(e) => setRunExistingAgentId(e.target.value)}
                  className="mt-1.5 w-full rounded border border-zinc-300 bg-white px-2 py-1 font-mono text-xs disabled:opacity-50"
                >
                  {agents.map((a) => (
                    <option key={a.id} value={a.id}>
                      {a.name} ({a.lifecycle})
                    </option>
                  ))}
                </select>
              </div>
            </label>
          </div>
          {runMode === "ephemeral" && (
            <div>
              <label className="mb-1 block text-[11px] font-semibold text-zinc-600">Model</label>
              <input
                value={runModel}
                onChange={(e) => setRunModel(e.target.value)}
                className="w-full rounded-md border border-zinc-300 px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
              />
            </div>
          )}
          {launchIssueAgentMut.isError && <p role="alert">{launchIssueAgentMut.error.message}</p>}
          <div className="flex justify-end gap-2">
            <button type="button" onClick={onClose} className="rounded-md border border-zinc-300 px-3 py-1.5 text-xs font-semibold">
              Cancel
            </button>
            <button type="submit" disabled={launchIssueAgentMut.isPending} className="rounded-md bg-zinc-900 px-3 py-1.5 text-xs font-semibold text-white">
              {launchIssueAgentMut.isPending ? "Starting..." : runMode === "ephemeral" ? "Spawn Ephemeral Agent" : "Dispatch to Agent"}
            </button>
          </div>
        </div>
      </form>
    </Dialog>
  );
}

export function IssuesView({ issues, agents, projects, threads, runs, onOpenAgent, onFlash, onAgentLaunched }: IssuesViewProps) {
  const [search, setSearch] = useState("");
  const [chosenProject, setChosenProject] = useState(rememberedProject);
  const [filters, setFilters] = useState(NO_FILTERS);
  const [showDone, setShowDone] = useState(false);
  const [newIssueOpen, setNewIssueOpen] = useState(false);
  const [detailId, setDetailId] = useState("");
  const [openTaskId, setOpenTaskId] = useState("");
  const [runIssueTarget, setRunIssueTarget] = useState<IssueRow | null>(null);
  const q = useDeferredValue(search.trim().toLowerCase());

  const snapper = useSnapperTasks(tasks => !projects.some(p => p.key === chosenProject) || chosenProject === snapperPrefix(tasks));
  const tasks = useMemo(() => snapper.data?.configured ? snapper.data.tasks : [], [snapper.data]);
  const prefix = snapperPrefix(tasks);
  const snapperProject = projects.find(p => p.key === prefix);
  const snapperValue = tasks.length ? snapperProject?.key ?? SNAPPER : "";

  const fromSnapper = useMemo(() => snapperRows(tasks, snapperProject), [tasks, snapperProject]);
  const fromFlockr = useMemo(
    () => flockrRows(snapperProject ? issues.filter(i => i.project_id !== snapperProject.id) : issues, projects),
    [issues, projects, snapperProject],
  );
  const rows = useMemo(() => [...fromSnapper.rows, ...fromFlockr].sort(byPriority), [fromSnapper, fromFlockr]);
  const openCounts = useMemo(() => {
    const counts = new Map<string, number>([["", 0]]);
    for (const row of rows) {
      if (isClosed(row)) continue;
      counts.set("", counts.get("")! + 1);
      counts.set(row.project, (counts.get(row.project) ?? 0) + 1);
    }
    return counts;
  }, [rows]);

  const projectOptions = [
    ...projects.map(p => ({ value: p.key, label: [p.name, repoName(p.repo_ref ?? ""), p.key === snapperValue && "from Snapper"].filter(Boolean).join(" · ") })),
    ...(snapperValue === SNAPPER ? [{ value: SNAPPER, label: "Snapper" }] : []),
  ];
  const project = projectOptions.some(option => option.value === chosenProject) ? chosenProject : "";
  const inSnapper = !!snapperValue && project === snapperValue;
  const scoped = useMemo(() => project ? rows.filter(row => row.project === project) : rows, [rows, project]);

  const parentOptions = useMemo(() => {
    const parents = new Set(issues.map(i => i.parent_id));
    const listed = new Set(scoped.map(row => row.id));
    return scoped.some(row => row.task) ? [] : issues.filter(i => parents.has(i.id) && listed.has(i.id))
      .sort((a, b) => a.key.localeCompare(b.key, undefined, { numeric: true }));
  }, [issues, scoped]);
  const group = inSnapper && fromSnapper.groups.some(([id]) => id === filters.group) ? filters.group : "";
  const parent = parentOptions.length && (filters.parent === TOP_LEVEL || parentOptions.some(i => i.id === filters.parent)) ? filters.parent : "";

  const { shown, count } = useMemo(() => {
    const subtree = parent && parent !== TOP_LEVEL ? subtreeIds(issues, parent) : null;
    const active = { status: filters.status, priority: filters.priority, category: filters.category, group, parent };
    const tests: Record<keyof Filters, (row: IssueListRow, value: string) => boolean> = {
      status: (row, value) => row.status === value,
      priority: (row, value) => (row.priority || NONE) === value,
      category: (row, value) => value === NONE ? !row.categories.length : row.categories.includes(value),
      group: (row, value) => row.group === value,
      parent: (row, value) => value === TOP_LEVEL ? !row.issue?.parent_id : !!subtree?.has(row.id),
    };
    const names = Object.keys(tests) as (keyof Filters)[];
    const searched = scoped.filter(row => (showDone || !isClosed(row)) && (!q || row.search.includes(q)));
    const matching = (skip?: keyof Filters) =>
      searched.filter(row => names.every(name => name === skip || !active[name] || tests[name](row, active[name])));
    const pools = Object.fromEntries(names.map(name => [name, matching(name)])) as Record<keyof Filters, IssueListRow[]>;
    return {
      shown: matching(),
      count: (name: keyof Filters, value: string) => pools[name].filter(row => tests[name](row, value)).length,
    };
  }, [scoped, issues, q, showDone, filters.status, filters.priority, filters.category, group, parent]);

  const { top, children } = useMemo(() => {
    const byId = new Map(shown.map(row => [row.id, row]));
    const tree = issueTree(issues, shown.flatMap(row => row.issue ?? []));
    const children = new Map<string, IssueListRow[]>();
    const nested = new Set<string>();
    for (const [id, list] of tree) {
      if (!id) continue;
      children.set(id, list.map(issue => byId.get(issue.id)!));
      list.forEach(issue => nested.add(issue.id));
    }
    return { top: shown.filter(row => !nested.has(row.id)), children };
  }, [issues, shown]);

  const totals = useMemo(() => issueTotals(issues), [issues]);
  const threadById = new Map(threads.map(t => [t.id, t]));
  const lastRun = new Map<string, RunRow>();
  for (const run of runs) {
    const key = threadById.get(run.thread_id)?.issue_key;
    if (key && !lastRun.has(key)) lastRun.set(key, run);
  }
  const agentNames = useMemo(() => new Map(agents.map(a => [a.id, a.name])), [agents]);
  const detail = issues.find(iss => iss.id === detailId);
  const openTask = tasks.find(task => task.id === openTaskId);
  const snapperHome = tasks.length && webUrl(tasks[0].url) ? new URL(tasks[0].url).origin : "";

  const openAgentRef = useRef(onOpenAgent);
  useLayoutEffect(() => { openAgentRef.current = onOpenAgent; });
  const openAgent = useCallback((id: string, threadId: string, issueKey: string) => openAgentRef.current(id, threadId, issueKey), []);
  const openRow = useCallback((row: IssueListRow) => {
    if (row.issue) setDetailId(row.id);
    else setOpenTaskId(row.id);
  }, []);
  const runRow = useCallback((row: IssueListRow) => setRunIssueTarget(row.issue ?? null), []);

  const chooseProject = (value: string) => {
    setChosenProject(value);
    setFilters(current => ({ ...current, group: "", parent: "" }));
    rememberProject(value);
  };
  const clear = () => { setSearch(""); setFilters(NO_FILTERS); chooseProject(""); };
  const select = (name: keyof Filters, value: string, label: string, all: string, options: [string, string][], width = "sm:w-40") => (
    <select aria-label={label} className={"ui-field " + width} value={value} onChange={e => setFilters({ ...filters, [name]: e.target.value })}>
      <option value="">{all}</option>
      {options.map(([option, text]) => <option key={option} value={option}>{text} ({count(name, option)})</option>)}
    </select>
  );

  const renderDetail = (iss: IssueRow) => {
    const run = lastRun.get(iss.key);
    const assigned = iss.assignee_agent_id && agentNames.get(iss.assignee_agent_id);
    const running = iss.state === "in_progress" && run?.status === "running";
    const estimate = estimateLabel(iss.estimate_minutes, totals.get(iss.id) ?? 0);
    return (
      <Dialog key={iss.id} title={iss.key} onClose={() => setDetailId("")} className="max-w-2xl">
        <div className="space-y-4 [overflow-wrap:anywhere]">
          <h3 className="text-lg font-semibold">{iss.title}</h3>
          <div className="ui-meta flex flex-wrap items-center gap-x-3 gap-y-1">
            <span>{statusLabel(iss.state)}</span>
            <PriorityTag value={iss.priority} />
            <KindTag value={iss.kind} />
            {estimate && <span>{estimate}</span>}
            <span>{assigned || "Unassigned"}</span>
          </div>
          {iss.body ? <MessageResponse mode="static" className="leading-relaxed">{iss.body}</MessageResponse> : <p>No description provided.</p>}
          <EditIssueForm issue={iss} issues={issues} />
          {run && <button type="button" className={secondary} onClick={() => onOpenAgent(run.agent_id, run.thread_id, iss.key)}>
            {agentNames.get(run.agent_id) || "Latest run"} · {run.status} <ArrowUpRight size={15} />
          </button>}
          {!running && <div className="flex justify-end">
            <button type="button" className={primary} onClick={() => { setDetailId(""); setRunIssueTarget(iss); }}>{demoMode ? "Assign work" : "Run agent"}</button>
          </div>}
        </div>
      </Dialog>
    );
  };

  return (
    <>
      <PageHeader
        title="Issues"
        actions={inSnapper ? snapperHome && (
          <a className={primary} href={snapperHome} target="_blank" rel="noopener noreferrer">Open Snapper <ArrowUpRight size={17} /></a>
        ) : (
          <button type="button" onClick={() => setNewIssueOpen(true)} className={primary}>
            <Plus size={17} />
            New issue
          </button>
        )}
      />
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="workspace-body">
          {snapper.isError && <Failure message={snapper.error.message} onRetry={() => void snapper.refetch()} />}
          {snapper.isPending && <p role="status" className="ui-meta mb-3">Getting Snapper tasks…</p>}
          {snapper.data && !snapper.data.configured && <p className="ui-meta mb-3">Snapper is not connected. Add SNAPPER_API_TOKEN to Flockr.</p>}
          <div className="mb-4 flex flex-wrap items-center gap-2">
            <select aria-label="Filter by project" className="ui-field sm:w-104" value={project} onChange={e => chooseProject(e.target.value)}>
              <option value="">All projects ({openCounts.get("")})</option>
              {projectOptions.map(option => <option key={option.value} value={option.value}>{option.label} ({openCounts.get(option.value) ?? 0})</option>)}
            </select>
            {inSnapper && select("group", group, "Filter by group", "All groups", fromSnapper.groups, "sm:w-56")}
            <div className="grid w-full grid-cols-2 gap-2 sm:flex sm:w-auto sm:flex-wrap">
              {select("status", filters.status, "Filter by status", "All statuses", Object.entries(STATUSES).filter(([value]) => showDone || (value !== "done" && value !== "cancelled")))}
              {select("priority", filters.priority, "Filter by priority", "All priorities", [...Object.entries(PRIORITIES).map(([value, { label }]): [string, string] => [value, label]), [NONE, "No priority"]])}
              {select("category", filters.category, "Filter by category", "All categories", [...Object.entries(KINDS).map(([value, { label }]): [string, string] => [value, label]), [NONE, "No category"]])}
              {!!parentOptions.length && (
                <select aria-label="Filter by parent" className="ui-field sm:w-40" value={parent} onChange={e => setFilters({ ...filters, parent: e.target.value })}>
                  <option value="">All parents</option>
                  <option value={TOP_LEVEL}>Top level only</option>
                  {parentOptions.map(i => <option key={i.id} value={i.id}>{i.key} · {i.title}</option>)}
                </select>
              )}
            </div>
            <label className="relative w-full sm:w-60">
              <Search aria-hidden="true" size={16} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-zinc-500" />
              <input aria-label="Search issues" type="search" value={search} onChange={e => setSearch(e.target.value)}
                placeholder="Title or number" className="ui-field pl-9" />
            </label>
            <label className="flex min-h-10 items-center gap-2 max-md:min-h-11">
              <input type="checkbox" checked={showDone} onChange={e => {
                setShowDone(e.target.checked);
                if (!e.target.checked && (filters.status === "done" || filters.status === "cancelled")) setFilters({ ...filters, status: "" });
              }} />
              Show done
            </label>
            <span role="status" className="ui-meta ml-auto tabular-nums">{shown.length} {shown.length === 1 ? "issue" : "issues"}</span>
          </div>
          {shown.length ? (
            <IssueList rows={top} children={children} lastRun={lastRun} agentNames={agentNames} totals={totals}
              onOpen={openRow} onOpenAgent={openAgent} onRun={runRow} runLabel={demoMode ? "Assign work" : "Run agent"} />
          ) : rows.length ? (
            <EmptyState title="No matching issues" action={<button className="ui-secondary" type="button" onClick={clear}>Clear filters</button>} />
          ) : snapper.isPending ? (
            <LoadingState label="Getting tasks…" />
          ) : (
            <EmptyState title="No issues yet" description="Create an issue to track a task and assign it to an agent." />
          )}
        </div>
      </div>

      {detail && renderDetail(detail)}
      {openTask && <SnapperTaskDialog key={openTask.id} task={openTask} onClose={() => setOpenTaskId("")} />}

      {newIssueOpen && (
        <NewIssueModal
          issues={issues}
          projects={snapperProject ? projects.filter(p => p.id !== snapperProject.id) : projects}
          onClose={() => setNewIssueOpen(false)}
          onFlash={onFlash}
        />
      )}

      {runIssueTarget && !demoMode && (
        <RunIssueModal issue={runIssueTarget} projects={projects} agents={agents} onClose={() => setRunIssueTarget(null)} onFlash={onFlash}
          onAgentLaunched={result => onAgentLaunched({ ...result, status: "running" })} />
      )}
      {runIssueTarget && demoMode && (
        <AssignWork issues={issues} issue={runIssueTarget} agents={agents} projects={projects} onClose={() => setRunIssueTarget(null)} onAgentLaunched={onAgentLaunched}
        />
      )}
    </>
  );
}
