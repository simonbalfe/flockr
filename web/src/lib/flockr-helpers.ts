import type { components } from "../api/schema.gen";
import type { AgentRow, DecisionRow, IssueRow } from "../db/collections";

export type { AgentRow, DecisionRow, IssueRow };

export const defaultModel = "openai-codex/gpt-6.3-astra";

export type ScreenId =
  | "work"
  | "config"
  | "inbox"
  | "issues"
  | "agents"
  | "boards"
  | "files"
  | "skills"
  | "repos"
  | "integrations"
  | "traces";

export type CoreDoc = components["schemas"]["CoreDoc"];
export type CoreSkillGroup = components["schemas"]["CoreSkillGroup"];
export type GroupProject = components["schemas"]["ListSkillGroupProjectsRow"];
export type BoardSummary = components["schemas"]["BoardSummary"];
export type ActorsSpan = components["schemas"]["InsertSpanRow"];
export type IntegrationRow = components["schemas"]["IntegrationView"];
export type WorkIssue = IssueRow;
export type WorkDecision = DecisionRow;
export type GitOrg = components["schemas"]["GitOrg"];
export type GitRepo = components["schemas"]["GitRepository"];

export interface LiveToolCall {
  id: string;
  name: string;
  status: "running" | "done" | "error";
  argsRaw: string;
  result?: string;
  errorText?: string;
}

export interface LiveSubagentStep {
  id: string;
  name: string;
  status: "running" | "done" | "error";
  durationMs?: number;
}

export interface LiveSubagentRun {
  id: string;
  role: string;
  prompt: string;
  status: "running" | "done" | "error";
  steps: LiveSubagentStep[];
  reply?: string;
  durationMs?: number;
}

export interface LiveAgentStream {
  messageStart?: number;
  runId: string;
  text: string;
  tools: LiveToolCall[];
  subagents?: LiveSubagentRun[];
  finished?: boolean;
}

export interface TreeNode {
  folders: Record<string, TreeNode>;
  files: { name: string; doc: CoreDoc }[];
}

export interface RepoTreeNode {
  folders: Record<string, RepoTreeNode>;
  files: { name: string; path: string; size: number }[];
}

export interface AvailableSkill {
  id: string;
  name: string;
  desc: string;
}

export function decodeBase64UTF8(raw: string): string {
  const bin = atob(raw);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return new TextDecoder().decode(bytes);
}

export function parseAllowed(raw: string[] | string | undefined): string[] {
  if (!raw) return ["docs", "inbox"];
  if (Array.isArray(raw)) return raw.map(String);
  try {
    const decoded = atob(raw);
    const parsed = JSON.parse(decoded);
    if (Array.isArray(parsed)) return parsed.map(String);
  } catch {
    try {
      const parsed = JSON.parse(raw);
      if (Array.isArray(parsed)) return parsed.map(String);
    } catch {
      return ["docs", "inbox"];
    }
  }
  return ["docs", "inbox"];
}

export function decodeSpanAttrs(raw: string | undefined): Record<string, unknown> {
  if (!raw) return {};
  try {
    return JSON.parse(decodeBase64UTF8(raw));
  } catch {
    try {
      return JSON.parse(raw);
    } catch {
      return {};
    }
  }
}

export function parseToolPayload(raw: string): unknown {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  try {
    return JSON.parse(trimmed);
  } catch {
    return raw;
  }
}

export function stripFrontmatter(md: string): { meta: Record<string, string>; content: string } {
  const m = md.match(/^---\r?\n([\s\S]*?)\r?\n---\r?\n?/);
  if (!m) return { meta: {}, content: md };
  const meta: Record<string, string> = {};
  let key = "";
  for (const line of m[1].split(/\r?\n/)) {
    if (/^\s/.test(line)) {
      if (key && line.trim()) meta[key] = `${meta[key]} ${line.trim()}`.trim();
      continue;
    }
    key = "";
    const idx = line.indexOf(":");
    if (idx <= 0 || line.startsWith("-")) continue;
    const name = line.slice(0, idx).trim().toLowerCase();
    const value = line.slice(idx + 1).trim();
    const block = /^[>|][+-]?$/.test(value);
    meta[name] = block ? "" : value;
    if (block || value) key = name;
  }
  for (const name of Object.keys(meta)) {
    const value = meta[name];
    meta[name] = /^'.*'$/.test(value) ? value.slice(1, -1).replaceAll("''", "'") : value.replace(/^["']|["']$/g, "").replaceAll('\\"', '"');
  }
  return { meta, content: md.slice(m[0].length) };
}

export function buildTree(docs: CoreDoc[]): TreeNode {
  const root: TreeNode = { folders: {}, files: [] };
  for (const d of docs) {
    const parts = d.path.split("/");
    let cur = root;
    for (let i = 0; i < parts.length - 1; i++) {
      const seg = parts[i];
      if (!cur.folders[seg]) cur.folders[seg] = { folders: {}, files: [] };
      cur = cur.folders[seg];
    }
    cur.files.push({ name: parts[parts.length - 1], doc: d });
  }
  return root;
}

export function buildRepoTree(
  entries: { name: string; path: string; type: string; size: number }[],
  filter: string
): RepoTreeNode {
  const root: RepoTreeNode = { folders: {}, files: [] };
  const q = filter.trim().toLowerCase();
  for (const e of entries) {
    if (e.type !== "file") continue;
    if (q && !e.path.toLowerCase().includes(q)) continue;
    const parts = e.path.split("/");
    let cur = root;
    for (let i = 0; i < parts.length - 1; i++) {
      const seg = parts[i];
      if (!cur.folders[seg]) cur.folders[seg] = { folders: {}, files: [] };
      cur = cur.folders[seg];
    }
    cur.files.push({ name: parts[parts.length - 1], path: e.path, size: e.size });
  }
  return root;
}

export interface DiffLine {
  kind: "add" | "del" | "same";
  text: string;
}

const maxDiffCells = 4_000_000;

export function computeDiffLines(prevText: string, curText: string): DiffLine[] {
  const prev = prevText.split("\n");
  const cur = curText.split("\n");
  let start = 0;
  while (start < prev.length && start < cur.length && prev[start] === cur[start]) start++;
  let end = 0;
  while (end < prev.length - start && end < cur.length - start && prev[prev.length - 1 - end] === cur[cur.length - 1 - end]) end++;
  const before = prev.slice(start, prev.length - end);
  const after = cur.slice(start, cur.length - end);
  const same = (text: string): DiffLine => ({ kind: "same", text });
  const changed: DiffLine[] = [];
  if (before.length * after.length > maxDiffCells) {
    changed.push(...before.map((text): DiffLine => ({ kind: "del", text })), ...after.map((text): DiffLine => ({ kind: "add", text })));
  } else {
    const width = after.length + 1;
    const common = new Uint32Array((before.length + 1) * width);
    for (let i = before.length - 1; i >= 0; i--) {
      for (let j = after.length - 1; j >= 0; j--) {
        common[i * width + j] = before[i] === after[j]
          ? common[(i + 1) * width + j + 1] + 1
          : Math.max(common[(i + 1) * width + j], common[i * width + j + 1]);
      }
    }
    let i = 0;
    let j = 0;
    while (i < before.length || j < after.length) {
      if (i < before.length && j < after.length && before[i] === after[j]) {
        changed.push(same(before[i]));
        i++;
        j++;
      } else if (i < before.length && (j === after.length || common[(i + 1) * width + j] >= common[i * width + j + 1])) {
        changed.push({ kind: "del", text: before[i++] });
      } else {
        changed.push({ kind: "add", text: after[j++] });
      }
    }
  }
  return [...prev.slice(0, start).map(same), ...changed, ...prev.slice(prev.length - end).map(same)];
}

export function formatDuration(ms: number | undefined | null): string {
  const n = typeof ms === "number" && Number.isFinite(ms) ? Math.max(0, ms) : 0;
  if (n < 1000) return `${Math.round(n)}ms`;
  if (n < 60_000) return `${(n / 1000).toFixed(1)}s`;
  const mins = Math.floor(n / 60_000);
  const secs = Math.round((n % 60_000) / 1000);
  return `${mins}m ${secs}s`;
}

export function selectedSkillsForAgent(ag: Pick<AgentRow, "allowed_integrations">): string[] {
  return parseAllowed(ag.allowed_integrations)
    .filter((x) => x.toLowerCase().startsWith("skill:"))
    .map((x) => x.slice(6).toLowerCase());
}

export function extractAvailableSkills(docs: CoreDoc[]): AvailableSkill[] {
  const list: AvailableSkill[] = [];
  for (const d of docs) {
    if (!d.path.startsWith("skills/") || !d.path.endsWith("/SKILL.md")) continue;
    const parts = d.path.split("/");
    if (parts.length < 3) continue;
    const dir = parts[parts.length - 2];
    const category = parts.length >= 4 ? parts[1] : "";
    const { meta } = stripFrontmatter(d.body);
    const name = meta.name || dir;
    const desc = meta.description ?? "";
    list.push({ id: dir.toLowerCase(), name: category ? `${category}/${name}` : name, desc });
  }
  return list.sort((a, b) => a.name.localeCompare(b.name));
}
