import { AgentModelPicker } from "./ProviderModelPicker";
import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { Plus, Search, X } from "lucide-react";
import { api } from "../../api/v1";
import {
  parseAllowed,
  selectedSkillsForAgent,
  type AgentRow,
  type AvailableSkill,
  type IntegrationRow,
} from "../../lib/flockr-helpers";

const BUILTIN_CAPABILITIES = [
  { id: "docs", label: "Docs & Memory", desc: "Read and write skills and memory docs" },
  { id: "github", label: "GitHub", desc: "PRs, CI runs, merges, and REST API" },
  { id: "sandbox", label: "Sandbox", desc: "Isolated shell, git, and file edits" },
  { id: "agents", label: "Agents", desc: "List, spawn, and message other agents" },
  { id: "inbox", label: "Decisions", desc: "Request approvals in Decision Inbox" },
  { id: "issues", label: "Issues", desc: "Read and track work issues" },
  { id: "ssh", label: "SSH", desc: "Run commands and upload artifacts to configured servers" },
] as const;

export interface AgentConfigTabProps {
  activeAgent: AgentRow;
  integrations: IntegrationRow[];
  availableSkills: AvailableSkill[];
  onOpenNewIntegration: () => void;
  onClose?: () => void;
  onFlash: (msg: string) => void;
}

function Toggle({ checked, onChange, label }: { checked: boolean; onChange: () => void; label: string }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      onClick={onChange}
      className={`relative inline-flex h-4 w-7 shrink-0 cursor-pointer items-center rounded-full transition-colors ${
        checked ? "bg-zinc-900" : "bg-zinc-200"
      }`}
    >
      <span
        className={`inline-block h-3 w-3 rounded-full bg-white shadow-xs transition-transform ${
          checked ? "translate-x-3.5" : "translate-x-0.5"
        }`}
      />
    </button>
  );
}

export function AgentConfigTab({
  activeAgent,
  integrations,
  availableSkills,
  onOpenNewIntegration,
  onClose,
  onFlash,
}: AgentConfigTabProps) {
  const [cfgSkillSearch, setCfgSkillSearch] = useState("");
  const [showMissingConnectors, setShowMissingConnectors] = useState(false);

  const updateCapsMut = useMutation({
    mutationFn: async (input: { agentId: string; allowed: string[] }) => {
      const { data, error } = await api.PATCH("/api/v1/agents/{id}/capabilities", {
        params: { path: { id: input.agentId } },
        body: { allowed_integrations: input.allowed },
      });
      if (error || !data) throw new Error("Failed to update capabilities");
      return data;
    },
    onSuccess: () => onFlash("Saved agent settings"),
  });

  const allowed = parseAllowed(activeAgent.allowed_integrations);
  const pickedSkills = selectedSkillsForAgent(activeAgent);
  const readyIntegrations = integrations.filter((it) => it.ready);
  const missingIntegrations = integrations.filter((it) => !it.ready);
  const skillQuery = cfgSkillSearch.trim().toLowerCase();
  const filteredSkills = availableSkills.filter((sk) => {
    const short = (sk.name.split("/").pop() || sk.name).toLowerCase();
    return (
      !skillQuery ||
      short.includes(skillQuery) ||
      sk.name.toLowerCase().includes(skillQuery) ||
      sk.desc.toLowerCase().includes(skillQuery)
    );
  });

  const toggleAgentCap = (cap: string) => {
    const cur = new Set(allowed);
    if (cur.has(cap)) cur.delete(cap);
    else cur.add(cap);
    updateCapsMut.mutate({ agentId: activeAgent.id, allowed: Array.from(cur) });
  };

  const toggleConnector = (name: string) => {
    const denyToken = "-" + name.toLowerCase();
    const cur = new Set(allowed);
    if (cur.has(denyToken)) cur.delete(denyToken);
    else cur.add(denyToken);
    updateCapsMut.mutate({ agentId: activeAgent.id, allowed: Array.from(cur) });
  };

  const toggleAgentSkill = (skillId: string) => {
    const token = `skill:${skillId.toLowerCase()}`;
    const has = allowed.some((x) => x.toLowerCase() === token);
    const next = has ? allowed.filter((x) => x.toLowerCase() !== token) : [...allowed, token];
    updateCapsMut.mutate({ agentId: activeAgent.id, allowed: next });
  };

  const setAgentAllSkills = () => {
    const next = allowed.filter((x) => !x.toLowerCase().startsWith("skill:"));
    updateCapsMut.mutate({ agentId: activeAgent.id, allowed: next });
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden bg-white">
      <div className="flex h-12 shrink-0 items-center justify-between border-b border-zinc-200 px-4">
        <span className="ui-section-title">Agent settings</span>
        {onClose && (
          <button
            type="button"
            onClick={onClose}
            className="inline-flex h-7 w-7 items-center justify-center rounded-md text-zinc-400 transition-colors hover:bg-zinc-100 hover:text-zinc-900"
            aria-label="Close settings"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        )}
      </div>

      <div className="flex-1 space-y-6 overflow-y-auto px-4 py-4">
        <AgentModelPicker key={activeAgent.id} agent={activeAgent} onFlash={onFlash} />
        {activeAgent.repo_ref && <dl className="[overflow-wrap:anywhere]">
          <dt className="ui-meta">Repository</dt><dd className="text-sm">{activeAgent.repo_ref}</dd>
        </dl>}
        <section>
          <div className="mb-2 ui-section-title">
            Capabilities
          </div>
          <div className="divide-y divide-zinc-100 dark:divide-border">
            {BUILTIN_CAPABILITIES.map((cap) => {
              const on = allowed.includes(cap.id);
              return (
                <div key={cap.id} className="flex items-center justify-between gap-3 py-2">
                  <div className="min-w-0">
                    <div className="text-sm font-medium text-zinc-900">{cap.label}</div>
                    <div className="truncate text-[13px] text-zinc-500">{cap.desc}</div>
                  </div>
                  <Toggle checked={on} onChange={() => toggleAgentCap(cap.id)} label={cap.label} />
                </div>
              );
            })}
          </div>
        </section>

        <section>
          <div className="mb-2 flex items-center justify-between">
            <span className="ui-section-title">
              Connectors ({readyIntegrations.length})
            </span>
            <button
              type="button"
              onClick={onOpenNewIntegration}
              className="inline-flex items-center gap-0.5 rounded px-1.5 py-0.5 text-[13px] font-medium text-zinc-600 transition-colors hover:bg-zinc-100 hover:text-zinc-950"
            >
              <Plus className="h-3 w-3" />
              Add
            </button>
          </div>
          {readyIntegrations.length === 0 ? (
            <div className="py-2 text-sm text-zinc-400">No ready connectors.</div>
          ) : (
            <div className="divide-y divide-zinc-100 dark:divide-border">
              {readyIntegrations.map((it) => {
                const on = !allowed.includes("-" + it.name.toLowerCase());
                return (
                  <div key={it.name} className="flex items-center justify-between gap-3 py-2">
                    <div className="min-w-0">
                      <div className="flex items-center gap-1.5">
                        <span className="font-mono text-sm font-medium text-zinc-900">
                          {it.name}
                        </span>
                        <span className="text-[10px] text-zinc-400">{it.kind}</span>
                      </div>
                      <div className="truncate font-mono text-[13px] text-zinc-400">{it.url}</div>
                    </div>
                    <Toggle
                      checked={on}
                      onChange={() => toggleConnector(it.name)}
                      label={it.name}
                    />
                  </div>
                );
              })}
            </div>
          )}
          {missingIntegrations.length > 0 && (
            <div className="mt-2">
              <button
                type="button"
                onClick={() => setShowMissingConnectors((v) => !v)}
                className="text-[13px] text-zinc-400 transition-colors hover:text-zinc-700"
              >
                {showMissingConnectors ? "Hide" : "Show"} {missingIntegrations.length} unconfigured
              </button>
              {showMissingConnectors && (
                <div className="mt-1.5 divide-y divide-zinc-100 dark:divide-border">
                  {missingIntegrations.map((it) => (
                    <div
                      key={it.name}
                      className="flex items-center justify-between gap-2 py-1.5 text-[13px] text-zinc-400"
                    >
                      <span className="font-mono">{it.name}</span>
                      <span className="truncate font-mono text-[10px]">
                        missing {it.auth_json?.secret_ref || "key"}
                      </span>
                    </div>
                  ))}
                </div>
              )}
            </div>
          )}
        </section>

        <section>
          <div className="mb-2 flex items-center justify-between">
            <span className="ui-section-title">
              Skills · {pickedSkills.length === 0 ? `All (${availableSkills.length})` : `${pickedSkills.length} selected`}
            </span>
            {pickedSkills.length > 0 && (
              <button
                type="button"
                onClick={setAgentAllSkills}
                className="text-[13px] font-medium text-zinc-500 transition-colors hover:text-zinc-950"
              >
                Reset to all
              </button>
            )}
          </div>

          <div className="relative mb-2">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-zinc-400" />
            <input
              value={cfgSkillSearch}
              onChange={(e) => setCfgSkillSearch(e.target.value)}
              placeholder="Filter skills..."
              className="h-8 w-full rounded-md border border-zinc-200 bg-zinc-50/70 pr-2.5 pl-8 text-sm text-zinc-900 placeholder:text-zinc-400 focus:border-zinc-400 focus:bg-white focus:outline-none"
            />
          </div>

          <div className="max-h-72 divide-y divide-zinc-100 dark:divide-border overflow-y-auto">
            {filteredSkills.map((sk) => {
              const short = sk.name.split("/").pop() || sk.name;
              const on = pickedSkills.includes(sk.id);
              return (
                <div key={sk.id} className="flex items-center justify-between gap-3 py-2">
                  <div className="min-w-0">
                    <div className="truncate font-mono text-sm font-medium text-zinc-900">
                      {short}
                    </div>
                    {sk.desc && (
                      <div className="truncate text-[13px] text-zinc-500">{sk.desc}</div>
                    )}
                  </div>
                  <Toggle checked={on} onChange={() => toggleAgentSkill(sk.id)} label={short} />
                </div>
              );
            })}
          </div>
        </section>
      </div>
    </div>
  );
}
