import { useState } from "react";
import { demoMode, useDemo } from "./useWorkDemo";
import type { components } from "../../api/schema.gen";

import { Dialog } from "../../components/Dialog";
import type { AgentRow, IssueRow } from "../../db/collections";
import { defaultModel } from "../../lib/flockr-helpers";

export type Project = components["schemas"]["WorkProject"];
export type Launch = { agentId: string; agentName: string; threadId: string; issueKey: string; status: string };
export const field = "ui-field mt-1.5";
export const primary = "ui-primary";
export const secondary = "ui-secondary";

export function ProjectPicker({ projects, value, onChange, onBusy }: {
  projects: Project[];
  value: string;
  onChange: (id: string) => void;
  onBusy: (value: boolean) => void;
}) {
  const demo = useDemo();
  const [creating, setCreating] = useState(demoMode && !projects.length);
  const [name, setName] = useState("");
  const [key, setKey] = useState("");
  const [repo, setRepo] = useState("");
  const createProject = () => {
    onBusy(true);
    const project = demo.createProject(key.trim().toUpperCase(), name.trim(), repo.trim());
    onChange(project.id);
    setCreating(false);
    setName("");
    setKey("");
    setRepo("");
    onBusy(false);
  };
  if (creating) return (
    <fieldset className="space-y-3 rounded-lg border border-zinc-200 p-3">
      <legend className="px-1 font-semibold">Create a project</legend>
      <label className="block">Project name<input className={field} required value={name} onChange={e => setName(e.target.value)} /></label>
      <label className="block">Project key<input className={field} required placeholder="SHOP" value={key} onChange={e => setKey(e.target.value.toUpperCase())} /></label>
      <label className="block">Repository reference (optional)<input className={field} placeholder="github:owner/repo" value={repo} onChange={e => setRepo(e.target.value)} /></label>
      <div className="flex flex-wrap gap-2">
        <button type="button" className={secondary} disabled={!name.trim() || !key.trim() || projects.some(p => p.key === key.trim().toUpperCase())}
          onClick={createProject}>Create project</button>
        {!!projects.length && <button type="button" onClick={() => setCreating(false)}>Use existing</button>}
      </div>
    </fieldset>
  );
  return (
    <div>
      <div className="flex items-center justify-between">
        <label htmlFor="work-project">Project</label>
        {demoMode && <button type="button" className="ui-meta font-medium hover:underline" onClick={() => { onChange(""); setCreating(true); }}>New project</button>}
      </div>
      <select id="work-project" className={field} required value={value} onChange={e => onChange(e.target.value)}>
        <option value="">Choose a project</option>
        {projects.map(project => <option key={project.id} value={project.id}>{project.name} ({project.key})</option>)}
      </select>
    </div>
  );
}

export function AssignWork({ agents, projects, issues, issue, onClose, onAgentLaunched }: {
  agents: AgentRow[];
  projects: Project[];
  issues: IssueRow[];
  issue?: IssueRow;
  onClose: () => void;
  onAgentLaunched: (result: Launch) => void;
}) {
  const [projectId, setProjectId] = useState(issue?.project_id ?? (projects.length === 1 ? projects[0].id : ""));
  const [issueKey, setIssueKey] = useState(issue?.key ?? "");
  const [target, setTarget] = useState("");
  const [creatingProject, setCreatingProject] = useState(false);
  const [model, setModel] = useState(defaultModel);
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const project = projects.find(p => p.id === projectId);
  const choices = issues.filter(item => item.project_id === projectId);
  const linked = choices.find(item => item.key === issueKey);
  const draftKey = projectId + "/" + issueKey;
  const instructions = drafts[draftKey] ?? (linked ? [linked.title, linked.body].filter(Boolean).join("\n\n") : "");
  const agent = agents.find(a => a.id === target);
  const fresh = target === "new";
  const mismatch = project?.repo_ref && agent?.repo_ref && project.repo_ref.split("@")[0] !== agent.repo_ref.split("@")[0];
  const canStart = project && instructions.trim() && !mismatch && (!issueKey || linked) && (agent || (fresh && model.trim()));
  const demo = useDemo();
  const start = () => {
    if (!demoMode || !project || !canStart) return;
    const result = demo.assign(project, linked, agent, model, instructions.trim());
    onClose();
    onAgentLaunched(result);
  };
  const busy = creatingProject;
  return (
    <Dialog title={issue ? "Assign " + issue.key : "Assign work"} busy={busy} onClose={onClose}>
      <fieldset disabled={busy} className="space-y-4">
        {issue ? <p className="font-semibold">{project?.name ?? "Project unavailable"} · {issue.title}</p> : <>
          <ProjectPicker projects={projects} value={projectId} onBusy={setCreatingProject}
            onChange={id => { setProjectId(id); setIssueKey(""); setTarget(""); }} />
          <label className="block">Issue
            <select className={field} value={issueKey} disabled={!project} onChange={e => setIssueKey(e.target.value)}>
              <option value="">New issue</option>
              {choices.map(item => <option key={item.id} value={item.key}>{item.key} · {item.title}</option>)}
            </select>
          </label>
        </>}
        {issueKey && !linked && <p role="alert">This issue is unavailable. Select another issue or reopen the form.</p>}
        <label className="block">Agent
          <select data-autofocus={project ? "" : undefined} className={field} value={target} onChange={e => setTarget(e.target.value)}>
            <option value="">Choose an agent</option>
            {agents.map(a => <option key={a.id} value={a.id}>{a.name}</option>)}
            <option value="new">Create a dedicated agent</option>
          </select>
        </label>
        {fresh && <label className="block">Model<input className={field} value={model} onChange={e => setModel(e.target.value)} /></label>}
        {project && <div className="ui-meta space-y-1">
          <p>Project repository · {project.repo_ref || "None"}</p>
          {agent && agent.repo_ref !== project.repo_ref && <p>Agent repository · {agent.repo_ref || "None"}</p>}
          {mismatch && <p role="alert" className="text-red-700">The repositories differ. Choose a matching or dedicated agent.</p>}
          {linked?.assignee_agent_id && linked.assignee_agent_id !== target && <p>Currently assigned to {agents.find(a => a.id === linked.assignee_agent_id)?.name || "another agent"}.</p>}
        </div>}
        <label className="block">Instructions
          <textarea rows={4} value={instructions} onChange={e => setDrafts({ ...drafts, [draftKey]: e.target.value })} placeholder="What should the agent deliver?" className={field} />
        </label>
        {project && (agent || fresh) && <p className="text-sm [overflow-wrap:anywhere]">
          {linked ? "Assign " + linked.key : "Create an issue in " + project.name + " and assign it"} to {agent?.name || "a new agent"}.
        </p>}
        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" className={secondary} onClick={onClose}>Cancel</button>
          <button type="button" disabled={!canStart || busy} className={primary} onClick={start}>
            Start work
          </button>
        </div>
      </fieldset>
    </Dialog>
  );
}
