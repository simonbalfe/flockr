import type { AgentRow, DecisionRow, IssueRow, RunRow, ThreadRow } from "../db/collections";
import { extractAvailableSkills, type BoardSummary, type CoreDoc, type GroupProject, type IntegrationRow } from "./flockr-helpers";

export const isPreview = typeof window !== "undefined" && new URLSearchParams(window.location.search).get("demo") === "1";
const now = new Date().toISOString();
const times = { created_at: now, updated_at: now };
const repo = "github:demo/shop";
const agents: AgentRow[] = ["Avery", "Casey"].map((name, index) => ({
  id: "a" + (index + 1), name, lifecycle: "always_on", webhook_rule: "", sandbox_mode: "lazy",
  role: index ? "Quality reviewer" : "Frontend engineer", provider: "pi", model: index ? "openai-codex/gpt-5.6-sol" : "google-ai-ultra/gemini-4-neon",
  repo_ref: repo, allowed_integrations: [], created_at: now,
}));
const reviewIssues: IssueRow[] = ["Review mobile checkout", "Fix receipt email"].map((title, index) => ({
  id: "i" + (index + 1), key: "SHOP-" + (index + 1), title, project_id: "p1",
  body: index
    ? "Include the total and order number in the email template.\n\n```sql\nSELECT id, total_cents, currency\nFROM orders\nWHERE status = 'paid';\n```"
    : "Check the address form and order summary at phone width.\n\n```ts\nexport function formatTotal(cents: number): string {\n  return `$${(cents / 100).toFixed(2)}`;\n}\n```",
  kind: index ? "bug" : "feature", state: index ? "todo" : "in_progress", priority: index ? "high" : "medium", branch: "main",
  estimate_minutes: index ? 90 : 60, parent_id: null,
  assignee_agent_id: index ? null : "a1", pr_url: "", ...times,
}));
const subIssues: IssueRow[] = ([
  ["Speed up the address lookup", "performance", "critical", 180, "i1"],
  ["Cache postcode results", "tech_debt", "low", 120, "i3"],
  ["Hide card details from logs", "security", "critical", 30, "i1"],
] as const).map(([title, kind, priority, estimate_minutes, parent_id], index) => ({
  id: "i" + (index + 3), key: "SHOP-" + (index + 3), title, project_id: "p1", body: "",
  kind, priority, estimate_minutes, parent_id, state: "todo", branch: "main",
  assignee_agent_id: null, pr_url: "", ...times,
}));
const issues: IssueRow[] = [...reviewIssues, ...subIssues];
const decisions: DecisionRow[] = [{
  id: "d1", issue_id: "i1", run_id: null, status: "open", chosen: "", resolved_at: null, created_at: now,
  title: "Ready to ship the checkout update?", context: "Avery verified the address form and order summary on mobile.",
  options: ["Approve", "Request changes"],
}];
const docs: CoreDoc[] = ["Release.md", "Handbook.md", "skills/frontend/review/SKILL.md"].map(path => ({
  path,
  body: "# " + path.replace(".md", "") + "\n\nCheck mobile checkout and confirm the receipt email before launch.\n\n```bash\nbun run check && go test -race ./internal/api\n```\n\n```ts\nexport async function verifyOrder(orderId: string): Promise<boolean> {\n  const res = await fetch(`/api/orders/${orderId}`);\n  return res.ok;\n}\n```",
  group_id: "review", storage: "postgres", mime_type: "text/markdown", r2_key: "", size_bytes: 240,
  updated_at: now, updated_by: "Avery", version: 1,
}));
const integrations: IntegrationRow[] = [{
  name: "reports", description: "Checkout results", ready: true, enabled: true, kind: "api", builtin: false,
  url: "https://example.invalid", base_url: "https://example.invalid", spec_url: "", spec_format: "",
  auth_json: { type: "none" }, required_secrets: [], missing_secrets: [], origins: [], secret_name: "", updated_at: now,
}];
integrations.push({
  ...integrations[0], name: "receipts", kind: "openapi", description: "Send an order receipt after checkout",
  ready: false, missing_secrets: ["DEMO_RECEIPTS"], required_secrets: ["DEMO_RECEIPTS"],
});
const spans = ["review", "receipt"].flatMap((run, index) => {
  const start = Date.now() - (index + 1) * 300000;
  const base = { agent_id: agents[index].id, run_id: run, trace_id: "trace" + (index + 1), status: "ok",
    harness: "flockr", machine: "demo", session_id: "", model: "", tool_name: "", input_tokens: 0, output_tokens: 0, internal: false };
  return [
    { ...base, span_id: run, parent_span_id: "", name: "agent.turn", kind: "internal", duration_ms: 2300,
      started_at: new Date(start).toISOString(), tokens: 425, attributes: JSON.stringify({ prompt: issues[index].title }) },
    { ...base, span_id: run + "-read", parent_span_id: run, name: "tool.read_file", kind: "client", duration_ms: 650,
      started_at: new Date(start + 140).toISOString(), tokens: 0, attributes: JSON.stringify({ arguments: { path: index ? "receipt.ts" : "checkout.ts" } }) },
    { ...base, span_id: run + "-test", parent_span_id: run, name: "tool.run_tests", kind: "client", duration_ms: 1300,
      started_at: new Date(start + 920).toISOString(), tokens: 0, attributes: JSON.stringify({ output: "Three sample tests passed." }) },
  ];
});
const boards: BoardSummary[] = ["Release", "Checkout"].map((title, index) => ({
  id: "b" + (index + 1), title, issue_key: "SHOP-1", status: "active", coordinator_thread_id: null,
  monitor_wake_at: null, last_post_seq: 1, member_count: 2, working_count: 0, post_count: 1, ...times,
}));
export const previewMembers = boards.flatMap(board => agents.map((agent, index) => ({
  board_id: board.id, roster_name: index ? "reviewer" : "coordinator", agent_id: agent.id,
  thread_id: board.id + "-" + agent.id, role: index ? "worker" : "coordinator", state: "idle",
  last_read_seq: 1, created_at: now,
})));
export const previewPosts = boards.map((board, index) => ({
  board_id: board.id, id: index + 1, seq: 1, sender_name: "coordinator", mentions: ["reviewer"],
  body: "@reviewer Please check the mobile order summary.\n\n```ts\nconst subtotal = items.reduce((sum, item) => sum + item.cents, 0);\nconsole.log({ subtotal, count: items.length });\n```", created_at: now,
}));
const state = { loading: false, error: null as string | null, retry: () => {} };
export const previewData = {
  agents, issues, docs, boards, integrations, decisions,
  projects: [{ id: "p1", key: "SHOP", name: "Demo shop", repo_ref: repo, created_at: now }],
  groups: [{ id: "review", name: "Review", description: "Release checks", created_at: now }],
  groupProjects: [] as GroupProject[],
  secrets: { names: ["DEMO_REPORTS"], count: 1, source: "Preview" },
  gitOrgs: [{ owner: "demo", provider: "github", secret_name: "", base_url: "", created_at: now }],
  repos: [{ owner: "demo", name: "shop", ref: repo, provider: "github", default_branch: "main", clone_url: "", secret_name: "", updated_at: now }],
  spans,
  availableSkills: extractAvailableSkills(docs),
  threads: [] as ThreadRow[],
  runs: [] as RunRow[],
  states: { docs: state, groups: state, projects: state, integrations: state, secrets: state, gitOrgs: state,
    repos: state, spans: state, decisions: state, issues: state, agents: state, boards: state, runs: state, threads: state },
};

const previewProviders = [
  { id: "google-ai-ultra", label: "Google AI Ultra", status: "ready", models: ["gemini-4-neon", "gemini-4-flash"] },
  { id: "openai-codex", label: "ChatGPT plan", status: "ready", models: ["gpt-5.6-sol", "gpt-5.5"] },
  { id: "openrouter", label: "OpenRouter", status: "pending", models: ["auto"] },
  { id: "pi-acp", label: "Pi ACP", status: "ready", models: ["default"] },
  { id: "anthropic", label: "Claude plan", status: "not_ready", models: ["claude-sonnet-5-6", "claude-opus-5-6"] },
  { id: "anthropic-direct", label: "Claude plan (direct)", status: "not_ready", models: ["claude-sonnet-5-6", "claude-opus-5-6"] },
  { id: "github-copilot", label: "GitHub Copilot", status: "invalid", models: ["gpt-5"] },
  { id: "gemini", label: "Gemini", status: "not_ready", models: ["gemini-4-neon"] },
];

const previewPulls = ["Improve the mobile checkout layout", "Add order totals to receipt emails"].map((title, index) => ({
  number: 42 - index, title, state: "open", draft: !!index, author: index ? "casey" : "avery",
  head: index ? "fix/receipt-totals" : "feat/mobile-checkout", base: "main",
  repo: "demo/shop", owner: "demo", repo_name: "shop", comments: index ? 0 : 3,
  updated_at: new Date(Date.now() - (index ? 180 : 12) * 60000).toISOString(),
  html_url: `https://github.com/demo/shop/pull/${42 - index}`,
}));

const previewSnapperTasks = ([
  ["SNP-1", "Online shop", "in_progress", "project", null, "High", null],
  ["SNP-2", "Fix checkout totals on small screens", "in_progress", "task", "s1", "Critical", "Bug"],
  ["SNP-3", "Cache product images", "todo", "task", "s1", "Medium", "Performance"],
  ["SNP-4", "Rotate the payment webhook secret", "backlog", "task", "s1", "High", "Security"],
  ["SNP-5", "Remove the old receipt template", "done", "task", "s1", "Low", "Tech debt"],
] as const).map(([identifier, title, status, kind, parent_id, priority, category], index) => ({
  id: "s" + (index + 1), identifier, title, status, kind, parent_id, priority, category,
  system: "Shop", assignee: index % 2 ? "Casey" : "Avery", due_date: null,
  updated_at: new Date(Date.now() - index * 3600000).toISOString(), url: "https://example.invalid/tasks/" + identifier,
}));

const previewSnapperDecisions = ([
  ["question", "SNP-2", "SNP-2: Fix checkout totals on small screens", "Which phone should the totals be checked on?", "/t/SNP-2"],
  ["request", "SNP-5", "SNP-5: Archive the old receipt template", "Codex asks to archive SNP-5.", "/inbox?open=a1"],
] as const).map(([kind, task, title, context, path]) => ({
  source: "Snapper", id: task, kind, task, title, context, options: [], recommended: null,
  asked_by: "Codex", asked_at: now, url: "https://example.invalid" + path,
}));

const previewRepoFiles: Record<string, string> = {
  "README.md": "# Demo shop\n\nMinimal storefront checkout service.\n\n```bash\nbun run dev\n```\n\n```go\nfunc main() {\n\tlog.Println(\"listening on :8080\")\n}\n```\n",
  "src/checkout.ts": "export interface CartItem {\n  sku: string;\n  quantity: number;\n  unitCents: number;\n}\n\nexport function calculateTotal(items: CartItem[], taxRate = 0.08): number {\n  const subtotal = items.reduce((sum, item) => sum + item.quantity * item.unitCents, 0);\n  return Math.round(subtotal * (1 + taxRate));\n}\n",
  "cmd/server.go": "package main\n\nimport (\n\t\"encoding/json\"\n\t\"net/http\"\n)\n\ntype Health struct {\n\tOK bool `json:\"ok\"`\n}\n\nfunc handleHealth(w http.ResponseWriter, _ *http.Request) {\n\tw.Header().Set(\"Content-Type\", \"application/json\")\n\t_ = json.NewEncoder(w).Encode(Health{OK: true})\n}\n",
  "changes.diff": "--- a/src/checkout.ts\n+++ b/src/checkout.ts\n@@ -5,4 +5,5 @@\n export function calculateTotal(items: CartItem[], taxRate = 0.08): number {\n-  const subtotal = items.reduce((sum, item) => sum + item.unitCents, 0);\n+  const subtotal = items.reduce((sum, item) => sum + item.quantity * item.unitCents, 0);\n   return Math.round(subtotal * (1 + taxRate));\n }\n",
};

export const appFetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  if (!isPreview) return fetch(input, init);
  const request = input instanceof Request ? input : new Request(new URL(input.toString(), window.location.href), init);
  const { pathname, searchParams } = new URL(request.url);
  if (request.method !== "GET") return Response.json({ detail: "Preview only. Nothing was sent." }, { status: 403 });
  if (pathname === "/api/providers") return Response.json(previewProviders.map(({ id, label, status }) => ({ id, label, status })));
  if (pathname === "/api/models") {
    const provider = previewProviders.find(p => p.id === searchParams.get("provider"));
    return Response.json(provider?.models.map(name => ({ id: provider.id + "/" + name, name })) ?? []);
  }
  if (pathname === "/api/v1/snapper/decisions") return Response.json({ configured: true, fetched_at: now, decisions: previewSnapperDecisions });
  if (pathname === "/api/v1/snapper/tasks") {
    const includeDone = searchParams.get("include_done") === "true";
    return Response.json({ configured: true, fetched_at: now, tasks: previewSnapperTasks.filter(t => includeDone || t.status !== "done") });
  }
  if (pathname.startsWith("/api/v1/snapper/tasks/")) {
    const task = previewSnapperTasks.find(t => pathname.endsWith("/" + t.identifier));
    if (!task) return Response.json({ detail: "Task not found" }, { status: 404 });
    return Response.json({
      task, description: "Check the order summary at **phone width** and confirm the totals.",
      pulls: [{ ref: "demo/shop#42", url: previewPulls[0].html_url, title: previewPulls[0].title, state: "open", review: "approved", checks: "passing" }],
      comments: [{ id: "c1", author: "Casey", body: "Totals look right with the sample orders.", created_at: now }],
    });
  }
  if (pathname === "/api/v1/pulls") return Response.json({ pulls: previewPulls });
  if (pathname.startsWith("/api/v1/repos/") && pathname.endsWith("/pulls")) {
    return Response.json({ pulls: previewPulls.filter(p => pathname === `/api/v1/repos/${p.repo}/pulls`) });
  }
  if (pathname.endsWith("/docs/lint")) return Response.json({ summary: { total_skills: 1, healthy: 1, errors: 0, warnings: 0 }, issues: [] });
  if (pathname.endsWith("/docs/revisions")) return Response.json({ revisions: [] });
  if (pathname.endsWith("/spans")) return Response.json({ spans: previewData.spans });
  if (pathname.endsWith("/branches")) return Response.json({ owner: "demo", repo: "shop", branches: ["main"], default_branch: "main" });
  if (pathname.endsWith("/tree")) {
    return Response.json({
      owner: "demo",
      repo: "shop",
      path: "",
      entries: Object.entries(previewRepoFiles).map(([path, content]) => ({
        name: path.split("/").pop() ?? path,
        path,
        size: content.length,
        type: "file",
      })),
    });
  }
  if (pathname.endsWith("/file")) {
    const requested = searchParams.get("path") || "README.md";
    const content = previewRepoFiles[requested] ?? previewRepoFiles["README.md"];
    const path = requested in previewRepoFiles ? requested : "README.md";
    return Response.json({ owner: "demo", repo: "shop", path, size: content.length, content });
  }
  return Response.json({ detail: "Unavailable in preview" }, { status: 404 });
};
