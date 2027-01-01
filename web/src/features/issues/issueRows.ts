import type { IssueRow } from "../../db/collections";
import type { Project } from "./AssignWork";
import { PRIORITIES, type IssuePriority } from "./issueFields";
import type { SnapperTask } from "./snapper";

export const STATUSES: Record<string, string> = {
  backlog: "Backlog", todo: "To do", in_progress: "In progress", in_review: "In review", done: "Done", cancelled: "Cancelled",
};
export const SNAPPER = "snapper";
export const NONE = "none";

const ALIASES: Record<string, string> = {
  open: "todo", triage: "todo", unstarted: "todo", started: "in_progress", active: "in_progress", working: "in_progress",
  review: "in_review", completed: "done", closed: "done", canceled: "cancelled",
};
const RANKS = Object.keys(PRIORITIES);

export const nameKey = (value: string) => value.toLowerCase().replace(/[\s-]+/g, "_");
export const statusKey = (value: string) => ALIASES[nameKey(value)] ?? nameKey(value);
export const statusLabel = (value: string) => STATUSES[statusKey(value)] ?? value;
export const isClosed = (row: IssueListRow) => row.status === "done" || row.status === "cancelled";

const rank = (priority: string) => {
  const index = RANKS.indexOf(priority as IssuePriority);
  return index < 0 ? RANKS.length : index;
};

export const byPriority = (a: IssueListRow, b: IssueListRow) => rank(a.priority) - rank(b.priority) || b.updated - a.updated;

export interface IssueListRow {
  id: string;
  number: string;
  title: string;
  search: string;
  status: string;
  priority: string;
  categories: string[];
  updated: number;
  project: string;
  projectName: string;
  group: string;
  groupName: string;
  issue?: IssueRow;
  task?: SnapperTask;
}

export function flockrRows(issues: IssueRow[], projects: Project[]): IssueListRow[] {
  const byId = new Map(projects.map(project => [project.id, project]));
  return issues.map(issue => {
    const project = byId.get(issue.project_id);
    return {
      id: issue.id, number: issue.key, title: issue.title,
      search: [issue.key, issue.title, issue.body ?? ""].join("\n").toLowerCase(),
      status: statusKey(issue.state || ""), priority: issue.priority, categories: issue.kind ? [issue.kind] : [],
      updated: Date.parse(issue.updated_at) || 0,
      project: project?.key ?? "", projectName: project?.name ?? "Unknown project",
      group: "", groupName: "", issue,
    };
  });
}

export function snapperRows(tasks: SnapperTask[], project: Project | undefined) {
  const byId = new Map(tasks.map(task => [task.id, task]));
  const parents = new Set(tasks.map(task => task.parent_id));
  const rootOf = (task: SnapperTask) => {
    const seen = new Set<string>();
    let current = task;
    for (let parent = byId.get(current.parent_id ?? ""); parent && !seen.has(parent.id); parent = byId.get(current.parent_id ?? "")) {
      seen.add(current.id);
      current = parent;
    }
    return current;
  };
  const groups = new Map<string, string>();
  const rows: IssueListRow[] = tasks.map(task => {
    const root = rootOf(task);
    const grouped = parents.has(root.id);
    if (grouped) groups.set(root.id, root.title);
    return {
      id: task.id, number: task.identifier, title: task.title,
      search: [task.identifier, task.title].join("\n").toLowerCase(),
      status: statusKey(task.status), priority: nameKey(task.priority ?? ""),
      categories: task.category ? task.category.split(", ").map(nameKey) : [],
      updated: Date.parse(task.updated_at) || 0,
      project: project?.key ?? SNAPPER, projectName: project?.name ?? "Snapper",
      group: grouped ? root.id : "", groupName: grouped ? root.title : "", task,
    };
  });
  return { rows, groups: [...groups].sort((a, b) => a[1].localeCompare(b[1])) };
}
