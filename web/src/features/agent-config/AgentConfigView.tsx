import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ChevronRight, FileText, Folder, History } from "lucide-react";
import { api } from "../../api/v1";
import type { components } from "../../api/schema.gen";
import { EmptyState, LoadingState, PageHeader } from "../../components/app-kit";

type ConfigRepo = components["schemas"]["AgentConfigRepo"];
type ConfigLink = components["schemas"]["AgentConfigLink"];

export type ConfigTarget = { ref: string; branch: string; path: string; view: string };

const linkLimit = 6;

interface AgentConfigViewProps {
  skillCount: number;
  onOpenSkills: () => void;
  onOpenRepo: (target: ConfigTarget) => void;
}

export function AgentConfigView({ skillCount, onOpenSkills, onOpenRepo }: AgentConfigViewProps) {
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const config = useQuery({
    queryKey: ["v1", "agent-config"],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/agent-config");
      if (error || !data) throw new Error("Could not load agent config");
      return data;
    },
  });
  const repos = config.data?.repositories ?? [];
  const primary = repos[0];
  const open = (repo: ConfigRepo, path = "", view = "") =>
    onOpenRepo({ ref: repo.ref, branch: repo.default_branch, path, view });

  const linkRow = (link: ConfigLink) => {
    const repo = repos.find(item => item.ref === link.ref)!;
    const Icon = link.type === "dir" ? Folder : FileText;
    return (
      <li key={link.ref + link.path}>
        <button type="button" onClick={() => open(repo, link.path)}
          className="flex min-h-11 w-full min-w-0 items-center gap-2 rounded-md px-2 text-left hover:bg-zinc-100 md:min-h-9">
          <Icon size={15} className="shrink-0 text-zinc-500" />
          <span className="min-w-0 break-all font-mono text-[13px]">{link.path}{link.type === "dir" ? "/" : ""}</span>
          {link.ref !== primary.ref && <span className="ui-pill shrink-0">{repo.name}</span>}
          <ChevronRight size={15} className="ml-auto shrink-0 text-zinc-400" />
        </button>
      </li>
    );
  };

  const sections = config.data?.sections ?? [];
  const cards = [
    ...sections.slice(0, 1),
    { id: "skills", title: "Skills", links: null },
    ...sections.slice(1),
  ];

  return (
    <>
      <PageHeader
        title="Agent config"
        subtitle={primary ? primary.owner + "/" + primary.name + " and everything agents run from" : "Rules, hooks, settings and servers for your agents."}
        actions={primary && <>
          <button className="ui-secondary" onClick={() => open(primary, "", "history")}><History size={16} />Recent changes</button>
          <button className="ui-primary" onClick={() => open(primary)}><Folder size={16} />All files</button>
        </>}
      />
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="workspace-body space-y-8">
          {config.isLoading ? <LoadingState label="Reading config repositories…" />
            : config.isError ? <EmptyState title="Could not load agent config" action={<button className="ui-secondary" onClick={() => void config.refetch()}>Retry</button>} />
            : !primary ? <EmptyState title="No config repositories yet"
              description="Set FLOCKR_CONFIG_REPOS to a comma-separated list of registered repositories, main one first." />
            : <>
              <div className="grid gap-4 md:grid-cols-2">
                {cards.map(card => {
                  const links = card.links ?? [];
                  const shown = expanded[card.id] ? links : links.slice(0, linkLimit);
                  return (
                    <section key={card.id} aria-label={card.title} className="min-w-0 rounded-lg border border-zinc-200 p-3">
                      <h2 className="ui-section-title mb-1 px-2">{card.title}</h2>
                      {card.id === "skills" ? (
                        <button type="button" onClick={onOpenSkills}
                          className="flex min-h-11 w-full items-center gap-2 rounded-md px-2 text-left hover:bg-zinc-100 md:min-h-9">
                          <span>Open Skills</span>
                          {skillCount > 0 && <span className="ui-meta">{skillCount} skills</span>}
                          <ChevronRight size={15} className="ml-auto shrink-0 text-zinc-400" />
                        </button>
                      ) : links.length ? <ul>{shown.map(linkRow)}</ul> : <p className="ui-meta px-2">Nothing found</p>}
                      {links.length > linkLimit && (
                        <button type="button" className="min-h-9 px-2 text-xs text-zinc-600 hover:underline" aria-expanded={!!expanded[card.id]}
                          onClick={() => setExpanded(current => ({ ...current, [card.id]: !current[card.id] }))}>
                          {expanded[card.id] ? "Show fewer" : `Show all ${links.length}`}
                        </button>
                      )}
                    </section>
                  );
                })}
              </div>
              <section>
                <h2 className="ui-section-title mb-3">Config repositories <span className="ui-meta">{repos.length}</span></h2>
                <div className="ui-list">
                  {repos.map(repo => (
                    <div key={repo.ref} className="ui-row flex-wrap">
                      <div className="min-w-0 flex-1">
                        <p className="font-medium">{repo.owner}/{repo.name}</p>
                        {repo.error && <p role="alert" className="text-sm text-red-700">{repo.error}</p>}
                      </div>
                      <button className="ui-secondary" onClick={() => open(repo)}>Files</button>
                      <button className="ui-secondary" onClick={() => open(repo, "", "history")}>History</button>
                    </div>
                  ))}
                </div>
              </section>
            </>}
        </div>
      </div>
    </>
  );
}
