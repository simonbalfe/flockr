#!/usr/bin/env bun
import { createHash } from "node:crypto";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  renameSync,
  statSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";

type JsonValue = string | number | boolean | null | JsonValue[] | { [key: string]: JsonValue };

interface ToolReleaseSummary {
  version: string;
  platform: string;
  sha256: string;
  size_bytes: number;
  published_at: string;
}

interface ToolReleaseDetail extends ToolReleaseSummary {
  is_latest: boolean;
}

interface ToolListEntry {
  name: string;
  summary: string;
  auth_hint: string;
  doc_path: string;
  kind: string;
  latest_releases: ToolReleaseSummary[];
}

interface ToolDetail {
  name: string;
  summary: string;
  auth_hint: string;
  doc_path: string;
  kind: string;
  doc_content?: string;
  releases: ToolReleaseDetail[];
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function asString(v: unknown, fallback = ""): string {
  return typeof v === "string" ? v : fallback;
}

function asNumber(v: unknown, fallback = 0): number {
  return typeof v === "number" && Number.isFinite(v) ? v : fallback;
}

function asBool(v: unknown, fallback = false): boolean {
  return typeof v === "boolean" ? v : fallback;
}

function parseReleaseSummary(raw: unknown): ToolReleaseSummary | null {
  if (!isRecord(raw)) return null;
  const version = asString(raw["version"]);
  const platform = asString(raw["platform"]);
  const sha256 = asString(raw["sha256"]);
  if (!version || !platform || !sha256) return null;
  return {
    version,
    platform,
    sha256,
    size_bytes: asNumber(raw["size_bytes"]),
    published_at: asString(raw["published_at"]),
  };
}

function parseToolListResponse(raw: unknown): ToolListEntry[] {
  if (!isRecord(raw) || !Array.isArray(raw["tools"])) return [];
  const out: ToolListEntry[] = [];
  for (const item of raw["tools"]) {
    if (!isRecord(item)) continue;
    const name = asString(item["name"]);
    if (!name) continue;
    const latestRaw = Array.isArray(item["latest_releases"]) ? item["latest_releases"] : [];
    const latest: ToolReleaseSummary[] = [];
    for (const rel of latestRaw) {
      const parsed = parseReleaseSummary(rel);
      if (parsed) latest.push(parsed);
    }
    out.push({
      name,
      summary: asString(item["summary"]),
      auth_hint: asString(item["auth_hint"]),
      doc_path: asString(item["doc_path"]),
      kind: asString(item["kind"], "binary"),
      latest_releases: latest,
    });
  }
  return out;
}

function parseToolDetailResponse(raw: unknown): ToolDetail {
  if (!isRecord(raw)) fail("invalid tool detail response");
  const name = asString(raw["name"]);
  if (!name) fail("tool detail missing name");
  const relsRaw = Array.isArray(raw["releases"]) ? raw["releases"] : [];
  const releases: ToolReleaseDetail[] = [];
  for (const rel of relsRaw) {
    const base = parseReleaseSummary(rel);
    if (!base || !isRecord(rel)) continue;
    releases.push({
      ...base,
      is_latest: asBool(rel["is_latest"]),
    });
  }
  const docContent = asString(raw["doc_content"]);
  return {
    name,
    summary: asString(raw["summary"]),
    auth_hint: asString(raw["auth_hint"]),
    doc_path: asString(raw["doc_path"]),
    kind: asString(raw["kind"], "binary"),
    doc_content: docContent || undefined,
    releases,
  };
}

function detectPlatform(): string {
  const os = process.platform === "darwin" ? "darwin" : process.platform === "linux" ? "linux" : process.platform;
  const arch = process.arch === "arm64" ? "arm64" : process.arch === "x64" ? "amd64" : process.arch;
  return `${os}-${arch}`;
}

function binDir(): string {
  return process.env["FLOCKR_BIN_DIR"]?.trim() || join(homedir(), ".local", "bin");
}

function localFileSha256(filePath: string): string | null {
  if (!existsSync(filePath)) return null;
  try {
    const data = readFileSync(filePath);
    return createHash("sha256").update(data).digest("hex");
  } catch {
    return null;
  }
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes}B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)}KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)}MB`;
}

function selectReleaseForPlatform(
  releases: ToolReleaseSummary[],
  platform: string,
): ToolReleaseSummary | undefined {
  return releases.find((r) => r.platform === platform) ?? releases.find((r) => r.platform === "any");
}

function printBinHelp(): void {
  process.stdout.write(`flockr bin: manage tools and binaries from the Flockr registry

Usage:
  flockr bin list [--platform <os-arch>]
  flockr bin info <name>
  flockr bin install <name> [--version <ver>] [--platform <os-arch>]
  flockr bin sync [--platform <os-arch>]
  flockr bin publish <name> <version> <file> [--platform <darwin-arm64|linux-amd64|any>] [--kind <binary|script>] [--summary <text>] [--auth-hint <text>] [--doc-path <path>]

Environment:
  FLOCKR_URL              Flockr server URL (default: http://127.0.0.1:8788)
  FLOCKR_BIN_DIR          Install directory (default: ~/.local/bin)
  FLOCKR_RELEASES_TOKEN   Bearer token required for 'flockr bin publish'
`);
}

async function installToolBinary(opts: {
  base: string;
  name: string;
  platform: string;
  version?: string;
  expectedSha?: string;
}): Promise<{ destPath: string; version: string; platform: string; sha256: string; sizeBytes: number }> {
  const q = opts.version ? `?version=${encodeURIComponent(opts.version)}` : "";
  const url = `${opts.base}/api/v1/tools/${encodeURIComponent(opts.name)}/download/${encodeURIComponent(opts.platform)}${q}`;
  const res = await fetch(url);
  if (!res.ok) {
    const detail = (await res.text()).trim();
    fail(`GET ${url} -> ${res.status}: ${detail}`);
  }
  const headerSha = (res.headers.get("x-checksum-sha256") ?? "").trim().toLowerCase();
  if (!headerSha) {
    fail(`server response missing X-Checksum-Sha256 for ${opts.name}`);
  }
  if (opts.expectedSha && headerSha !== opts.expectedSha.toLowerCase()) {
    fail(`checksum header mismatch for ${opts.name}: expected ${opts.expectedSha}, got ${headerSha}`);
  }
  const resolvedVersion = (res.headers.get("x-tool-version") ?? opts.version ?? "latest").trim();
  const resolvedPlatform = (res.headers.get("x-tool-platform") ?? opts.platform).trim();

  const bytes = Buffer.from(await res.arrayBuffer());
  const actualSha = createHash("sha256").update(bytes).digest("hex").toLowerCase();
  if (actualSha !== headerSha) {
    fail(`checksum mismatch for ${opts.name}: expected ${headerSha}, got ${actualSha}`);
  }

  const dir = binDir();
  mkdirSync(dir, { recursive: true });
  const destPath = join(dir, opts.name);
  const tmpPath = join(dir, `.${opts.name}.${process.pid}.tmp`);
  try {
    writeFileSync(tmpPath, bytes);
    chmodSync(tmpPath, 0o755);
    renameSync(tmpPath, destPath);
  } catch (err) {
    try {
      unlinkSync(tmpPath);
    } catch {
    }
    throw err;
  }

  return {
    destPath,
    version: resolvedVersion,
    platform: resolvedPlatform,
    sha256: actualSha,
    sizeBytes: bytes.length,
  };
}

async function handleBinCommand(
  base: string,
  sub: string,
  rest: string[],
  flags: ParsedArgs["flags"],
  asJson: boolean,
): Promise<void> {
  if (sub === "help" || boolFlag(flags, "help")) {
    printBinHelp();
    return;
  }

  if (sub === "list") {
    const platform = strFlag(flags, "platform") ?? detectPlatform();
    const raw = await request(base, "GET", "/api/v1/tools");
    const tools = parseToolListResponse(raw);
    const dir = binDir();
    const rows = tools.map((t) => {
      const rel = selectReleaseForPlatform(t.latest_releases, platform);
      const localSha = localFileSha256(join(dir, t.name));
      let status = "-";
      if (rel) {
        if (!localSha) {
          status = "not installed";
        } else if (localSha === rel.sha256.toLowerCase()) {
          status = "installed";
        } else {
          status = "outdated";
        }
      }
      return {
        name: t.name,
        version: rel?.version ?? "-",
        platform: rel?.platform ?? "-",
        status,
        summary: t.summary,
        tool: t,
      };
    });
    printOutput({ platform, tools: rows.map((r) => ({ ...r.tool, status: r.status })) }, asJson, () =>
      formatTable([
        ["NAME", "VERSION", "PLATFORM", "STATUS", "SUMMARY"],
        ...rows.map((r) => [r.name, r.version, r.platform, r.status, r.summary]),
      ]),
    );
    return;
  }

  if (sub === "info") {
    const name = requireArg(rest[0], "tool name");
    const raw = await request(base, "GET", `/api/v1/tools/${encodeURIComponent(name)}`);
    const detail = parseToolDetailResponse(raw);
    printOutput(detail, asJson, () => {
      const lines: string[] = [`${detail.name} (${detail.kind})`];
      if (detail.summary) lines.push(`summary:   ${detail.summary}`);
      if (detail.auth_hint) lines.push(`auth_hint: ${detail.auth_hint}`);
      if (detail.doc_path) lines.push(`doc_path:  ${detail.doc_path}`);
      lines.push("");
      lines.push(
        formatTable([
          ["VERSION", "PLATFORM", "LATEST", "SIZE", "SHA256", "PUBLISHED"],
          ...detail.releases.map((r) => [
            r.version,
            r.platform,
            r.is_latest ? "yes" : "no",
            formatBytes(r.size_bytes),
            r.sha256.slice(0, 12),
            r.published_at,
          ]),
        ]),
      );
      if (detail.doc_content) {
        lines.push("", "---", detail.doc_content);
      }
      return lines.join("\n");
    });
    return;
  }

  if (sub === "install") {
    const name = requireArg(rest[0], "tool name");
    const platform = strFlag(flags, "platform") ?? detectPlatform();
    const version = strFlag(flags, "version");
    const installed = await installToolBinary({ base, name, platform, version });
    let authHint = "";
    try {
      const infoRaw = await request(base, "GET", `/api/v1/tools/${encodeURIComponent(name)}`);
      authHint = parseToolDetailResponse(infoRaw).auth_hint;
    } catch {
    }
    printOutput({ name, ...installed, auth_hint: authHint || undefined }, asJson, () => {
      const lines = [
        `installed ${name} ${installed.version} (${installed.platform}) -> ${installed.destPath}`,
      ];
      if (authHint) lines.push(`setup: ${authHint}`);
      return lines.join("\n");
    });
    return;
  }

  if (sub === "sync") {
    const platform = strFlag(flags, "platform") ?? detectPlatform();
    const raw = await request(base, "GET", "/api/v1/tools");
    const tools = parseToolListResponse(raw);
    const dir = binDir();
    const results: Array<{
      name: string;
      action: "installed" | "updated" | "up-to-date" | "skipped";
      version?: string;
      platform?: string;
      auth_hint?: string;
    }> = [];

    for (const tool of tools) {
      const rel = selectReleaseForPlatform(tool.latest_releases, platform);
      if (!rel) {
        results.push({ name: tool.name, action: "skipped" });
        continue;
      }
      const localSha = localFileSha256(join(dir, tool.name));
      if (localSha && localSha === rel.sha256.toLowerCase()) {
        results.push({
          name: tool.name,
          action: "up-to-date",
          version: rel.version,
          platform: rel.platform,
        });
        continue;
      }
      const action = localSha ? "updated" : "installed";
      const installed = await installToolBinary({
        base,
        name: tool.name,
        platform: rel.platform,
        version: rel.version,
        expectedSha: rel.sha256,
      });
      results.push({
        name: tool.name,
        action,
        version: installed.version,
        platform: installed.platform,
        auth_hint: tool.auth_hint || undefined,
      });
    }

    printOutput({ platform, results }, asJson, () => {
      const lines: string[] = [];
      for (const r of results) {
        if (r.action === "installed" || r.action === "updated") {
          lines.push(`${r.action} ${r.name} ${r.version ?? ""} (${r.platform ?? ""})`);
          if (r.auth_hint) lines.push(`  setup: ${r.auth_hint}`);
        }
      }
      const changed = results.filter((r) => r.action === "installed" || r.action === "updated").length;
      const upToDate = results.filter((r) => r.action === "up-to-date").length;
      const skipped = results.filter((r) => r.action === "skipped").length;
      lines.push(`sync complete (${platform}): ${changed} changed, ${upToDate} up-to-date, ${skipped} skipped`);
      return lines.join("\n");
    });
    return;
  }

  if (sub === "publish") {
    const name = requireArg(rest[0], "tool name");
    const version = requireArg(rest[1], "version");
    const filePath = requireArg(rest[2], "file path");
    const token = process.env["FLOCKR_RELEASES_TOKEN"]?.trim() ?? "";
    if (!token) {
      fail("FLOCKR_RELEASES_TOKEN is not set (run via: sec run -- flockr bin publish ...)");
    }
    let st;
    try {
      st = statSync(filePath);
    } catch {
      fail(`file not found: ${filePath}`);
    }
    if (!st.isFile()) {
      fail(`not a regular file: ${filePath}`);
    }
    const kind = strFlag(flags, "kind");
    if (kind && kind !== "binary" && kind !== "script") {
      fail(`invalid --kind ${kind} (must be binary or script)`);
    }
    const platform = strFlag(flags, "platform") ?? (kind === "script" ? "any" : detectPlatform());
    const params = new URLSearchParams();
    const summary = strFlag(flags, "summary");
    const authHint = strFlag(flags, "auth-hint");
    const docPath = strFlag(flags, "doc-path");
    if (summary) params.set("summary", summary);
    if (authHint) params.set("auth_hint", authHint);
    if (docPath) params.set("doc_path", docPath);
    if (kind) params.set("kind", kind);
    const qs = params.toString();
    const path = `/api/v1/tools/${encodeURIComponent(name)}/releases/${encodeURIComponent(version)}/${encodeURIComponent(platform)}${qs ? `?${qs}` : ""}`;
    const url = `${base}${path}`;

    const res = await fetch(url, {
      method: "PUT",
      headers: {
        Authorization: `Bearer ${token}`,
        "Content-Type": "application/octet-stream",
      },
      body: Bun.file(filePath),
    });
    const text = await res.text();
    let parsed: unknown = text;
    if (text.length > 0) {
      try {
        parsed = JSON.parse(text);
      } catch {
        parsed = text;
      }
    }
    if (!res.ok) {
      const detail =
        isRecord(parsed) && "error" in parsed
          ? String(parsed["error"])
          : typeof parsed === "string"
            ? parsed
            : JSON.stringify(parsed);
      fail(`PUT ${path} -> ${res.status}: ${detail}`);
    }
    printOutput(parsed, asJson, (d) => {
      const rel = isRecord(d) && isRecord(d["release"]) ? d["release"] : undefined;
      const sha = rel ? asString(rel["sha256"]) : "";
      const size = rel ? asNumber(rel["size_bytes"]) : st.size;
      return `published ${name} ${version} (${platform}) sha256=${sha.slice(0, 12)} size=${formatBytes(size)}`;
    });
    return;
  }

  fail(`unknown bin subcommand: ${sub} (run 'flockr bin --help')`);
}

interface ParsedArgs {
  positionals: string[];
  flags: Record<string, string | boolean | string[]>;
}

function parseArgs(argv: string[]): ParsedArgs {
  const positionals: string[] = [];
  const flags: Record<string, string | boolean | string[]> = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === "--") {
      positionals.push(...argv.slice(i + 1));
      break;
    }
    if (arg.startsWith("--")) {
      const eq = arg.indexOf("=");
      const key = eq === -1 ? arg.slice(2) : arg.slice(2, eq);
      let val: string | boolean = true;
      if (eq !== -1) {
        val = arg.slice(eq + 1);
      } else if (i + 1 < argv.length && !argv[i + 1]!.startsWith("--")) {
        val = argv[++i]!;
      }
      const existing = flags[key];
      if (existing === undefined) {
        flags[key] = val;
      } else if (Array.isArray(existing)) {
        existing.push(String(val));
      } else {
        flags[key] = [String(existing), String(val)];
      }
    } else if (arg === "-h") {
      flags["help"] = true;
    } else {
      positionals.push(arg);
    }
  }
  return { positionals, flags };
}

function strFlag(flags: ParsedArgs["flags"], name: string): string | undefined {
  const val = flags[name];
  if (typeof val === "string") return val;
  if (Array.isArray(val) && val.length > 0) return val[val.length - 1];
  return undefined;
}

function listFlag(flags: ParsedArgs["flags"], name: string): string[] {
  const val = flags[name];
  if (Array.isArray(val)) return val;
  if (typeof val === "string") return [val];
  return [];
}

function boolFlag(flags: ParsedArgs["flags"], name: string): boolean {
  return flags[name] === true || flags[name] === "true";
}

function fail(message: string): never {
  process.stderr.write(`error: ${message}\n`);
  process.exit(1);
}

function requireArg(val: string | undefined, name: string): string {
  if (!val) fail(`missing ${name}`);
  return val;
}

function baseUrl(flags: ParsedArgs["flags"]): string {
  const raw = strFlag(flags, "url") ?? process.env["FLOCKR_URL"] ?? "http://127.0.0.1:8788";
  return raw.replace(/\/+$/, "");
}

async function request(
  base: string,
  method: string,
  path: string,
  body?: unknown,
): Promise<unknown> {
  const url = `${base}${path.startsWith("/") ? path : `/${path}`}`;
  const init: RequestInit = {
    method,
    headers: body !== undefined ? { "Content-Type": "application/json" } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  };
  const res = await fetch(url, init);
  const text = await res.text();
  let parsed: unknown = text;
  if (text.length > 0) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = text;
    }
  }
  if (!res.ok) {
    const problem = (typeof parsed === "object" && parsed !== null ? parsed : {}) as {
      detail?: unknown;
      errors?: Array<{ location?: string; message?: string; value?: unknown }>;
    };
    const reasons = (problem.errors ?? []).map((e) => `${e.location}: ${e.message} (got ${JSON.stringify(e.value)})`);
    const detail = problem.detail
      ? [String(problem.detail), ...reasons].join("; ")
      : typeof parsed === "string"
        ? parsed
        : JSON.stringify(parsed);
    fail(`${method} ${path} -> ${res.status}: ${detail}`);
  }
  return parsed;
}

function stripSchema(data: unknown): unknown {
  if (Array.isArray(data)) return data.map(stripSchema);
  if (typeof data === "object" && data !== null) {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(data)) {
      if (k === "$schema") continue;
      out[k] = stripSchema(v);
    }
    return out;
  }
  return data;
}

function printOutput(data: unknown, asJson: boolean, formatter?: (d: unknown) => string): void {
  const clean = stripSchema(data);
  if (asJson || !formatter) {
    process.stdout.write(`${JSON.stringify(clean, null, 2)}\n`);
    return;
  }
  process.stdout.write(`${formatter(clean)}\n`);
}

function formatTable(rows: string[][]): string {
  if (rows.length === 0) return "(empty)";
  const widths = rows[0]!.map((_, idx) =>
    Math.max(...rows.map((r) => Bun.stringWidth(r[idx] ?? ""))),
  );
  return rows
    .map((row) =>
      row
        .map((cell, idx) => (idx === row.length - 1 ? cell : cell + " ".repeat(widths[idx]! - Bun.stringWidth(cell))))
        .join("  "),
    )
    .join("\n");
}

const ISSUE_COLOURS: Record<"priority" | "type", Record<string, string>> = {
  priority: { critical: "31", high: "38;5;208", medium: "34", low: "90" },
  type: { bug: "38;5;169", feature: "32", tech_debt: "38;5;136", performance: "38;5;98", security: "38;5;37" },
};

function issueTag(group: "priority" | "type", value: string): string {
  const colour = ISSUE_COLOURS[group][value];
  if (!colour || !process.stdout.isTTY || process.env["NO_COLOR"]) return value;
  const dot = group === "priority" ? "\u25cf" : "\u25a0";
  return `\u001b[${colour}m${dot}\u001b[0m ${value}`;
}

function hoursToMinutes(raw: string): number {
  const minutes = Math.round(Number(raw) * 60);
  if (!raw.trim() || !Number.isFinite(minutes) || minutes <= 0) {
    fail(`--estimate must be a number of hours above 0, such as 1.5 (got "${raw}")`);
  }
  return minutes;
}

function formatHours(minutes: number): string {
  return `${Number((minutes / 60).toFixed(2))}h`;
}

function issueFields(flags: ParsedArgs["flags"]): Record<string, unknown> {
  for (const name of ["priority", "type", "kind", "estimate", "parent"]) {
    if (flags[name] === true) fail(`--${name} needs a value`);
  }
  const fields: Record<string, unknown> = {};
  const priority = strFlag(flags, "priority");
  if (priority !== undefined) fields.priority = priority;
  const kind = strFlag(flags, "type") ?? strFlag(flags, "kind");
  if (kind !== undefined) fields.kind = kind;
  const estimate = strFlag(flags, "estimate");
  if (estimate !== undefined) fields.estimate_minutes = estimate === "none" ? null : hoursToMinutes(estimate);
  const parent = strFlag(flags, "parent");
  if (parent !== undefined) fields.parent = parent === "none" ? null : parent;
  return fields;
}

function issueKeyCell(issue: Record<string, unknown>, depth: number): string {
  const orphan = depth === 0 && issue.parent_key ? ` (under ${String(issue.parent_key)})` : "";
  return `${"  ".repeat(depth)}${String(issue.key ?? "")}${orphan}`;
}

function issueTree(items: Array<Record<string, unknown>>): Array<{ issue: Record<string, unknown>; depth: number }> {
  const listed = new Set(items.map((i) => String(i.id)));
  const children = new Map<string, Array<Record<string, unknown>>>();
  for (const issue of items) {
    const parent = listed.has(String(issue.parent_id)) ? String(issue.parent_id) : "";
    children.set(parent, [...(children.get(parent) ?? []), issue]);
  }
  const walk = (parent: string, depth: number): Array<{ issue: Record<string, unknown>; depth: number }> =>
    (children.get(parent) ?? []).flatMap((issue) => [{ issue, depth }, ...walk(String(issue.id), depth + 1)]);
  return walk("", 0);
}

function issueEstimate(issue: Record<string, unknown>): string {
  const own = Number(issue.estimate_minutes ?? 0);
  const total = Number(issue.total_estimate_minutes ?? 0);
  if (total > own) return `${own ? formatHours(own) : "0h"} own, ${formatHours(total)} total`;
  return own ? formatHours(own) : "";
}

function printHelp(): void {
  process.stdout.write(`flockr: CLI for Flockr (default: http://127.0.0.1:8788)

Usage:
  flockr projects [list]
  flockr projects create --key <KEY> --name <NAME> [--repo <owner/repo>]
  flockr issues [list] [--project <id|key>] [--state <state>] [--priority <P>] [--type <T>] [--parent <id|key|none>] [--limit <N>]
  flockr issues create --project <id|key> --key <KEY> --title <TITLE> [--body <TEXT>] [--type <T>] [--priority <P>] [--estimate <hours>] [--parent <id|key>] [--branch <BRANCH>]
  flockr issues update <id|key> [--priority <P>] [--type <T>] [--estimate <hours|none>] [--parent <id|key|none>] [--state <state>] [--pr-url <URL>]
      priority: critical|high|medium|low   type: bug|feature|tech_debt|performance|security
  flockr issues state <id|key> <state> [--pr-url <URL>]
  flockr issues done <id|key> [--pr-url <URL>]
  flockr issues comments <issue-id>
  flockr issues comment <issue-id> <body...> [--author <NAME>]
  flockr decisions [list]
  flockr decisions show <D-number|uuid>
  flockr decisions resolve <D-number|uuid> <chosen>
  flockr agents [list]
  flockr agents create --name <NAME> [--repo <provider:owner/repo>] [--role <ROLE>] [--model <MODEL>] [--provider <PROVIDER>] [--sandbox lazy|always_on|none] [--lifecycle ephemeral|always_on]
  flockr agents messages <agent-id>
  flockr agents send <agent-id> <message...>
  flockr agents diff <agent-id>
  flockr agents delete <agent-id|name>
  flockr orgs [list]
  flockr orgs add <owner> [--provider github|artifacts|git] [--base-url <url>] [--secret <name>]
  flockr orgs sync <owner>
  flockr repos [list] [--owner <OWNER>]
  flockr repos add <clone_url> [--provider github|artifacts|git] [--owner <owner>] [--name <name>] [--secret <name>] [--branch main]
  flockr docs [list] [--group <group-id>]
  flockr skills [list]
  flockr skills fork|hide|mark <name>
  flockr skills status|check
  flockr skills push <name> [--category <category>] [-m <message>]
  flockr bin [list|info|install|sync|publish]
  flockr secrets [status|sync]
  flockr spans [--agent <id>] [--trace <id>] [--harness <name>] [--machine <name>]
  flockr api <METHOD> <path> [--data '<json>']

Global flags:
  --url <base-url>   Override FLOCKR_URL
  --json             Print raw JSON output
`);
}

async function resolveProjectId(base: string, projectArg: string): Promise<string> {
  const data = (await request(base, "GET", "/api/v1/projects")) as {
    projects?: Array<{ id: string; key: string; name: string }>;
  };
  const projects = data.projects ?? [];
  const exact = projects.find(
    (p) =>
      p.id === projectArg ||
      p.key.toLowerCase() === projectArg.toLowerCase() ||
      p.name.toLowerCase() === projectArg.toLowerCase(),
  );
  return exact ? exact.id : projectArg;
}

async function resolveAgentId(base: string, agentArg: string): Promise<string> {
  const data = (await request(base, "GET", "/api/v1/agents")) as {
    agents?: Array<{ id: string; name: string }>;
  };
  const agents = data.agents ?? [];
  const exact = agents.find(
    (a) => a.id === agentArg || a.name.toLowerCase() === agentArg.toLowerCase(),
  );
  return exact ? exact.id : agentArg;
}

async function main(): Promise<void> {
  const { positionals, flags } = parseArgs(process.argv.slice(2));
  if (positionals.length === 0) {
    printHelp();
    return;
  }
  if (boolFlag(flags, "help")) {
    if (positionals[0] === "bin") {
      printBinHelp();
      return;
    }
    printHelp();
    return;
  }

  const base = baseUrl(flags);
  const asJson = boolFlag(flags, "json");
  const [group, sub = "list", ...rest] = positionals;

  switch (group) {
    case "projects": {
      if (sub === "list") {
        const res = await request(base, "GET", "/api/v1/projects");
        printOutput(res, asJson, (d) => {
          const items = ((d as { projects?: Array<Record<string, string>> }).projects) ?? [];
          return formatTable([
            ["KEY", "NAME", "REPO", "ID"],
            ...items.map((p) => [p.key ?? "", p.name ?? "", p.repo_ref ?? "", p.id ?? ""]),
          ]);
        });
        return;
      }
      if (sub === "create") {
        const key = requireArg(strFlag(flags, "key"), "--key");
        const name = requireArg(strFlag(flags, "name"), "--name");
        const repoRef = strFlag(flags, "repo") ?? "";
        const res = await request(base, "POST", "/api/v1/projects", {
          key,
          name,
          repo_ref: repoRef,
        });
        printOutput(res, asJson);
        return;
      }
      fail(`unknown projects subcommand: ${sub}`);
    }

    case "issues": {
      if (sub === "list") {
        const query = new URLSearchParams();
        const { priority, kind, parent } = issueFields(flags) as Record<string, string | null | undefined>;
        if (priority) query.set("priority", priority);
        if (kind) query.set("kind", kind);
        if (parent !== undefined) query.set("parent", parent ?? "none");
        const proj = strFlag(flags, "project");
        if (proj) query.set("project", await resolveProjectId(base, proj));
        const state = strFlag(flags, "state") ?? strFlag(flags, "status");
        if (state) query.set("state", state.toLowerCase());
        const limit = strFlag(flags, "limit");
        if (limit) query.set("limit", limit);
        const res = (await request(base, "GET", `/api/v1/issues${query.size ? `?${query}` : ""}`)) as {
          issues?: Array<Record<string, unknown>>;
          truncated?: boolean;
        };
        const items = res.issues ?? [];
        if (res.truncated) {
          process.stderr.write(`warning: result truncated, showing only the ${items.length} most recently updated matching issues. Narrow the filters or raise --limit (max 10000).\n`);
        }
        printOutput({ issues: items, truncated: res.truncated ?? false }, asJson, () =>
          formatTable([
            ["KEY", "STATE", "PRIORITY", "TYPE", "ESTIMATE", "TITLE", "ID"],
            ...issueTree(items).map(({ issue: i, depth }) => [
              issueKeyCell(i, depth),
              String(i.state ?? ""),
              issueTag("priority", String(i.priority ?? "")),
              issueTag("type", String(i.kind ?? "")),
              issueEstimate(i),
              String(i.title ?? ""),
              String(i.id ?? ""),
            ]),
          ]),
        );
        return;
      }
      if (sub === "create") {
        const proj = requireArg(strFlag(flags, "project"), "--project");
        const projectId = await resolveProjectId(base, proj);
        const key = requireArg(strFlag(flags, "key"), "--key");
        const title = requireArg(strFlag(flags, "title"), "--title");
        const payload: Record<string, unknown> = {
          project_id: projectId,
          key,
          title,
          body: strFlag(flags, "body") ?? "",
          branch: strFlag(flags, "branch") ?? "",
          ...Object.fromEntries(Object.entries(issueFields(flags)).filter(([, value]) => value !== null)),
        };
        const res = await request(base, "POST", "/api/v1/issues", payload);
        printOutput(res, asJson);
        return;
      }
      if (sub === "update") {
        const id = requireArg(rest[0], "id-or-key");
        const payload = issueFields(flags);
        const state = strFlag(flags, "state");
        if (state) payload.state = state;
        const prUrl = strFlag(flags, "pr-url");
        if (prUrl) payload.pr_url = prUrl;
        const res = await request(base, "PATCH", `/api/v1/issues/${encodeURIComponent(id)}`, payload);
        printOutput(res, asJson);
        return;
      }
      if (sub === "state" || sub === "done") {
        const id = requireArg(rest[0], "id-or-key");
        const state = sub === "done" ? "done" : requireArg(rest[1], "state");
        const payload: Record<string, unknown> = { state };
        const prUrl = strFlag(flags, "pr-url");
        if (prUrl) payload.pr_url = prUrl;
        const res = await request(base, "PATCH", `/api/v1/issues/${encodeURIComponent(id)}`, payload);
        printOutput(res, asJson);
        return;
      }
      if (sub === "comments") {
        const id = requireArg(rest[0], "issue-id");
        const res = await request(base, "GET", `/api/v1/issues/${encodeURIComponent(id)}/comments`);
        printOutput(res, asJson, (d) => {
          const items = ((d as { comments?: Array<Record<string, string>> }).comments) ?? [];
          if (items.length === 0) return "(no comments)";
          return items
            .map((c) => `[${c.created_at ?? ""}] ${c.author ?? "unknown"}: ${c.body ?? ""}`)
            .join("\n");
        });
        return;
      }
      if (sub === "comment") {
        const id = requireArg(rest[0], "issue-id");
        const body = requireArg(rest.slice(1).join(" ").trim() || undefined, "comment body");
        const author = strFlag(flags, "author") ?? "simon";
        const mentions = listFlag(flags, "mention");
        const res = await request(base, "POST", `/api/v1/issues/${encodeURIComponent(id)}/comments`, {
          author,
          body,
          mentions,
        });
        printOutput(res, asJson);
        return;
      }
      fail(`unknown issues subcommand: ${sub}`);
    }

    case "decisions": {
      if (sub === "list") {
        const res = await request(base, "GET", "/api/v1/decisions");
        printOutput(res, asJson, (d) => {
          const items = ((d as { decisions?: Array<Record<string, unknown>> }).decisions) ?? [];
          return formatTable([
            ["ID", "STATUS", "TITLE", "CHOSEN"],
            ...items.map((x) => [
              String(x.key ?? x.id ?? ""),
              String(x.status ?? ""),
              String(x.title ?? ""),
              String(x.chosen ?? ""),
            ]),
          ]);
        });
        return;
      }
      if (sub === "show") {
        const id = requireArg(rest[0], "D-number|uuid");
        const res = await request(base, "GET", `/api/v1/decisions/${encodeURIComponent(id)}`);
        printOutput(res, asJson, (d) => {
          const rec = (d ?? {}) as Record<string, unknown>;
          const lines: string[] = [];
          const key = String(rec.key ?? rec.id ?? "");
          lines.push([key, String(rec.title ?? "")].filter(Boolean).join("  "));
          const status = String(rec.status ?? "");
          const chosen = typeof rec.chosen === "string" && rec.chosen.trim() ? rec.chosen.trim() : "";
          if (status || chosen) {
            lines.push([status ? `Status: ${status}` : "", chosen ? `Chosen: ${chosen}` : ""].filter(Boolean).join("  "));
          }
          if (rec.id) lines.push(`UUID: ${String(rec.id)}`);
          const brief =
            typeof rec.brief === "object" && rec.brief !== null && !Array.isArray(rec.brief)
              ? (rec.brief as Record<string, unknown>)
              : null;
          const summary = typeof brief?.summary === "string" ? brief.summary.trim() : "";
          const externalWrite = typeof brief?.external_write === "string" ? brief.external_write.trim() : "";
          const risks = typeof brief?.risks === "string" ? brief.risks.trim() : "";
          const undo = typeof brief?.undo === "string" ? brief.undo.trim() : "";
          const briefOptions = Array.isArray(brief?.options)
            ? brief.options.filter(
                (entry): entry is Record<string, unknown> =>
                  typeof entry === "object" && entry !== null && !Array.isArray(entry) && typeof (entry as Record<string, unknown>).label === "string",
              )
            : [];
          const hasBrief = Boolean(summary || externalWrite || risks || undo || briefOptions.length);
          if (hasBrief) {
            if (summary) lines.push(`In short: ${summary}`);
            const externalWriteText = !externalWrite
              ? "Not stated"
              : externalWrite.toLowerCase() === "none"
                ? "No"
                : `Yes: ${externalWrite}`;
            lines.push(`Changes something outside: ${externalWriteText}`);
            if (briefOptions.length) {
              lines.push("Options:");
              briefOptions.forEach((opt, idx) => {
                const label = String(opt.label ?? "").trim();
                const tags: string[] = [];
                if (opt.recommended === true) tags.push("[Recommended]");
                if (opt.destructive === true) tags.push("[Cannot undo]");
                lines.push(`  ${idx + 1}. ${label}${tags.length ? ` ${tags.join(" ")}` : ""}`);
                const does = typeof opt.does === "string" ? opt.does.trim() : "";
                const follows = typeof opt.follows === "string" ? opt.follows.trim() : "";
                if (does) lines.push(`     What it does: ${does}`);
                if (follows) lines.push(`     What follows: ${follows}`);
              });
            }
            if (risks) lines.push(`What could go wrong: ${risks}`);
            if (undo) lines.push(`How to undo it: ${undo}`);
          } else if (Array.isArray(rec.options) && rec.options.length) {
            lines.push("Options:");
            rec.options.forEach((opt, idx) => {
              lines.push(`  ${idx + 1}. ${String(opt)}`);
            });
          }
          const context = typeof rec.context === "string" ? rec.context.trim() : "";
          if (context) {
            lines.push("");
            lines.push("More detail:");
            lines.push(context);
          }
          const diagram = typeof rec.diagram === "string" ? rec.diagram.trim() : "";
          if (diagram) {
            lines.push("");
            lines.push(`Diagram: present (${Buffer.byteLength(diagram, "utf8")} bytes)`);
          }
          return lines.join("\n");
        });
        return;
      }
      if (sub === "resolve") {
        const id = requireArg(rest[0], "D-number|uuid");
        const chosen = requireArg(rest.slice(1).join(" ").trim() || undefined, "chosen option");
        const res = await request(
          base,
          "POST",
          `/api/v1/decisions/${encodeURIComponent(id)}/resolve`,
          { chosen },
        );
        printOutput(res, asJson, (d) => {
          const rec = (d ?? {}) as Record<string, unknown>;
          const key = String(rec.key ?? rec.id ?? id);
          const resolvedChosen = String(rec.chosen ?? chosen);
          return `${key} resolved: ${resolvedChosen}`;
        });
        return;
      }
      fail(`unknown decisions subcommand: ${sub}`);
    }

    case "agents": {
      if (sub === "list") {
        const res = await request(base, "GET", "/api/v1/agents");
        printOutput(res, asJson, (d) => {
          const items = ((d as { agents?: Array<Record<string, string>> }).agents) ?? [];
          return formatTable([
            ["NAME", "ROLE", "MODEL", "REPO", "ID"],
            ...items.map((a) => [
              a.name ?? "",
              a.role ?? "",
              a.model ?? "",
              a.repo_ref ?? "",
              a.id ?? "",
            ]),
          ]);
        });
        return;
      }
      if (sub === "create") {
        const name = requireArg(strFlag(flags, "name"), "--name");
        const payload: Record<string, unknown> = { name };
        const repo = strFlag(flags, "repo");
        if (repo) payload.repo_ref = repo;
        const role = strFlag(flags, "role");
        if (role) payload.role = role;
        const model = strFlag(flags, "model");
        if (model) payload.model = model;
        const provider = strFlag(flags, "provider");
        if (provider) payload.provider = provider;
        const sandbox = strFlag(flags, "sandbox");
        if (sandbox) payload.sandbox_mode = sandbox;
        const rawLifecycle = strFlag(flags, "lifecycle");
        if (rawLifecycle) {
          payload.lifecycle = rawLifecycle === "ephemeral" ? "spawn_per_key" : rawLifecycle;
        }
        const res = await request(base, "POST", "/api/v1/agents", payload);
        printOutput(res, asJson, (d) => {
          const obj = d as { id?: string; name?: string; model?: string; repo_ref?: string };
          return `created agent ${obj.name ?? name} (${obj.id ?? ""}) model=${obj.model ?? ""} repo=${obj.repo_ref ?? ""}`;
        });
        return;
      }
      if (sub === "messages") {
        const id = requireArg(rest[0], "agent-id");
        const res = await request(base, "GET", `/api/v1/agents/${encodeURIComponent(id)}/messages`);
        printOutput(res, asJson, (d) => {
          const items = ((d as { messages?: Array<Record<string, string>> }).messages) ?? [];
          if (items.length === 0) return "(no messages)";
          return items
            .map((m) => `[${m.role ?? ""}] ${m.content ?? ""}`)
            .join("\n---\n");
        });
        return;
      }
      if (sub === "send") {
        const id = requireArg(rest[0], "agent-id");
        const content = requireArg(rest.slice(1).join(" ").trim() || undefined, "message");
        const res = await request(
          base,
          "POST",
          `/api/v1/agents/${encodeURIComponent(id)}/messages`,
          { content },
        );
        printOutput(res, asJson);
        return;
      }
      if (sub === "diff") {
        const id = requireArg(rest[0], "agent-id");
        const res = await request(base, "GET", `/api/v1/agents/${encodeURIComponent(id)}/diff`);
        printOutput(res, asJson, (d) => {
          const obj = d as { branch?: string; status?: string; diff?: string };
          return `branch: ${obj.branch ?? ""}\nstatus: ${obj.status ?? ""}\n\n${obj.diff ?? ""}`;
        });
        return;
      }
      if (sub === "delete") {
        const raw = requireArg(rest[0], "agent-id");
        const id = await resolveAgentId(base, raw);
        const res = await request(base, "DELETE", `/api/v1/agents/${encodeURIComponent(id)}`);
        printOutput(res, asJson, (d) => {
          const obj = d as { id?: string; name?: string };
          return `deleted agent ${obj.name ?? ""} (${obj.id ?? id})`;
        });
        return;
      }
      fail(`unknown agents subcommand: ${sub}`);
    }

    case "orgs": {
      if (sub === "list") {
        const res = await request(base, "GET", "/api/v1/git/orgs");
        printOutput(res, asJson, (d) => {
          const items = ((d as { orgs?: Array<Record<string, string>> }).orgs) ?? [];
          return formatTable([
            ["OWNER", "PROVIDER", "SECRET", "BASE_URL"],
            ...items.map((o) => [
              o.owner ?? "",
              o.provider ?? "",
              o.secret_name ?? "",
              o.base_url ?? "",
            ]),
          ]);
        });
        return;
      }
      if (sub === "add") {
        const owner = requireArg(rest[0], "owner");
        const provider = strFlag(flags, "provider") ?? "github";
        const secretName = strFlag(flags, "secret") ?? (provider === "github" ? "GH_TOKEN" : "");
        const baseURL = strFlag(flags, "base-url") ?? "";
        const res = await request(base, "POST", "/api/v1/git/orgs", {
          owner,
          provider,
          secret_name: secretName,
          base_url: baseURL,
        });
        printOutput(res, asJson);
        return;
      }
      if (sub === "sync") {
        const owner = requireArg(rest[0], "owner");
        const res = await request(
          base,
          "POST",
          `/api/v1/git/orgs/${encodeURIComponent(owner)}/sync`,
        );
        printOutput(res, asJson, (d) => {
          const obj = d as { owner?: string; synced?: number };
          return `synced ${obj.synced ?? 0} repos for ${obj.owner ?? owner}`;
        });
        return;
      }
      fail(`unknown orgs subcommand: ${sub}`);
    }

    case "repos": {
      if (sub === "list") {
        const res = (await request(base, "GET", "/api/v1/repos")) as {
          repositories?: Array<Record<string, string>>;
        };
        let items = res.repositories ?? [];
        const owner = strFlag(flags, "owner");
        if (owner) {
          items = items.filter((r) => (r.owner ?? "").toLowerCase() === owner.toLowerCase());
        }
        printOutput({ repositories: items }, asJson, () =>
          formatTable([
            ["OWNER", "REPO", "BRANCH", "PROVIDER"],
            ...items.map((r) => [
              r.owner ?? "",
              r.name ?? "",
              r.default_branch ?? "",
              r.provider ?? "",
            ]),
          ]),
        );
        return;
      }
      if (sub === "add") {
        const cloneURL = requireArg(rest[0], "clone_url");
        const payload: Record<string, unknown> = {
          clone_url: cloneURL,
          default_branch: strFlag(flags, "branch") ?? "main",
          secret_name: strFlag(flags, "secret") ?? "",
        };
        const provider = strFlag(flags, "provider");
        if (provider) payload.provider = provider;
        const owner = strFlag(flags, "owner");
        if (owner) payload.owner = owner;
        const name = strFlag(flags, "name");
        if (name) payload.name = name;
        const res = await request(base, "POST", "/api/v1/repos", payload);
        printOutput(res, asJson);
        return;
      }
      fail(`unknown repos subcommand: ${sub}`);
    }

    case "docs": {
      const groupId = strFlag(flags, "group");
      const query = groupId ? `?group_id=${encodeURIComponent(groupId)}` : "";
      const res = await request(base, "GET", `/api/v1/docs${query}`);
      printOutput(res, asJson);
      return;
    }

    case "skills": {
      if (["fork", "status", "check", "push", "mark", "hide"].includes(sub)) {
        const tool = Bun.which("flockr-skills");
        if (!tool) {
          fail("flockr-skills is not installed. In the Flockr checkout run: go build -o ~/.local/bin/flockr-skills ./cmd/flockr");
        }
        const argv = process.argv.slice(2);
        const run = Bun.spawnSync([tool, ...argv.slice(argv.indexOf("skills"))], {
          stdio: ["inherit", "inherit", "inherit"],
          env: { ...process.env, FLOCKR_URL: base },
        });
        process.exit(run.exitCode);
      }
      const res = await request(base, "GET", "/api/v1/skill-groups");
      printOutput(res, asJson);
      return;
    }

    case "bin": {
      await handleBinCommand(base, sub, rest, flags, asJson);
      return;
    }

    case "secrets": {
      if (sub === "sync") {
        const res = await request(base, "POST", "/api/v1/secrets/sync");
        printOutput(res, asJson);
        return;
      }
      const res = await request(base, "GET", "/api/v1/secrets");
      printOutput(res, asJson);
      return;
    }

    case "spans": {
      const params = new URLSearchParams();
      const agentId = strFlag(flags, "agent");
      const traceId = strFlag(flags, "trace");
      if (agentId) params.set("agent_id", agentId);
      if (traceId) params.set("trace_id", traceId);
      for (const name of ["harness", "machine"]) {
        const value = strFlag(flags, name);
        if (value) params.set(name, value);
      }
      const q = params.toString();
      const res = await request(base, "GET", `/api/v1/spans${q ? `?${q}` : ""}`);
      printOutput(res, asJson);
      return;
    }

    case "api": {
      const method = requireArg(sub, "HTTP method").toUpperCase();
      const path = requireArg(rest[0], "API path");
      const rawData = strFlag(flags, "data");
      let body: JsonValue | undefined;
      if (rawData !== undefined) {
        try {
          body = JSON.parse(rawData) as JsonValue;
        } catch (err) {
          fail(`invalid JSON in --data: ${String(err)}`);
        }
      }
      const res = await request(base, method, path, body);
      printOutput(res, true);
      return;
    }

    default:
      fail(`unknown command: ${group} (run 'flockr --help')`);
  }
}

main().catch((err) => {
  fail(err instanceof Error ? err.message : String(err));
});
