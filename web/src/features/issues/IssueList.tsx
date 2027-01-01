import { memo, type ReactNode } from "react";
import { ArrowUpRight } from "lucide-react";
import type { RunRow } from "../../db/collections";
import { KindTag, PriorityTag, estimateLabel } from "./issueFields";
import { statusLabel, type IssueListRow } from "./issueRows";

interface RowActions {
  onOpen: (row: IssueListRow) => void;
  onOpenAgent: (id: string, threadId: string, issueKey: string) => void;
  onRun: (row: IssueListRow) => void;
  runLabel: string;
}

const Row = memo(function Row({ row, run, assigned, total, onOpen, onOpenAgent, onRun, runLabel }: RowActions & {
  row: IssueListRow;
  run?: RunRow;
  assigned: string;
  total: number;
}) {
  const { issue } = row;
  const estimate = issue && estimateLabel(issue.estimate_minutes, total);
  const running = issue?.state === "in_progress" && run?.status === "running";
  return (
    <div className="ui-row flex-wrap justify-between border-b-0 [contain-intrinsic-size:auto_77px] [content-visibility:auto] max-sm:gap-2">
      <div className="min-w-0 flex-1 basis-56">
        <h2 className="text-sm font-semibold">
          <button type="button" className="line-clamp-2 w-full text-left hover:underline" onClick={() => onOpen(row)}>{row.title}</button>
        </h2>
        <div className="ui-meta mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
          <span>{row.number}</span>
          <span className="font-medium text-zinc-900">{row.projectName}</span>
          {row.task && row.projectName !== "Snapper" && <span>From Snapper</span>}
          {row.groupName && row.groupName !== row.title && <span>{row.groupName}</span>}
          <span>{statusLabel(row.status)}</span>
          {row.priority && <PriorityTag value={row.priority} />}
          {row.categories.map(category => <KindTag key={category} value={category} />)}
          {estimate && <span>{estimate}</span>}
          {assigned && <span>{assigned}</span>}
        </div>
      </div>
      {issue && (
        <div className="flex flex-wrap items-center gap-4">
          {run && <button type="button" className="ui-quiet px-0" onClick={() => onOpenAgent(run.agent_id, run.thread_id, issue.key)}>
            Open conversation <ArrowUpRight size={15} />
          </button>}
          {!running && <button type="button" onClick={() => onRun(row)} className="ui-secondary">{runLabel}</button>}
        </div>
      )}
    </div>
  );
});

export const IssueList = memo(function IssueList({ rows, children, lastRun, agentNames, totals, ...actions }: RowActions & {
  rows: IssueListRow[];
  children: Map<string, IssueListRow[]>;
  lastRun: Map<string, RunRow>;
  agentNames: Map<string, string>;
  totals: Map<string, number>;
}) {
  const render = (list: IssueListRow[]): ReactNode => list.map(row => {
    const nested = children.get(row.id);
    return (
      <li key={row.id}>
        <Row {...actions} row={row} run={row.issue && lastRun.get(row.number)}
          assigned={row.task ? row.task.assignee || "Unassigned" : agentNames.get(row.issue?.assignee_agent_id ?? "") ?? ""}
          total={totals.get(row.id) ?? 0} />
        {nested && (
          <ul aria-label={"Sub-issues of " + row.number} className="ml-2 divide-y divide-zinc-200 border-t border-l border-zinc-200 pl-4 sm:pl-6 dark:divide-border dark:border-border">
            {render(nested)}
          </ul>
        )}
      </li>
    );
  });
  return <ul className="ui-list" aria-label="Issues">{render(rows)}</ul>;
});
