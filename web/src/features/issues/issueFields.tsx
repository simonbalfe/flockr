import type { components } from "../../api/schema.gen";
import type { IssueRow } from "../../db/collections";

export type IssuePriority = NonNullable<components["schemas"]["CreateIssueInputBody"]["priority"]>;
export type IssueKind = NonNullable<components["schemas"]["CreateIssueInputBody"]["kind"]>;

export const PRIORITIES: Record<IssuePriority, { label: string; colour: string }> = {
  critical: { label: "Critical", colour: "bg-red-600" },
  high: { label: "High", colour: "bg-orange-500" },
  medium: { label: "Medium", colour: "bg-blue-500" },
  low: { label: "Low", colour: "bg-zinc-400" },
};

export const KINDS: Record<IssueKind, { label: string; colour: string }> = {
  bug: { label: "Bug", colour: "bg-pink-500" },
  feature: { label: "Feature", colour: "bg-emerald-600" },
  tech_debt: { label: "Tech debt", colour: "bg-yellow-600" },
  performance: { label: "Performance", colour: "bg-violet-500" },
  security: { label: "Security", colour: "bg-teal-500" },
};

function Tag({ label, colour, shape }: { label: string; colour?: string; shape: string }) {
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <span aria-hidden="true" className={`size-2 shrink-0 ${shape} ${colour ?? "bg-zinc-400"}`} />
      {label}
    </span>
  );
}

export function PriorityTag({ value }: { value: string }) {
  const priority = PRIORITIES[value as IssuePriority];
  return <Tag label={(priority?.label ?? value) + " priority"} colour={priority?.colour} shape="rounded-full" />;
}

export function KindTag({ value }: { value: string }) {
  const kind = KINDS[value as IssueKind];
  return <Tag label={kind?.label ?? value} colour={kind?.colour} shape="rounded-[2px]" />;
}

function formatHours(minutes: number) {
  return Number((minutes / 60).toFixed(2)) + "h";
}

export function estimateLabel(own: number | null, total: number) {
  if (total > (own ?? 0)) return `${formatHours(own ?? 0)} own, ${formatHours(total)} total`;
  return own ? formatHours(own) : "";
}

export function parseHours(hours: string): number | null | undefined {
  if (!hours.trim()) return null;
  const minutes = Math.round(Number(hours) * 60);
  return Number.isFinite(minutes) && minutes > 0 ? minutes : undefined;
}

export function toHoursInput(minutes: number | null) {
  return minutes ? String(Number((minutes / 60).toFixed(4))) : "";
}

function childrenByParent<T>(issues: T[], parentOf: (issue: T) => string) {
  const children = new Map<string, T[]>();
  for (const issue of issues) {
    const parent = parentOf(issue);
    children.set(parent, [...(children.get(parent) ?? []), issue]);
  }
  return children;
}

export function issueTotals(issues: IssueRow[]) {
  const children = childrenByParent(issues, issue => issue.parent_id ?? "");
  const totals = new Map<string, number>();
  const total = (issue: IssueRow): number => {
    const known = totals.get(issue.id);
    if (known !== undefined) return known;
    totals.set(issue.id, 0);
    const sum = (children.get(issue.id) ?? []).reduce((acc, child) => acc + total(child), issue.estimate_minutes ?? 0);
    totals.set(issue.id, sum);
    return sum;
  };
  issues.forEach(total);
  return totals;
}

export function issueTree(all: IssueRow[], shown: IssueRow[]) {
  const byId = new Map(all.map(issue => [issue.id, issue]));
  const listed = new Set(shown.map(issue => issue.id));
  return childrenByParent(shown, issue => {
    let parent = issue.parent_id;
    while (parent && !listed.has(parent)) parent = byId.get(parent)?.parent_id ?? null;
    return parent ?? "";
  });
}

export function subtreeIds(issues: Pick<IssueRow, "id" | "parent_id">[], rootId: string) {
  const children = childrenByParent(issues, issue => issue.parent_id ?? "");
  const ids = new Set([rootId]);
  for (const id of ids) {
    for (const child of children.get(id) ?? []) ids.add(child.id);
  }
  return ids;
}

function parentChoices(issues: IssueRow[], projectId: string, selfId?: string) {
  const byId = new Map(issues.map(issue => [issue.id, issue]));
  const underSelf = (issue: IssueRow) => {
    for (let current: IssueRow | undefined = issue; current; current = byId.get(current.parent_id ?? "")) {
      if (current.id === selfId) return true;
    }
    return false;
  };
  return issues
    .filter(issue => issue.project_id === projectId && !underSelf(issue))
    .sort((a, b) => a.key.localeCompare(b.key, undefined, { numeric: true }));
}

export interface IssueFieldValues {
  priority: string;
  kind: string;
  hours: string;
  parentId: string;
}

export function IssueFieldInputs({ values, onChange, issues, projectId, selfId }: {
  values: IssueFieldValues;
  onChange: (values: IssueFieldValues) => void;
  issues: IssueRow[];
  projectId: string;
  selfId?: string;
}) {
  const set = (change: Partial<IssueFieldValues>) => onChange({ ...values, ...change });
  return (
    <div className="grid grid-cols-2 gap-3">
      <label>
        <span className="flex items-center gap-1.5">
          <span aria-hidden="true" className={`size-2 rounded-full ${PRIORITIES[values.priority as IssuePriority]?.colour}`} />
          Priority
        </span>
        <select className="ui-field mt-1.5" value={values.priority} onChange={e => set({ priority: e.target.value })}>
          {Object.entries(PRIORITIES).map(([value, { label }]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </label>
      <label>
        <span className="flex items-center gap-1.5">
          <span aria-hidden="true" className={`size-2 rounded-[2px] ${KINDS[values.kind as IssueKind]?.colour}`} />
          Type
        </span>
        <select className="ui-field mt-1.5" value={values.kind} onChange={e => set({ kind: e.target.value })}>
          {Object.entries(KINDS).map(([value, { label }]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </label>
      <label>Estimate (hours)
        <input className="ui-field mt-1.5" inputMode="decimal" placeholder="1.5" value={values.hours}
          aria-invalid={parseHours(values.hours) === undefined} onChange={e => set({ hours: e.target.value })} />
      </label>
      <label>Parent issue
        <select className="ui-field mt-1.5" value={values.parentId} onChange={e => set({ parentId: e.target.value })}>
          <option value="">None</option>
          {parentChoices(issues, projectId, selfId).map(issue => <option key={issue.id} value={issue.id}>{issue.key} · {issue.title}</option>)}
        </select>
      </label>
      {parseHours(values.hours) === undefined && <p role="alert" className="col-span-2 text-red-700">Enter hours above 0, such as 1.5.</p>}
    </div>
  );
}
