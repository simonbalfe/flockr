import { MessageResponse } from "../../components/ai-elements/message";
import { demoMode, useDemo } from "./useWorkDemo";
import { useMemo, useState, type ReactNode } from "react";
import { useMutation } from "@tanstack/react-query";
import { ArrowUpRight, Plus, Search } from "lucide-react";
import { api } from "../../api/v1";
import { defaultModel } from "../../lib/flockr-helpers";
import { EmptyState, PageHeader } from "../../components/app-kit";
import type { AgentRow, IssueRow, ThreadRow, RunRow } from "../../db/collections";

import { Dialog } from "../../components/Dialog";
import { AssignWork, ProjectPicker, field, primary, secondary, type Launch, type Project } from "./AssignWork";
import {
  IssueFieldInputs, KINDS, KindTag, PRIORITIES, PriorityTag, estimateLabel, issueTotals, issueTree, parseHours, subtreeIds, toHoursInput,
  type IssueFieldValues, type IssueKind, type IssuePriority,
} from "./issueFields";

export type IssueStatusFilter = "all" | "todo" | "in_progress" | "done";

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

const STATUS_TABS: ReadonlyArray<{ id: IssueStatusFilter; label: string }> = [
  { id: "all", label: "All" },
  { id: "todo", label: "To do" },
  { id: "in_progress", label: "In progress" },
  { id: "done", label: "Done" },
];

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
  const [issueSearch, setIssueSearch] = useState("");
  const [issueStatusFilter, setIssueStatusFilter] = useState<IssueStatusFilter>("all");
  const [priorityFilter, setPriorityFilter] = useState("");
  const [kindFilter, setKindFilter] = useState("");
  const [parentFilter, setParentFilter] = useState("");
  const [newIssueOpen, setNewIssueOpen] = useState(false);
  const [detailId, setDetailId] = useState("");
  const [runIssueTarget, setRunIssueTarget] = useState<IssueRow | null>(null);

  const threadById = new Map(threads.map(t => [t.id, t]));
  const lastRun = new Map<string, RunRow>();
  for (const run of runs) {
    const key = threadById.get(run.thread_id)?.issue_key;
    if (key && !lastRun.has(key)) lastRun.set(key, run);
  }
  const agentNames = new Map(agents.map(a => [a.id, a.name]));
  const filteredIssues = useMemo(() => {
    const q = issueSearch.trim().toLowerCase();
    const subtree = parentFilter && parentFilter !== TOP_LEVEL ? subtreeIds(issues, parentFilter) : null;
    return issues.filter((iss) => {
      const st = (iss.state || "").toLowerCase().replace(/[\s-]+/g, "_");
      let okStatus = true;
      if (issueStatusFilter === "todo") {
        okStatus = st === "todo" || st === "open" || st === "backlog" || st === "triage" || st === "unstarted";
      } else if (issueStatusFilter === "in_progress") {
        okStatus = st === "in_progress" || st === "started" || st === "active" || st === "working" || st === "review" || st === "in_review";
      } else if (issueStatusFilter === "done") {
        okStatus = st === "done" || st === "completed" || st === "closed" || st === "canceled" || st === "cancelled";
      }
      const okQ =
        !q ||
        iss.key.toLowerCase().includes(q) ||
        iss.title.toLowerCase().includes(q) ||
        (iss.body || "").toLowerCase().includes(q);
      const okFields = (!priorityFilter || iss.priority === priorityFilter) && (!kindFilter || iss.kind === kindFilter);
      const okParent = subtree ? subtree.has(iss.id) : parentFilter !== TOP_LEVEL || !iss.parent_id;
      return okStatus && okQ && okFields && okParent;
    });
  }, [issues, issueSearch, issueStatusFilter, priorityFilter, kindFilter, parentFilter]);
  const parentOptions = useMemo(() => {
    const parents = new Set(issues.map(i => i.parent_id));
    return issues.filter(i => parents.has(i.id) || i.id === parentFilter)
      .sort((a, b) => a.key.localeCompare(b.key, undefined, { numeric: true }));
  }, [issues, parentFilter]);
  const totals = useMemo(() => issueTotals(issues), [issues]);
  const tree = issueTree(issues, filteredIssues);
  const statusLabel = (state: string) => state === "todo" ? "To do" : state.replaceAll("_", " ").replace(/^./, letter => letter.toUpperCase());
  const detail = issues.find(iss => iss.id === detailId);

  const renderIssues = (parentId: string): ReactNode => (tree.get(parentId) ?? []).map(iss => {
    const run = lastRun.get(iss.key);
    const assigned = iss.assignee_agent_id && agentNames.get(iss.assignee_agent_id);
    const running = iss.state === "in_progress" && run?.status === "running";
    const estimate = estimateLabel(iss.estimate_minutes, totals.get(iss.id) ?? 0);
    return (
      <li key={iss.id}>
        <div className="ui-row flex-wrap justify-between border-b-0 max-sm:gap-2">
          <div className="min-w-0 flex-1 basis-56">
            <h2 className="text-sm font-semibold">
              <button type="button" className="line-clamp-2 w-full text-left hover:underline" onClick={() => setDetailId(iss.id)}>{iss.title}</button>
            </h2>
            <div className="ui-meta mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
              <span>{iss.key}</span>
              <span>{statusLabel(iss.state)}</span>
              <PriorityTag value={iss.priority} />
              <KindTag value={iss.kind} />
              {estimate && <span>{estimate}</span>}
              {assigned && <span>{assigned}</span>}
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-4">
            {run && <button type="button" className="ui-quiet px-0" onClick={() => onOpenAgent(run.agent_id, run.thread_id, iss.key)}>
              Open conversation <ArrowUpRight size={15} />
            </button>}
            {!running && <button type="button" onClick={() => setRunIssueTarget(iss)} className={secondary}>
              {demoMode ? "Assign work" : "Run agent"}
            </button>}
          </div>
        </div>
        {tree.has(iss.id) && (
          <ul aria-label={"Sub-issues of " + iss.key} className="ml-2 divide-y divide-zinc-200 border-t border-l border-zinc-200 pl-4 sm:pl-6 dark:divide-border dark:border-border">
            {renderIssues(iss.id)}
          </ul>
        )}
      </li>
    );
  });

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
        actions={
          <button
            type="button"
            onClick={() => setNewIssueOpen(true)}
            className={primary}
          >
            <Plus size={17} />
            New issue
          </button>
        }
      />
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="workspace-body">
          {!issues.length ? (
            <EmptyState title="No issues yet" description="Create an issue to track a task and assign it to an agent." />
          ) : (
            <>
              <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
                <div role="group" aria-label="Filter by status" className="flex max-w-full flex-wrap items-center rounded-lg bg-zinc-100 p-1">
                  {STATUS_TABS.map(tab => (
                    <button key={tab.id} type="button" aria-pressed={issueStatusFilter === tab.id}
                      className="min-h-8 rounded-md px-3 text-[13px] font-medium text-zinc-600 hover:text-zinc-950 aria-pressed:bg-white aria-pressed:text-zinc-950 aria-pressed:shadow-xs max-md:min-h-10"
                      onClick={() => setIssueStatusFilter(tab.id)}>
                      {tab.label}
                    </button>
                  ))}
                </div>
                <div className="flex flex-wrap gap-2 max-sm:w-full">
                  <select aria-label="Filter by priority" className="ui-field sm:w-36" value={priorityFilter} onChange={e => setPriorityFilter(e.target.value)}>
                    <option value="">All priorities</option>
                    {Object.entries(PRIORITIES).map(([value, { label }]) => <option key={value} value={value}>{label}</option>)}
                  </select>
                  <select aria-label="Filter by type" className="ui-field sm:w-36" value={kindFilter} onChange={e => setKindFilter(e.target.value)}>
                    <option value="">All types</option>
                    {Object.entries(KINDS).map(([value, { label }]) => <option key={value} value={value}>{label}</option>)}
                  </select>
                  <select aria-label="Filter by parent" className="ui-field sm:w-36" value={parentFilter} onChange={e => setParentFilter(e.target.value)}>
                    <option value="">All parents</option>
                    <option value={TOP_LEVEL}>Top level only</option>
                    {parentOptions.map(i => <option key={i.id} value={i.id}>{i.key} · {i.title}</option>)}
                  </select>
                </div>
                <label className="relative w-full sm:w-60">
                  <Search aria-hidden="true" size={16} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-zinc-500" />
                  <input aria-label="Search issues" type="search" value={issueSearch} onChange={e => setIssueSearch(e.target.value)}
                    placeholder="Search issues" className="ui-field pl-9" />
                </label>
              </div>
              {!filteredIssues.length ? (
                <EmptyState title="No matching issues" action={
                  <button className="ui-secondary" type="button" onClick={() => { setIssueSearch(""); setIssueStatusFilter("all"); setPriorityFilter(""); setKindFilter(""); setParentFilter(""); }}>Clear filters</button>
                } />
              ) : (
                <ul className="ui-list">
                  {renderIssues("")}
                </ul>
              )}
            </>
          )}
        </div>
      </div>

      {detail && renderDetail(detail)}

      {newIssueOpen && (
        <NewIssueModal
          issues={issues}
          projects={projects}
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
