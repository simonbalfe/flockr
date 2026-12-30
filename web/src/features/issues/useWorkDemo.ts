import { createContext, useContext, useEffect, useState } from "react";
import type { AgentRow, IssueRow, RunRow, ThreadRow } from "../../db/collections";
import type { useFlockrData } from "../../lib/use-flockr-data";
import type { Project } from "./AssignWork";

import { isPreview as demoMode } from "../../lib/preview";
export { demoMode };

let nextPreviewId = 0;
function previewId() {
  return "preview-" + ++nextPreviewId;
}

function makeRun(id: string, agent: string, prompt: string, result = ""): RunRow {
  const now = new Date().toISOString();
  return {
    request_id: id, agent_id: agent, thread_id: "thread-" + id, prompt,
    status: result ? "done" : "running", final_answer: result, error: "",
    wake_at: null, created_at: now, updated_at: now,
  };
}

function threadFor(run: RunRow, key: string): ThreadRow {
  return {
    id: run.thread_id, agent_id: run.agent_id, issue_key: key, title: run.prompt.split("\n")[0],
    acp_session_id: "", created_at: run.created_at,
  };
}

type IssueValues = Pick<IssueRow, "priority" | "kind" | "estimate_minutes" | "parent_id">;
const defaultIssueValues: IssueValues = { priority: "medium", kind: "feature", estimate_minutes: null, parent_id: null };

function createIssueRow(project: Project, key: string, title: string, body: string, values: IssueValues): IssueRow {
  const now = new Date().toISOString();
  return {
    id: previewId(), project_id: project.id, key, title, body, ...values,
    state: "todo", branch: "", pr_url: "", assignee_agent_id: null, created_at: now, updated_at: now,
  };
}

export type WorkData = Omit<ReturnType<typeof useFlockrData>, "issues" | "agents" | "runs" | "threads"> & {
  issues: IssueRow[];
  agents: AgentRow[];
  runs: RunRow[];
  threads: ThreadRow[];
};

export function useWorkDemo(source: WorkData) {
  const [snapshot, setSnapshot] = useState<WorkData>(() => {
    if (!demoMode) return source;
    const runs = [
      makeRun("review", "a1", "Review mobile checkout"),
      makeRun("receipt", "a2", "Fix receipt email", "The receipt now includes the order number and itemized total. All three sample orders passed."),
    ];
    const issues = source.issues.map(issue => {
      const run = issue.key === "SHOP-1" ? runs[0] : issue.key === "SHOP-2" ? runs[1] : null;
      return run ? { ...issue, assignee_agent_id: run.agent_id, state: run.final_answer ? "done" : "in_progress" } : issue;
    });
    return { ...source, issues, runs, threads: runs.map((run, index) => threadFor(run, "SHOP-" + (index + 1))) };
  });
  useEffect(() => {
    if (!demoMode) return;
    const timers = snapshot.runs.filter(r => r.status === "running" && r.request_id !== "review").map(run => {
      const ms = Math.max(0, Date.parse(run.created_at) + 5500 - Date.now());
      return window.setTimeout(() => {
        const now = new Date().toISOString();
        setSnapshot(prev => {
          const key = prev.threads.find(t => t.id === run.thread_id)?.issue_key;
          return {
            ...prev,
            runs: prev.runs.map(r => r.request_id === run.request_id ? {
              ...r, status: "done", updated_at: now,
              final_answer: "Sample result: the draft is ready for review. No files were changed or messages sent.",
            } : r),
            issues: prev.issues.map(i => i.key === key ? { ...i, state: "done", updated_at: now } : i),
          };
        });
      }, ms);
    });
    return () => timers.forEach(window.clearTimeout);
  }, [snapshot.runs]);
  function createProject(key: string, name: string, repo_ref: string) {
    const project = { id: previewId(), key, name, repo_ref, created_at: new Date().toISOString() };
    setSnapshot(prev => ({ ...prev, projects: [...prev.projects, project] }));
    return project;
  }
  function updateIssue(id: string, values: Partial<IssueValues>) {
    setSnapshot(prev => ({ ...prev, issues: prev.issues.map(i => i.id === id ? { ...i, ...values, updated_at: new Date().toISOString() } : i) }));
  }
  function createIssue(project: Project, key: string, title: string, body: string, values: IssueValues) {
    const issue = createIssueRow(project, key, title, body, values);
    setSnapshot(prev => ({ ...prev, issues: [issue, ...prev.issues] }));
    return issue;
  }
  function assign(project: Project, linked: IssueRow | undefined, selected: AgentRow | undefined, model: string, prompt: string) {
    let n = 1;
    while (snapshot.issues.some(i => i.key === project.key + "-" + n)) n++;
    const issue = linked ?? createIssueRow(project, project.key + "-" + n, prompt.split("\n")[0], prompt, defaultIssueValues);
    const agent = selected ?? {
      id: previewId(), name: issue.key + " agent", model, repo_ref: project.repo_ref, lifecycle: "spawn_per_key",
      webhook_rule: "", sandbox_mode: "none", role: "Worker", provider: "demo", allowed_integrations: [], created_at: new Date().toISOString(),
    };
    const run = makeRun(previewId(), agent.id, prompt);
    setSnapshot(prev => ({
      ...prev, agents: selected ? prev.agents : [...prev.agents, agent],
      issues: [{ ...issue, state: "in_progress", assignee_agent_id: agent.id }, ...prev.issues.filter(i => i.id !== issue.id)],
      threads: [threadFor(run, issue.key), ...prev.threads], runs: [run, ...prev.runs],
    }));
    return { agentId: agent.id, agentName: agent.name, issueKey: issue.key, threadId: run.thread_id, status: run.status };
  }
  function resolve(id: string) {
    setSnapshot(prev => ({ ...prev, decisions: prev.decisions.filter(d => d.id !== id) }));
  }
  function removeAgent(id: string) {
    setSnapshot(prev => ({ ...prev, agents: prev.agents.filter(a => a.id !== id), threads: prev.threads.filter(t => t.agent_id !== id), runs: prev.runs.filter(r => r.agent_id !== id) }));
  }
  function setPreviewData(update: (data: WorkData) => WorkData) {
    if (demoMode) setSnapshot(update);
  }
  return { data: demoMode ? snapshot : source, setPreviewData, createProject, createIssue, updateIssue, assign, resolve, removeAgent };
}

export const DemoContext = createContext<ReturnType<typeof useWorkDemo> | null>(null);

export function useDemo() {
  const demo = useContext(DemoContext);
  if (!demo) throw new Error("Missing demo context");
  return demo;
}
