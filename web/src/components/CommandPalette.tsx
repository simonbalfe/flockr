import { demoMode } from "../features/issues/useWorkDemo";
import { Dialog } from "./Dialog";
import { navigation } from "./Sidebar";
import { useEffect, useMemo, useState } from "react";
import { Bot, MessageSquare, Plug, Search } from "lucide-react";
import type {
  AgentRow,
  BoardSummary,
  CoreDoc,
  IntegrationRow,
  ScreenId,
} from "../lib/flockr-helpers";

export interface CommandPaletteProps {
  open: boolean;
  onClose: () => void;
  agents: AgentRow[];
  boards: BoardSummary[];
  integrations: IntegrationRow[];
  docs: CoreDoc[];
  onNavigate: (screen: ScreenId) => void;
  onSelectAgent: (agentId: string) => void;
  onSelectBoard: (boardId: string) => void;
  onSelectDoc: (path: string) => void;
}



export function CommandPalette({
  open,
  onClose,
  agents,
  boards,
  integrations,
  docs,
  onNavigate,
  onSelectAgent,
  onSelectBoard,
  onSelectDoc,
}: CommandPaletteProps) {
  const [cmdQuery, setCmdQuery] = useState("");

  useEffect(() => {
    if (open) {
      setCmdQuery("");
    }
  }, [open]);

  const { matchedAgents, matchedBoards, matchedNav, matchedInts, matchedDocs, hasAny } = useMemo(() => {
    const q = cmdQuery.trim().toLowerCase();
    const matchedAgents = agents
      .filter((a) => !q || a.name.toLowerCase().includes(q) || (a.role || "").toLowerCase().includes(q))
      .slice(0, 8);
    const matchedBoards = boards
      .filter((b) => !q || b.title.toLowerCase().includes(q) || (b.issue_key || "").toLowerCase().includes(q))
      .slice(0, 8);
    const matchedNav = navigation.filter((n) => (demoMode || n.id !== "work") && (!q || n.label.toLowerCase().includes(q)));
    const matchedInts = integrations
      .filter((it) => !q || it.name.toLowerCase().includes(q) || (it.description || "").toLowerCase().includes(q))
      .slice(0, 8);
    const matchedDocs = docs.filter((d) => !q || d.path.toLowerCase().includes(q)).slice(0, 12);
    const hasAny =
      matchedAgents.length > 0 ||
      matchedBoards.length > 0 ||
      matchedNav.length > 0 ||
      matchedInts.length > 0 ||
      matchedDocs.length > 0;
    return { matchedAgents, matchedBoards, matchedNav, matchedInts, matchedDocs, hasAny };
  }, [cmdQuery, agents, boards, integrations, docs]);

  if (!open) return null;

  return (
    <Dialog title="Jump to" onClose={onClose}>
        <div className="flex items-center gap-2 border-b border-zinc-200 px-3 py-2.5">
          <Search className="h-4 w-4 text-zinc-400" />
          <input
            aria-label="Search workspace"
            value={cmdQuery}
            onChange={(e) => setCmdQuery(e.target.value)}
            placeholder="Jump to any agent, board, screen, integration, or doc..."
            className="min-w-0 flex-1 text-sm focus:outline-none"
          />
          <kbd className="rounded border border-zinc-200 bg-zinc-50 px-1.5 py-0.5 font-mono text-[11px] text-zinc-500">
            ESC
          </kbd>
        </div>
        <div className="max-h-[55dvh] overflow-y-auto p-1.5">
          {!hasAny ? (
            <div className="px-3 py-6 text-center text-xs text-zinc-500">No matching results.</div>
          ) : (
            <>
              {matchedAgents.length > 0 && (
                <div className="mb-1">
                  <div className="px-2.5 pb-1 pt-1.5 text-[11px] font-semibold uppercase tracking-wider text-zinc-500">
                    Agents
                  </div>
                  {matchedAgents.map((a) => (
                    <button
                      key={a.id}
                      type="button"
                      onClick={() => {
                        onSelectAgent(a.id);
                        onClose();
                      }}
                      className="flex w-full items-center justify-between gap-2 rounded px-2.5 py-1.5 text-left text-xs hover:bg-zinc-100"
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        <Bot className="h-3.5 w-3.5 shrink-0 text-zinc-400" />
                        <span className="truncate font-mono font-semibold text-zinc-900">{a.name}</span>
                      </span>
                      <span className="shrink-0 font-mono text-[11px] text-zinc-500">Chat</span>
                    </button>
                  ))}
                </div>
              )}
              {matchedBoards.length > 0 && (
                <div className="mb-1">
                  <div className="px-2.5 pb-1 pt-1.5 text-[11px] font-semibold uppercase tracking-wider text-zinc-500">
                    Boards
                  </div>
                  {matchedBoards.map((b) => (
                    <button
                      key={b.id}
                      type="button"
                      onClick={() => {
                        onSelectBoard(b.id);
                        onClose();
                      }}
                      className="flex w-full items-center justify-between gap-2 rounded px-2.5 py-1.5 text-left text-xs hover:bg-zinc-100"
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        <MessageSquare className="h-3.5 w-3.5 shrink-0 text-zinc-400" />
                        <span className="truncate font-mono font-semibold text-zinc-900">#{b.title}</span>
                      </span>
                      <span className="shrink-0 font-mono text-[11px] text-zinc-500">{b.post_count} posts</span>
                    </button>
                  ))}
                </div>
              )}
              {matchedNav.length > 0 && (
                <div className="mb-1">
                  <div className="px-2.5 pb-1 pt-1.5 text-[11px] font-semibold uppercase tracking-wider text-zinc-500">
                    Navigation
                  </div>
                  {matchedNav.map((n) => (
                    <button
                      key={n.id}
                      type="button"
                      onClick={() => {
                        onNavigate(n.id);
                        onClose();
                      }}
                      className="flex w-full items-center justify-between gap-2 rounded px-2.5 py-1.5 text-left text-xs hover:bg-zinc-100"
                    >
                      <span className="font-medium text-zinc-900">{n.label}</span>
                      <span className="font-mono text-[11px] text-zinc-400">Screen</span>
                    </button>
                  ))}
                </div>
              )}
              {matchedInts.length > 0 && (
                <div className="mb-1">
                  <div className="px-2.5 pb-1 pt-1.5 text-[11px] font-semibold uppercase tracking-wider text-zinc-500">
                    Integrations
                  </div>
                  {matchedInts.map((it) => (
                    <button
                      key={it.name}
                      type="button"
                      onClick={() => {
                        onNavigate("integrations");
                        onClose();
                      }}
                      className="flex w-full items-center justify-between gap-2 rounded px-2.5 py-1.5 text-left text-xs hover:bg-zinc-100"
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        <Plug className="h-3.5 w-3.5 shrink-0 text-zinc-400" />
                        <span className="truncate font-mono font-semibold text-zinc-900">{it.name}.*</span>
                      </span>
                      <span className="shrink-0 rounded border border-zinc-200 bg-zinc-50 px-1.5 py-0.5 font-mono text-[11px] text-zinc-500">
                        {it.kind}
                      </span>
                    </button>
                  ))}
                </div>
              )}
              {matchedDocs.length > 0 && (
                <div className="mb-1">
                  <div className="px-2.5 pb-1 pt-1.5 text-[11px] font-semibold uppercase tracking-wider text-zinc-500">
                    Docs &amp; Skills
                  </div>
                  {matchedDocs.map((d) => (
                    <button
                      key={d.path}
                      type="button"
                      onClick={() => {
                        onSelectDoc(d.path);
                        onClose();
                      }}
                      className="flex w-full items-center justify-between gap-2 rounded px-2.5 py-1.5 text-left text-xs hover:bg-zinc-100"
                    >
                      <span className="truncate font-mono text-zinc-800">{d.path}</span>
                      <span className="shrink-0 rounded border border-zinc-200 bg-zinc-50 px-1.5 py-0.5 font-mono text-[11px] text-zinc-500">
                        v{d.version}
                      </span>
                    </button>
                  ))}
                </div>
              )}
            </>
          )}
        </div>
    </Dialog>
  );
}
