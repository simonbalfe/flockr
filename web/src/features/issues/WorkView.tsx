import { PageHeader, SectionTitle } from "../../components/app-kit";
import { MessageResponse } from "../../components/ai-elements/message";
import { useState } from "react";
import { ArrowUpRight, CheckCircle2, ChevronDown, CircleAlert, LoaderCircle, Plus } from "lucide-react";
import type { RunRow } from "../../db/collections";
import type { WorkData } from "./useWorkDemo";
import type { DataState } from "../../lib/use-flockr-data";
import { Decision } from "../inbox/InboxView";
import { AssignWork, primary, secondary, type Launch } from "./AssignWork";

function Status({ state }: { state: DataState }) {
  if (state.error) return (
    <div role="alert" className="flex flex-wrap items-center gap-3 py-3 text-sm text-red-800">
      {state.error}<button type="button" className="underline" onClick={state.retry}>Retry</button>
    </div>
  );
  return state.loading ? <p role="status" className="py-3 text-sm text-zinc-600">Loading…</p> : null;
}

const groups = [
  { label: "Needs you", statuses: ["error", "failed", "cancelled", "canceled"], icon: CircleAlert, tone: "text-amber-700", empty: "No decisions or interrupted runs." },
  { label: "Running", statuses: ["running", "queued"], icon: LoaderCircle, tone: "text-blue-700", empty: "No active runs." },
  { label: "Completed", statuses: ["ok", "done", "completed"], icon: CheckCircle2, tone: "text-emerald-700", empty: "Finished work will appear here." },
];

function Result({ run, agent, issueKey, onOpen }: { run: RunRow; issueKey?: string; agent?: string; onOpen: () => void }) {
  const result = run.error || run.final_answer;
  const time = new Date(run.updated_at);
  const [title, ...instructions] = run.prompt.trim().split("\n");
  return (
    <details className="group min-w-0 text-sm [overflow-wrap:anywhere]">
      <summary className="flex cursor-pointer list-none items-center justify-between gap-3 py-4">
        <div className="min-w-0">
          <span className="line-clamp-2 font-semibold group-open:line-clamp-none">{title || "Agent run"}</span>
          <span className="ui-meta mt-1 block">
            {issueKey && issueKey + " · "}{agent || "Agent unavailable"}{["running", "done", "ok", "completed"].includes(run.status) ? "" : " · " + run.status}{Number.isFinite(time.valueOf()) && <> · <time dateTime={run.updated_at}>{time.toLocaleString(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" })}</time></>}
          </span>
          {result && <span className="mt-2 line-clamp-2 max-w-prose leading-relaxed text-zinc-600 group-open:hidden">{result}</span>}
        </div>
        <span className="flex shrink-0 items-center gap-2 text-[13px] font-medium text-zinc-600 group-hover:text-zinc-950">
          <span className="hidden sm:inline group-open:hidden">{result ? "View result" : "Details"}</span>
          <ChevronDown size={16} className="group-open:rotate-180" />
        </span>
      </summary>
      <div className="mb-4 max-w-prose space-y-3 border-l-2 border-zinc-200 pl-4 leading-relaxed">
        {instructions.length > 0 && <p className="whitespace-pre-wrap text-zinc-600">{instructions.join("\n").trim()}</p>}
        {run.error ? (
          <p className="whitespace-pre-wrap text-red-700">{run.error}</p>
        ) : run.final_answer ? (
          <MessageResponse mode="static">{run.final_answer}</MessageResponse>
        ) : null}
        {agent && <button type="button" className={secondary} onClick={onOpen}>Open conversation <ArrowUpRight size={15} /></button>}
      </div>
    </details>
  );
}

export function WorkView({ data, onOpenAgent, onFlash, onAgentLaunched }: {
  data: WorkData;
  onOpenAgent: (id: string, threadId: string, issueKey?: string) => void;
  onFlash: (message: string) => void;
  onAgentLaunched: (result: Launch) => void;
}) {
  const { decisions, runs, states, projects, agents } = data;
  const [assign, setAssign] = useState(() => new URLSearchParams(window.location.search).get("assign") === "1");
  const [expanded, setExpanded] = useState<string[]>([]);
  const agentNames = new Map(agents.map(a => [a.id, a.name]));
  const threadIssues = new Map(data.threads.map(thread => [thread.id, thread.issue_key]));
  const assignmentState = [states.projects, states.agents, states.issues].find(s => s.error || s.loading);
  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <PageHeader
        title="Work"
        actions={<button type="button" className={primary} disabled={!!assignmentState} onClick={() => setAssign(true)}><Plus size={17} />Assign work</button>}
      />
      <div className="workspace-body">
        {assignmentState && <Status state={assignmentState} />}
        <Status state={states.runs} />
        {states.threads.error && <Status state={states.threads} />}
        {groups.map(({ label, statuses, icon: Icon, tone, empty }, index) => {
          const items = runs.filter(r => statuses.includes(r.status));
          const count = items.length + (index === 0 ? decisions.length : 0);
          const unknown = states.runs.error || states.runs.loading || (index === 0 && (states.decisions.loading || states.decisions.error));
          const limit = expanded.includes(label) ? items.length : 6;
          return (
            <section key={label} className="mb-7">
              <SectionTitle count={unknown ? undefined : count}>
                <Icon className={tone} size={18} />{label}
              </SectionTitle>
              {index === 0 && <Status state={states.decisions} />}
              <div className="ui-list">
                {!unknown && !count && <p className="py-4 text-sm text-zinc-600">{empty}</p>}
                {index === 0 && decisions.map(d => <Decision key={d.id} decision={d} onFlash={onFlash} />)}
                {items.slice(0, limit).map(run => <Result key={run.request_id} run={run} agent={agentNames.get(run.agent_id)} issueKey={threadIssues.get(run.thread_id)} onOpen={() => onOpenAgent(run.agent_id, run.thread_id, threadIssues.get(run.thread_id))} />)}
              </div>
              {items.length > 6 && <button type="button" className="min-h-10 text-sm font-medium text-zinc-600 hover:underline"
                onClick={() => setExpanded(prev => prev.includes(label) ? prev.filter(l => l !== label) : [...prev, label])}>
                {expanded.includes(label) ? "Show fewer" : "Show all " + items.length + " runs"}
              </button>}
            </section>
          );
        })}
        {assign && <AssignWork issues={data.issues} agents={agents} projects={projects} onClose={() => setAssign(false)} onAgentLaunched={onAgentLaunched} />}
      </div>
    </div>
  );
}
