import { ProviderModelPicker, useProviders, useProviderModels } from "./ProviderModelPicker";
import { appFetch } from "../../lib/preview";
import { Dialog } from "../../components/Dialog";
import { useMemo, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { ChevronDown, ChevronRight } from "lucide-react";
import { api } from "../../api/v1";
import { defaultModel, type AvailableSkill, type GitRepo } from "../../lib/flockr-helpers";

export interface NewAgentModalProps {
  repos: GitRepo[];
  availableSkills: AvailableSkill[];
  initialRepo?: string;
  initialName?: string;
  onClose: () => void;
  onCreated?: (agent: { id: string; name: string }) => void;
  onFlash: (msg: string) => void;
}

export function NewAgentModal({
  repos,
  availableSkills,
  initialRepo = "",
  initialName = "",
  onClose,
  onCreated,
  onFlash,
}: NewAgentModalProps) {

  const sortedRepos = useMemo(
    () => [...repos].sort((a, b) => a.ref.localeCompare(b.ref)),
    [repos]
  );

  const initialBranch = useMemo(() => {
    if (!initialRepo) return "";
    const found = repos.find((r) => r.ref === initialRepo);
    return found?.default_branch || "main";
  }, [repos, initialRepo]);

  const initialIsCustom = useMemo(
    () => Boolean(initialRepo) && !repos.some((r) => r.ref === initialRepo),
    [repos, initialRepo]
  );

  const [agName, setAgName] = useState(initialName);
  const [agLifecycle, setAgLifecycle] = useState<"always_on" | "spawn_per_key">("always_on");
  const [selection, setSelection] = useState({ provider: "", model: "" });
  const providers = useProviders().data;
  const ready = providers?.filter(p => p.status === "ready");
  const provider = selection.provider || (ready?.find(p => p.id === "openai-codex") ?? ready?.[0])?.id || providers?.[0]?.id || "";
  const models = useProviderModels(provider).data;
  const model = selection.model || (models?.find(m => m.id === defaultModel) ?? models?.[0])?.id || "";
  const [agRepo, setAgRepo] = useState(initialRepo);
  const [agCustomRepoMode, setAgCustomRepoMode] = useState(initialIsCustom);
  const [agBranch, setAgBranch] = useState(initialBranch);
  const [agSandboxMode, setAgSandboxMode] = useState<"lazy" | "always" | "none">("lazy");
  const [agWebhook, setAgWebhook] = useState("route_to_agent: POST /api/webhooks/");
  const [agRole, setAgRole] = useState("");
  const [agSelectedSkills, setAgSelectedSkills] = useState<string[]>([]);
  const [agSkillSearch, setAgSkillSearch] = useState("");
  const [agAdvancedOpen, setAgAdvancedOpen] = useState(false);

  const selectedAgRepoObj = useMemo(
    () => sortedRepos.find((r) => r.ref === agRepo) ?? null,
    [sortedRepos, agRepo]
  );

  const agBranchesQ = useQuery({
    queryKey: ["v1", "repo-branches", selectedAgRepoObj?.owner, selectedAgRepoObj?.name],
    enabled: Boolean(selectedAgRepoObj?.owner && selectedAgRepoObj?.name),
    queryFn: async () => {
      const r = selectedAgRepoObj!;
      const res = await appFetch(
        `/api/v1/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.name)}/branches`
      );
      if (!res.ok) {
        return {
          default_branch: r.default_branch || "main",
          branches: [r.default_branch || "main"],
        };
      }
      return (await res.json()) as { default_branch: string; branches: string[] };
    },
  });

  const createAgentMut = useMutation({
    mutationFn: async () => {
      const repoRef = agRepo.trim()
        ? agBranch.trim()
          ? `${agRepo.trim()}@${agBranch.trim()}`
          : agRepo.trim()
        : "";
      const { data, error } = await api.POST("/api/v1/agents", {
        body: {
          name: agName.trim(),
          lifecycle: agLifecycle,
          webhook_rule: agWebhook.trim(),
          sandbox_mode: agSandboxMode,
          role: agRole.trim(),
          provider,
          model,
          repo_ref: repoRef,
          allowed_integrations: [
            "docs",
            "sandbox",
            "inbox",
            "github",
            ...agSelectedSkills.map((s) => `skill:${s}`),
          ],
        },
      });
      if (error || !data) throw new Error("Failed to create agent");
      return data;
    },
    onSuccess: (ag) => {
      onCreated?.({ id: ag.id, name: ag.name });
      onClose();
      onFlash(`Created agent ${ag.name}`);
    },
  });

  return (
    <Dialog title="New Agent" busy={createAgentMut.isPending} onClose={onClose} className="max-w-xl">
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (agName.trim() && provider && model && !createAgentMut.isPending) createAgentMut.mutate();
        }}
      >
        <div className="flex flex-col gap-3">
          <div className="grid gap-2.5">
            <div>
              <label htmlFor="agName" className="mb-1 block text-[11px] font-semibold text-zinc-600">Name</label>
              <input id="agName"
                pattern=".*\S.*"
                title="Enter a name containing more than spaces"
                value={agName}
                onChange={(e) => setAgName(e.target.value)}
                placeholder="e.g. infra-watch"
                required
                className="w-full rounded-md border border-zinc-300 px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
              />
            </div>
            <ProviderModelPicker key={provider} layout="grid" provider={provider} model={model}
              disabled={createAgentMut.isPending} onChange={setSelection} />
          </div>
          <div className="grid gap-2.5 sm:grid-cols-2">
            <div>
              <label htmlFor="agRepo" className="mb-1 block text-[11px] font-semibold text-zinc-600">
                Repo (optional)
              </label>
              <select id="agRepo"
                value={agCustomRepoMode ? "__custom__" : agRepo}
                onChange={(e) => {
                  const val = e.target.value;
                  if (val === "__custom__") {
                    setAgCustomRepoMode(true);
                    setAgRepo("");
                    setAgBranch("main");
                    return;
                  }
                  setAgCustomRepoMode(false);
                  setAgRepo(val);
                  const found = sortedRepos.find((r) => r.ref === val);
                  setAgBranch(found?.default_branch || (val ? "main" : ""));
                }}
                className="w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
              >
                <option value="">No repo</option>
                {sortedRepos.map((r) => (
                  <option key={r.ref} value={r.ref}>
                    {r.owner}/{r.name} ({r.provider})
                  </option>
                ))}
                <option value="__custom__">Custom ref or HTTPS URL...</option>
              </select>
              {agCustomRepoMode && (
                <input
                  value={agRepo}
                  onChange={(e) => setAgRepo(e.target.value)}
                  placeholder="artifacts:private/flockr or https://..."
                  className="mt-1.5 w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
                />
              )}
            </div>
            <div>
              <label htmlFor="agBranch" className="mb-1 block text-[11px] font-semibold text-zinc-600">
                Start Branch
              </label>
              {agCustomRepoMode ? (
                <input
                  id="agBranch"
                  value={agBranch}
                  onChange={(e) => setAgBranch(e.target.value)}
                  placeholder="main"
                  className="w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
                />
              ) : (
                <select
                  id="agBranch"
                  value={agBranch}
                  onChange={(e) => setAgBranch(e.target.value)}
                  disabled={!agRepo}
                  className="w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none disabled:bg-zinc-100 disabled:text-zinc-400"
                >
                  {!agRepo ? (
                    <option value="">Pick a repo first</option>
                  ) : agBranchesQ.isLoading ? (
                    <option value={agBranch || "main"}>Loading branches...</option>
                  ) : (
                    (agBranchesQ.data?.branches ?? [agBranch || "main"]).map((b) => (
                      <option key={b} value={b}>
                        {b}
                      </option>
                    ))
                  )}
                </select>
              )}
            </div>
          </div>
          <div>
            <label htmlFor="agRole" className="mb-1 block text-[11px] font-semibold text-zinc-600">Role</label>
            <textarea id="agRole"
              value={agRole}
              onChange={(e) => setAgRole(e.target.value)}
              rows={2}
              placeholder="What this agent owns..."
              className="w-full rounded-md border border-zinc-300 p-2.5 text-xs focus:border-zinc-900 focus:outline-none"
            />
          </div>
          <div>
            <div className="mb-1 flex items-center justify-between gap-2">
              <label className="text-[11px] font-semibold text-zinc-600">
                Skills (
                {agSelectedSkills.length === 0
                  ? `All ${availableSkills.length}`
                  : `${agSelectedSkills.length} selected`}
                )
              </label>
              <div className="flex items-center gap-1.5">
                {agSelectedSkills.length > 0 && (
                  <button
                    type="button"
                    onClick={() => setAgSelectedSkills([])}
                    className="rounded border border-zinc-300 px-1.5 py-0.5 text-[11px] font-semibold text-zinc-600 hover:bg-zinc-50"
                  >
                    Reset to all
                  </button>
                )}
                <input
                  value={agSkillSearch}
                  onChange={(e) => setAgSkillSearch(e.target.value)}
                  placeholder="Filter skills..."
                  className="w-36 rounded border border-zinc-300 px-2 py-0.5 text-[11px] focus:border-zinc-900 focus:outline-none"
                />
              </div>
            </div>
            <div className="max-h-36 overflow-y-auto rounded-md border border-zinc-300 bg-zinc-50/50 p-1.5">
              <div className="grid gap-1 sm:grid-cols-2">
                {availableSkills
                  .filter((sk) => {
                    const q = agSkillSearch.trim().toLowerCase();
                    return (
                      !q ||
                      sk.name.toLowerCase().includes(q) ||
                      sk.desc.toLowerCase().includes(q)
                    );
                  })
                  .map((sk) => {
                    const checked = agSelectedSkills.includes(sk.id);
                    return (
                      <label
                        key={sk.id}
                        className="flex cursor-pointer items-center justify-between gap-1.5 rounded border border-zinc-200 bg-white px-2 py-1 hover:bg-zinc-50"
                      >
                        <span
                          className="truncate font-mono text-[11px] text-zinc-900"
                          title={sk.desc}
                        >
                          {sk.name}
                        </span>
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={() =>
                            setAgSelectedSkills((prev) =>
                              prev.includes(sk.id)
                                ? prev.filter((x) => x !== sk.id)
                                : [...prev, sk.id]
                            )
                          }
                        />
                      </label>
                    );
                  })}
              </div>
            </div>
          </div>
          <div className="rounded-md border border-zinc-200 bg-zinc-50/60">
            <button
              type="button"
              aria-expanded={agAdvancedOpen}
              onClick={() => setAgAdvancedOpen((v) => !v)}
              className="flex w-full items-center justify-between px-3 py-2 text-left text-xs font-semibold text-zinc-700 hover:text-zinc-950"
            >
              <span className="flex items-center gap-1.5">
                {agAdvancedOpen ? (
                  <ChevronDown className="h-3.5 w-3.5 text-zinc-500" />
                ) : (
                  <ChevronRight className="h-3.5 w-3.5 text-zinc-500" />
                )}
                Advanced settings
              </span>
              <span className="hidden font-mono text-[11px] font-normal text-zinc-500 sm:inline">
                {agLifecycle} &middot; {agSandboxMode}
              </span>
            </button>
            {agAdvancedOpen && (
              <div className="flex flex-col gap-2.5 border-t border-zinc-200 p-3">
                <div className="grid gap-2.5">
                  <div>
                    <label htmlFor="agLifecycle" className="mb-1 block text-[11px] font-semibold text-zinc-600">
                      Lifecycle
                    </label>
                    <select id="agLifecycle"
                      value={agLifecycle}
                      onChange={(e) =>
                        setAgLifecycle(e.target.value as "always_on" | "spawn_per_key")
                      }
                      className="w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
                    >
                      <option value="always_on">Always available</option>
                      <option value="spawn_per_key">One per issue or pull request</option>
                    </select>
                  </div>
                </div>
                <div className="grid gap-2.5">
                  <div>
                    <label htmlFor="agSandboxMode" className="mb-1 block text-[11px] font-semibold text-zinc-600">
                      Sandbox Mode
                    </label>
                    <select id="agSandboxMode"
                      value={agSandboxMode}
                      onChange={(e) =>
                        setAgSandboxMode(e.target.value as "lazy" | "always" | "none")
                      }
                      className="w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
                    >
                      <option value="lazy">Start on demand</option>
                      <option value="always">Keep running</option>
                      <option value="none">No sandbox</option>
                    </select>
                  </div>
                  <div>
                    <label htmlFor="agWebhook" className="mb-1 block text-[11px] font-semibold text-zinc-600">
                      Webhook Rule
                    </label>
                    <textarea id="agWebhook"
                      rows={2}
                      value={agWebhook}
                      onChange={(e) => setAgWebhook(e.target.value)}
                      className="w-full rounded-md border border-zinc-300 bg-white px-2.5 py-1.5 font-mono text-xs focus:border-zinc-900 focus:outline-none"
                    />
                  </div>
                </div>
              </div>
            )}
          </div>
          {createAgentMut.isError && <p role="alert" className="text-sm text-red-700">Could not create the agent. Check the name and try again.</p>}
          <div className="flex justify-end gap-2">
            <button
              type="button"
              disabled={createAgentMut.isPending}
              onClick={onClose}
              className="rounded-md border border-zinc-300 px-3 py-1.5 text-xs font-semibold"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={!provider || !model || createAgentMut.isPending}
              className="rounded-md bg-zinc-900 px-3 py-1.5 text-xs font-semibold text-white"
            >
              Create Agent
            </button>
          </div>
        </div>
      </form>
    </Dialog>
  );
}
