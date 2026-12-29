import { demoMode } from "../features/issues/useWorkDemo";
import { useState } from "react";
import { Activity, BookOpen, Bot, BriefcaseBusiness, GitBranch, Inbox, Layers, ListTodo, Menu, MessageSquare, Plug, Plus, Search, SlidersHorizontal, Trash2 } from "lucide-react";
import type { AgentRow, BoardSummary, ScreenId } from "../lib/flockr-helpers";
import { Dialog } from "./Dialog";

export const navigation = [
  { id: "work", label: "Work", icon: BriefcaseBusiness },
  { id: "inbox", label: "Inbox", icon: Inbox },
  { id: "issues", label: "Issues", icon: ListTodo },
  { id: "boards", label: "Boards", icon: MessageSquare },
  { id: "agents", label: "Agents", icon: Bot },
  { id: "config", label: "Agent config", icon: SlidersHorizontal },
  { id: "skills", label: "Skills", icon: BookOpen },
  { id: "files", label: "Files & Memory", icon: Layers },
  { id: "repos", label: "Repositories", icon: GitBranch },
  { id: "integrations", label: "Integrations", icon: Plug },
  { id: "traces", label: "Traces", icon: Activity },
] as const;

export const isScreenAvailable = (id: string) => id !== (demoMode ? "config" : "work");

export interface SidebarProps {
  screen: ScreenId;
  onSelectScreen: (screen: ScreenId) => void;
  onOpenCommandPalette: () => void;
  decisionsCount: number;
  boards: BoardSummary[];
  selectedBoardId: string;
  onSelectBoard: (boardId: string) => void;
  agents: AgentRow[];
  activeAgentId: string;
  onSelectAgent: (agentId: string) => void;
  onNewAgent: () => void;
  onDeleteAgent: (agent: AgentRow) => void;
}

function Navigation({ screen, onSelectScreen, onOpenCommandPalette, decisionsCount, boards,
  selectedBoardId, onSelectBoard, agents, activeAgentId, onSelectAgent, onNewAgent, onDeleteAgent }: SidebarProps) {
  const [expanded, setExpanded] = useState(false);
  const visibleAgents = agents.filter((agent, index) => expanded || index < 5 || agent.id === activeAgentId);
  const row = (active: boolean) => "flex min-h-11 md:min-h-10 min-w-0 w-full items-center gap-3 rounded-lg px-3 text-left text-sm font-medium " +
    (active ? "bg-zinc-200/80 text-zinc-950" : "text-zinc-600 hover:bg-zinc-100 hover:text-zinc-950");
  const item = ({ id, label, icon: Icon }: typeof navigation[number]) => (
    <button key={id} type="button" aria-current={screen === id ? "page" : undefined}
      onClick={() => onSelectScreen(id)} className={row(screen === id)}>
      <Icon className="shrink-0" size={17} />{label}
      {id === "inbox" && decisionsCount > 0 && <span className="ml-auto rounded-md bg-zinc-900 px-1.5 py-0.5 text-xs text-white tabular-nums">{decisionsCount}</span>}
    </button>
  );
  return (
    <nav aria-label="Workspace" className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto">
      <button type="button" onClick={onOpenCommandPalette} className="flex min-h-10 items-center gap-3 rounded-lg border border-zinc-200 bg-white px-3 text-sm text-zinc-600 shadow-xs hover:border-zinc-300">
        <Search size={16} /> Search <kbd className="ml-auto text-xs">⌘K</kbd>
      </button>
      <div>
        {navigation.slice(demoMode ? 0 : 1, 4).map(item)}
        {screen === "boards" && boards.map((board) => (
          <button key={board.id} type="button" onClick={() => onSelectBoard(board.id)}
            className={"block min-h-9 w-full truncate rounded-md pl-8 pr-2 text-left text-xs hover:bg-zinc-100 " +
              ((selectedBoardId || boards[0]?.id) === board.id ? "bg-zinc-200 font-semibold" : "text-zinc-600")}>
            #{board.title}
          </button>
        ))}
      </div>
      <div className="border-t border-zinc-200 pt-2">
        <div className="flex items-center justify-between">
          <span className="pl-3 text-[13px] font-semibold text-zinc-600">Agents</span>
          <button type="button" onClick={onNewAgent} title="New agent" aria-label="New agent" className="grid size-10 place-items-center rounded-md hover:bg-zinc-200"><Plus size={16} /></button>
        </div>
        {visibleAgents.map((agent) => {
          const active = screen === "agents" && activeAgentId === agent.id;
          return (
            <div key={agent.id} className="group flex items-center">
              <button type="button" aria-current={active ? "page" : undefined} onClick={() => onSelectAgent(agent.id)} className={row(active)}>
                <span aria-hidden="true" className="grid size-6 shrink-0 place-items-center rounded-full bg-white text-xs font-semibold text-zinc-700 ring-1 ring-zinc-200">{agent.name.slice(0, 1).toUpperCase()}</span><span className="truncate">{agent.name}</span>
              </button>
              {active && <button type="button" aria-label={`Delete agent ${agent.name}`} title="Delete agent"
                onClick={() => onDeleteAgent(agent)} className="grid size-10 shrink-0 place-items-center rounded-md text-zinc-500 hover:bg-red-50 hover:text-red-700">
                <Trash2 size={15} />
              </button>}
            </div>
          );
        })}
        {!agents.length && <button type="button" className={row(false)} onClick={onNewAgent}>Create an agent</button>}
        {(expanded || visibleAgents.length < agents.length) && <button type="button" className="min-h-9 px-2.5 text-xs text-zinc-600 hover:underline" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{expanded ? "Show fewer" : `All ${agents.length} agents`}</button>}
      </div>
      <div className="mt-auto border-t border-zinc-200 pt-2">
        {navigation.slice(5).filter(entry => isScreenAvailable(entry.id)).map(item)}
      </div>
    </nav>
  );
}

export function Sidebar(props: SidebarProps) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <aside className="hidden w-56 shrink-0 flex-col gap-5 border-r border-zinc-200 bg-zinc-50 px-3 pt-6 pb-4 md:flex">
        <div className="flex items-center gap-2.5 px-3 text-base font-semibold tracking-tight"><img src="/favicon.png" alt="" className="size-6 rounded-md" />Flockr {demoMode && <span className="ml-auto rounded-md bg-amber-100 px-2 py-1 text-xs font-medium tracking-normal text-amber-900">Preview</span>}</div>
        <Navigation {...props} />
        {demoMode && <p className="px-3 text-xs leading-5 text-zinc-600">Sample data resets on reload.</p>}
      </aside>
      <div className="flex shrink-0 items-center justify-between border-b border-zinc-200 px-2 md:hidden">
        <button type="button" aria-label="Open navigation" onClick={() => setOpen(true)} className="flex min-h-11 items-center gap-3 px-2 text-sm font-semibold"><Menu size={18} />Flockr {demoMode && <span className="rounded-md bg-amber-100 px-2 py-1 text-xs font-medium text-amber-900">Preview</span>}</button>
        <button type="button" aria-label="Search workspace" onClick={props.onOpenCommandPalette} className="grid size-11 place-items-center"><Search size={17} /></button>
      </div>
      {open && <Dialog title="Flockr" className="m-0 h-dvh max-h-dvh max-w-xs rounded-none" onClose={() => setOpen(false)}>
        <div onClick={(e) => {
          if (e.target instanceof Element && e.target.closest("button:not([aria-expanded])")) setOpen(false);
        }}>
          <Navigation {...props} />
          {demoMode && <p className="mt-4 text-xs text-zinc-600">Sample data resets on reload.</p>}
        </div>
      </Dialog>}
    </>
  );
}
