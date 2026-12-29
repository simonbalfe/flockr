import { demoMode, useDemo } from "../issues/useWorkDemo";
import { Dialog } from "../../components/Dialog";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { RepoHistory } from "./RepoHistory";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CodeViewer, CopyCodeButton } from "../../components/CodeBlock";
import { MessageResponse } from "../../components/ai-elements/message";
import { languageFromPath, languageLabel } from "../../lib/code-highlight";
import {
  Bot,
  ExternalLink,
  MessageSquare,
  ChevronDown,
  ChevronRight,
  FileText,
  Folder,
  GitBranch,
  Link2,
  Plus,
  RotateCcw,
  ArrowLeft,
  BookOpen,
  UserRound,
  History,
} from "lucide-react";
import { api } from "../../api/v1";
import type { components } from "../../api/schema.gen";
import { EmptyState, LoadingState, PageHeader } from "../../components/app-kit";

export type GitOrg = components["schemas"]["GitOrg"];
export type GitRepository = components["schemas"]["GitRepository"];

export type RepoLocation = { ref: string; branch: string; path: string; view: string; commit: string };

export interface ReposViewProps {
  location: RepoLocation;
  onNavigate: (location: RepoLocation) => void;
  orgs: GitOrg[];
  repos: GitRepository[];
  secretNames: string[];
  secretCount?: number;
  onSpawnAgentOnRepo: (repoRef: string, suggestedName: string) => void;
  onFlash: (message: string) => void;
}

interface RepoTreeNode {
  folders: Record<string, RepoTreeNode>;
  files: { name: string; path: string; size: number }[];
}

function buildRepoTree(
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

interface ConnectOrgModalProps {
  secretNames: string[];
  secretCount: number;
  onClose: () => void;
  onFlash: (message: string) => void;
}

function ConnectOrgModal({ secretNames, secretCount, onClose, onFlash }: ConnectOrgModalProps) {
  const qc = useQueryClient();
  const demo = useDemo();
  const [orgOwner, setOrgOwner] = useState("");
  const [orgProvider, setOrgProvider] = useState<"github" | "artifacts" | "git">("github");
  const [orgBaseUrl, setOrgBaseUrl] = useState("");
  const [orgSecret, setOrgSecret] = useState("");

  const addOrgMut = useMutation({
    mutationFn: async () => {
      if (demoMode) {
        const account = { owner: orgOwner.trim(), provider: orgProvider, secret_name: orgSecret, base_url: orgProvider === "git" ? orgBaseUrl.trim() : "", created_at: new Date().toISOString() };
        demo.setPreviewData(data => ({ ...data, gitOrgs: [...data.gitOrgs.filter(org => org.owner !== account.owner), account] }));
        return account;
      }
      const { data, error } = await api.POST("/api/v1/git/orgs", {
        body: {
          owner: orgOwner.trim(),
          provider: orgProvider,
          secret_name: orgSecret.trim(),
          base_url: orgProvider === "git" ? orgBaseUrl.trim() : "",
        },
      });
      if (error || !data) throw new Error("Failed to connect org");
      return data;
    },
    onSuccess: (org) => {
      qc.invalidateQueries({ queryKey: ["v1", "git-orgs"] });
      onClose();
      onFlash(`Connected ${org.provider}:${org.owner}`);
    },
  });

  return (
    <Dialog title="Connect account" onClose={onClose} busy={addOrgMut.isPending}>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (orgOwner.trim() && !addOrgMut.isPending) addOrgMut.mutate();
        }}
      >
        <div className="flex flex-col gap-4">
          <div>
            <label className="mb-1 block text-sm font-medium">Organization or namespace</label>
            <input
              aria-label="Organization or namespace"
              value={orgOwner}
              onChange={(e) => setOrgOwner(e.target.value)}
              placeholder="e.g. my-org or private"
              required
              className="ui-field"
            />
          </div>
          <div>
            <label className="mb-1 block text-sm font-medium">Provider</label>
            <select
              aria-label="Provider"
              value={orgProvider}
              onChange={(e) => setOrgProvider(e.target.value as "github" | "artifacts" | "git")}
              className="ui-field"
            >
              <option value="github">GitHub</option>
              <option value="artifacts">Cloudflare Artifacts</option>
              <option value="git">Generic Git Host (GitLab, Forgejo, HTTPS)</option>
            </select>
          </div>
          {orgProvider === "git" && (
            <div>
              <label className="mb-1 block text-sm font-medium">Base URL</label>
              <input
                aria-label="Base URL"
                value={orgBaseUrl}
                onChange={(e) => setOrgBaseUrl(e.target.value)}
                placeholder="https://gitlab.com or https://git.example.com"
                required
                className="ui-field"
              />
            </div>
          )}
          <div>
            <label className="mb-1 block text-sm font-medium">
              Access secret · {secretCount} available
            </label>
            <select
              aria-label="Authentication secret"
              value={orgSecret}
              onChange={(e) => setOrgSecret(e.target.value)}
              className="ui-field"
            >
              <option value="">
                {orgProvider === "artifacts"
                  ? "Default (CLOUDFLARE_API_TOKEN / CLOUDFLARE_API_KEY)"
                  : "None (public repos only)"}
              </option>
              {secretNames.map((name) => (
                <option key={name} value={name}>
                  {name}
                </option>
              ))}
            </select>
          </div>
          {addOrgMut.isError && <p role="alert" className="text-xs text-red-700">Could not connect this account. Check its name and credentials and retry.</p>}
          <div className="flex justify-end gap-2">
            <button
              type="button"
              disabled={addOrgMut.isPending}
              onClick={onClose}
              className="ui-secondary"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={!orgOwner.trim() || addOrgMut.isPending}
              className="ui-primary"
            >
              Connect
            </button>
          </div>
        </div>
      </form>
    </Dialog>
  );
}

interface AddRepoModalProps {
  secretNames: string[];
  secretCount: number;
  onClose: () => void;
  onFlash: (message: string) => void;
}

function AddRepoModal({ secretNames, secretCount, onClose, onFlash }: AddRepoModalProps) {
  const qc = useQueryClient();
  const [cloneUrl, setCloneUrl] = useState("");
  const address = cloneUrl.trim();
  const validCloneUrl = /^https:\/\/[^\s/]+\/\S+$/i.test(address) && URL.canParse(address) && new URL(address).pathname !== "/";
  const [provider, setProvider] = useState<"" | "github" | "artifacts" | "git">("");
  const [defaultBranch, setDefaultBranch] = useState("main");
  const [secretName, setSecretName] = useState("");

  const addRepoMut = useMutation({
    mutationFn: async () => {
      const { data, error } = await api.POST("/api/v1/repos", {
        body: {
          clone_url: cloneUrl.trim(),
          provider: provider || undefined,
          default_branch: defaultBranch.trim() || "main",
          secret_name: secretName.trim(),
        },
      });
      if (error || !data) throw new Error("Failed to register repository");
      return data;
    },
    onSuccess: (repo) => {
      qc.invalidateQueries({ queryKey: ["v1", "repos"] });
      onClose();
      onFlash(`Added ${repo.ref}`);
    },
  });

  return (
    <Dialog title="Add remote repository" onClose={onClose} busy={addRepoMut.isPending}>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (validCloneUrl && !addRepoMut.isPending) addRepoMut.mutate();
        }}
      >
        <div className="flex flex-col gap-4">
          <div>
            <label className="mb-1 block text-sm font-medium">HTTPS Clone URL</label>
            <input
              type="url"
              aria-invalid={!!address && !validCloneUrl}
              aria-describedby="clone-url-feedback"
              aria-label="HTTPS Clone URL"
              value={cloneUrl}
              onChange={(e) => setCloneUrl(e.target.value)}
              placeholder="https://git.example.com/team/app.git"
              required
              className="ui-field"
            />
            <p id="clone-url-feedback" aria-live="polite" className="mt-1 text-sm text-red-700">
              {address && !validCloneUrl && "Enter an HTTPS URL with a repository path, such as https://git.example.com/team/app.git"}
            </p>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-sm font-medium">Provider</label>
              <select
                aria-label="Provider"
                value={provider}
                onChange={(e) => setProvider(e.target.value as "" | "github" | "artifacts" | "git")}
                className="ui-field"
              >
                <option value="">Auto-detect</option>
                <option value="git">Generic Git (HTTPS)</option>
                <option value="artifacts">Cloudflare Artifacts</option>
                <option value="github">GitHub</option>
              </select>
            </div>
            <div>
              <label className="mb-1 block text-sm font-medium">Default Branch</label>
              <input
                aria-label="Default Branch"
                value={defaultBranch}
                onChange={(e) => setDefaultBranch(e.target.value)}
                placeholder="main"
                className="ui-field"
              />
            </div>
          </div>
          <div>
            <label className="mb-1 block text-sm font-medium">
              Access secret · {secretCount} available
            </label>
            <select
              aria-label="Authentication secret"
              value={secretName}
              onChange={(e) => setSecretName(e.target.value)}
              className="ui-field"
            >
              <option value="">None (public or inherit org/Cloudflare auth)</option>
              {secretNames.map((name) => (
                <option key={name} value={name}>
                  {name}
                </option>
              ))}
            </select>
          </div>
          {addRepoMut.isError && <p role="alert" className="text-xs text-red-700">Could not add this repository. Check the URL and credentials and retry.</p>}
          <div className="flex justify-end gap-2">
            <button
              type="button"
              disabled={addRepoMut.isPending}
              onClick={onClose}
              className="ui-secondary"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={!validCloneUrl || addRepoMut.isPending}
              className="ui-primary"
            >
              Add Repo
            </button>
          </div>
        </div>
      </form>
    </Dialog>
  );
}

type Pull = components["schemas"]["PullRequestView"];

function updatedAgo(timestamp: string) {
  const minutes = Math.floor((Date.now() - Date.parse(timestamp)) / 60000);
  if (!Number.isFinite(minutes)) return "";
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${minutes}m ago`;
  if (minutes < 1440) return `${Math.floor(minutes / 60)}h ago`;
  return `${Math.floor(minutes / 1440)}d ago`;
}

function PullRow({ pull, openRepo }: { pull: Pull; openRepo?: () => void }) {
  const name = pull.owner && pull.repo_name ? `${pull.owner}/${pull.repo_name}` : pull.repo;
  const branches = [pull.head, pull.base].filter(Boolean).join(" → ");
  return (
    <div className="ui-row gap-2">
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-baseline gap-2">
          <span className="shrink-0 font-mono text-xs text-zinc-500">#{pull.number}</span>
          <a className="min-w-0 font-medium text-foreground hover:underline" href={pull.html_url} target="_blank" rel="noopener noreferrer">
            {pull.title}
          </a>
          <span className={pull.draft
            ? "ui-pill shrink-0 bg-zinc-100 text-zinc-600"
            : "ui-pill shrink-0 bg-emerald-50 text-emerald-700 dark:bg-emerald-950 dark:text-emerald-300"}>
            {pull.draft ? "Draft" : "Open"}
          </span>
        </div>
        <div className="ui-meta mt-1.5 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-zinc-600">
          {openRepo
            ? <button className="max-w-full truncate hover:underline" onClick={openRepo}>{name}</button>
            : <span className="max-w-full truncate">{name}</span>}
          {branches && <span title={branches} className="ui-pill max-w-full bg-zinc-100 font-mono text-zinc-600">
            <span className="max-w-64 truncate">{branches}</span>
          </span>}
          {pull.author && <span className="max-w-full truncate">@{pull.author}</span>}
          {pull.comments > 0 && <span className="inline-flex items-center gap-1" aria-label={`${pull.comments} comments`}>
            <MessageSquare size={13} />{pull.comments}
          </span>}
          <time dateTime={pull.updated_at} title={pull.updated_at}>{updatedAgo(pull.updated_at)}</time>
        </div>
      </div>
      <a className="ui-icon text-zinc-500 hover:bg-zinc-100" aria-label={`Open pull request #${pull.number} on GitHub`}
        href={pull.html_url} target="_blank" rel="noopener noreferrer"><ExternalLink size={16} /></a>
    </div>
  );
}

interface RepoTabsProps {
  repo?: GitRepository;
  repos: GitRepository[];
  onOpen: (repo: GitRepository) => void;
  view?: string;
  onView?: (view: string) => void;
  children: ReactNode;
}

function RepoTabs({ repo, repos, onOpen, view, onView, children }: RepoTabsProps) {
  const [showPulls, setShowPulls] = useState(false);
  const [search, setSearch] = useState("");
  const supported = !repo || repo.provider === "github";
  const pulls = useQuery({
    queryKey: ["v1", "pulls", repo?.ref ?? "all"],
    enabled: supported,
    refetchInterval: 60000,
    retry: 1,
    queryFn: async () => {
      const { data, error } = repo
        ? await api.GET("/api/v1/repos/{owner}/{repo}/pulls", {
            params: { path: { owner: repo.owner, repo: repo.name } },
          })
        : await api.GET("/api/v1/pulls");
      if (error || !data) throw new Error("Could not load pull requests");
      return (data.pulls ?? []).filter(pull => pull.state === "open");
    },
  });
  const term = search.trim().toLowerCase();
  const results = pulls.data?.filter(pull =>
    `#${pull.number} ${pull.title} ${pull.repo} ${pull.head} ${pull.base} @${pull.author}`.toLowerCase().includes(term)
  );
  const segment = "min-w-0 rounded-md px-3 py-2 text-sm font-medium aria-pressed:bg-background aria-pressed:text-foreground aria-pressed:shadow-xs";
  return (
    <>
      <div className="workspace-body shrink-0 pb-5">
        <div role="group" aria-label="Repository view" className="inline-flex max-w-full flex-wrap gap-1 rounded-lg bg-zinc-100 p-1 text-zinc-600">
          <button className={segment} aria-pressed={!showPulls && view !== "history"} onClick={() => { setShowPulls(false); onView?.(""); }}>{repo ? "Files" : "Repositories"}</button>
          {repo && <button className={segment} aria-pressed={!showPulls && view === "history"} onClick={() => { setShowPulls(false); onView?.("history"); }}>History</button>}
          {supported && <button className={segment} aria-pressed={showPulls} onClick={() => setShowPulls(true)}>
            Pull requests{pulls.data && <span className="ml-2 text-xs text-zinc-500 tabular-nums">{pulls.data.length}</span>}
          </button>}
        </div>
      </div>
      {showPulls ? (
        <div className="min-h-0 min-w-0 flex-1 overflow-y-auto">
          <section className="workspace-body">
            <div className="mb-3 flex min-w-0 flex-wrap items-center justify-between gap-3">
              <h2 className="ui-section-title">Open pull requests</h2>
              <div className="flex w-full min-w-0 max-w-full items-center gap-2 sm:w-auto">
                <input type="search" className="ui-field sm:w-60" aria-label="Search pull requests" placeholder="Search pull requests"
                  value={search} onChange={event => setSearch(event.target.value)} />
                <button className="ui-secondary shrink-0" disabled={pulls.isFetching} onClick={() => void pulls.refetch()}>
                  <RotateCcw size={15} className={pulls.isFetching ? "animate-spin" : ""} />Refresh
                </button>
              </div>
            </div>
            <div className="ui-list">
              {pulls.isLoading ? <LoadingState label="Loading pull requests..." />
                : pulls.isError ? <EmptyState title="Could not load pull requests" action={
                  <button className="ui-secondary" onClick={() => void pulls.refetch()}>Retry</button>
                } />
                : !results?.length ? <EmptyState title={term ? "No matching pull requests" : "No open pull requests"} />
                : results.map(pull => {
                  const target = repos.find(r => r.provider === "github" && r.owner === pull.owner && r.name === pull.repo_name);
                  return <PullRow key={pull.html_url} pull={pull} openRepo={target ? () => {
                    setShowPulls(false);
                    onOpen(target);
                  } : undefined} />;
                })}
            </div>
          </section>
        </div>
      ) : children}
    </>
  );
}

export function ReposView({
  location, onNavigate,
  orgs,
  repos,
  secretNames,
  secretCount,
  onSpawnAgentOnRepo,
  onFlash,
}: ReposViewProps) {
  const qc = useQueryClient();
  const demo = useDemo();
  const [repoListSearch, setRepoListSearch] = useState("");
  const [repoOrgFilter, setRepoOrgFilter] = useState("all");
  const selectedRepo = repos.find(repo => repo.ref === location.ref);
  const branch = location.branch || selectedRepo?.default_branch;
  const [repoFilter, setRepoFilter] = useState("");
  const [repoExpanded, setRepoExpanded] = useState<Record<string, boolean>>({});
  const [newOrgOpen, setNewOrgOpen] = useState(false);
  const [addRepoOpen, setAddRepoOpen] = useState(false);

  const repoOrgs = useMemo(() => {
    const set = new Set<string>();
    for (const o of orgs) {
      if (o.owner) set.add(o.owner);
    }
    for (const r of repos) {
      if (r.owner) set.add(r.owner);
    }
    return Array.from(set).sort((a, b) => a.localeCompare(b));
  }, [orgs, repos]);

  const configReposQ = useQuery({
    queryKey: ["v1", "agent-config-repos"],
    enabled: !demoMode,
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/agent-config/repos");
      if (error || !data) throw new Error("Could not load config repositories");
      return data.repositories ?? [];
    },
  });
  const configRefs = useMemo(() => (configReposQ.data ?? []).map(repo => repo.ref), [configReposQ.data]);

  const filteredReposList = useMemo(() => {
    const rank = (ref: string) => (configRefs.includes(ref) ? configRefs.indexOf(ref) : configRefs.length);
    const q = repoListSearch.trim().toLowerCase();
    return repos.filter((r) => {
      const okOrg = repoOrgFilter === "all" || r.owner === repoOrgFilter;
      const okQ = !q || `${r.provider}:${r.owner}/${r.name}`.toLowerCase().includes(q);
      return okOrg && okQ;
    }).sort((a, b) => rank(a.ref) - rank(b.ref));
  }, [repos, repoListSearch, repoOrgFilter, configRefs]);

  const repoTreeQ = useQuery({
    queryKey: ["v1", "repo-tree", selectedRepo?.owner, selectedRepo?.name, branch],
    enabled: Boolean(selectedRepo),
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/repos/{owner}/{repo}/tree", {
        params: {
          path: { owner: selectedRepo!.owner, repo: selectedRepo!.name },
          query: { branch },
        },
      });
      if (error || !data) throw new Error("Could not load repository files");
      return data.entries ?? [];
    },
  });

  const files = repoTreeQ.data?.filter(entry => entry.type === "file") ?? [];
  const inFolder = location.path ? files.filter(entry => entry.path.startsWith(location.path + "/")) : [];
  const repoFilePath = files.find(entry => entry.path === location.path)?.path
    || inFolder.find(entry => entry.path.toLowerCase() === location.path.toLowerCase() + "/readme.md")?.path
    || inFolder.find(entry => !entry.path.slice(location.path.length + 1).includes("/"))?.path
    || inFolder[0]?.path
    || files.find(entry => entry.path.toLowerCase() === "readme.md")?.path || files[0]?.path;
  const selectedFile = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    selectedFile.current?.scrollIntoView({ block: "nearest" });
  }, [repoFilePath, location.view]);
  const repoFileQ = useQuery({
    queryKey: ["v1", "repo-file", selectedRepo?.owner, selectedRepo?.name, branch, repoFilePath],
    enabled: Boolean(selectedRepo && repoFilePath && location.view !== "history"),
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/repos/{owner}/{repo}/file", {
        params: {
          path: { owner: selectedRepo!.owner, repo: selectedRepo!.name },
          query: { path: repoFilePath!, branch },
        },
      });
      if (error || !data) throw new Error("Could not load file");
      return data;
    },
  });

  const syncOrgReposMut = useMutation({
    mutationFn: async (owner: string) => {
      if (demoMode) {
        const existing = repos.filter(repo => repo.owner === owner);
        if (!existing.length) {
          const sample = { owner, name: "shop", ref: "github:" + owner + "/shop", provider: "github", default_branch: "main", clone_url: "", secret_name: "", updated_at: new Date().toISOString() };
          demo.setPreviewData(data => ({ ...data, repos: [...data.repos, sample] }));
        }
        return { owner, synced: existing.length || 1 };
      }
      const { data, error } = await api.POST("/api/v1/git/orgs/{owner}/sync", {
        params: { path: { owner } },
      });
      if (error || !data) throw new Error("Failed to sync repos");
      return data;
    },
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["v1", "repos"] });
      onFlash(`Synced ${res.synced} ${res.synced === 1 ? "repository" : "repositories"} from ${res.owner}`);
    },
  });

  const repoTreeRoot = useMemo(
    () => buildRepoTree(repoTreeQ.data ?? [], repoFilter),
    [repoTreeQ.data, repoFilter]
  );

  const renderRepoTreeNode = (node: RepoTreeNode, prefix: string, depth: number) => {
    const folderNames = Object.keys(node.folders).sort();
    const sortedFiles = [...node.files].sort((a, b) => a.name.localeCompare(b.name));
    const filtering = repoFilter.trim().length > 0;
    return (
      <div>
        {folderNames.map((name) => {
          const full = prefix ? `${prefix}/${name}` : name;
          const isOpen = filtering || (repoExpanded[full] ?? Boolean(location.path === full || repoFilePath?.startsWith(full + "/")));
          return (
            <div key={full}>
              <button
                type="button"
                onClick={() => setRepoExpanded((m) => ({ ...m, [full]: !isOpen }))}
                style={{ paddingLeft: `${10 + depth * 14}px` }}
                className="flex min-h-10 w-full items-center gap-2 pr-3 text-left text-sm font-semibold text-zinc-800 hover:bg-zinc-100"
              >
                {isOpen ? (
                  <ChevronDown className="h-3.5 w-3.5 shrink-0 text-zinc-400" />
                ) : (
                  <ChevronRight className="h-3.5 w-3.5 shrink-0 text-zinc-400" />
                )}
                <Folder className="h-3.5 w-3.5 shrink-0 text-zinc-500" />
                <span className="truncate font-mono">{name}</span>
              </button>
              {isOpen && renderRepoTreeNode(node.folders[name], full, depth + 1)}
            </div>
          );
        })}
        {sortedFiles.map((f) => {
          const isSelected = repoFilePath === f.path;
          return (
            <button
              key={f.path}
              ref={isSelected ? selectedFile : undefined}
              type="button"
              onClick={() => onNavigate({ ...location, path: f.path })}
              style={{ paddingLeft: `${26 + depth * 14}px` }}
              className={`flex min-h-10 w-full items-center gap-2 pr-3 text-left text-sm ${
                isSelected ? "bg-zinc-900 font-semibold text-white" : "text-zinc-700 hover:bg-zinc-100 hover:text-zinc-950"
              }`}
            >
              <FileText className={`h-3.5 w-3.5 shrink-0 ${isSelected ? "text-zinc-300" : "text-zinc-400"}`} />
              <span className="truncate font-mono">{f.name}</span>
            </button>
          );
        })}
      </div>
    );
  };

  const openRepo = (repo: GitRepository) => {
    onNavigate({ ref: repo.ref, branch: repo.default_branch, path: "", view: "", commit: "" });
    setRepoFilter("");
    setRepoExpanded({});
  };

  if (selectedRepo) {
    return (
      <>
        <PageHeader
          title={selectedRepo.owner + "/" + selectedRepo.name}
          subtitle={branch + " · " + selectedRepo.provider}
          actions={<>
            <button className="ui-secondary" onClick={() => onNavigate({ ref: "", branch: "", path: "", view: "", commit: "" })}><ArrowLeft size={16} />Repositories</button>
            <button className="ui-primary" onClick={() => onSpawnAgentOnRepo(selectedRepo.ref, selectedRepo.name + "-agent")}>
              <Bot size={17} />New agent
            </button>
          </>}
        />
        <RepoTabs key={selectedRepo.ref} repo={selectedRepo} repos={repos} onOpen={openRepo} view={location.view}
          onView={view => onNavigate({ ...location, view, commit: "", path: view === "history" ? "" : location.path })}>
          {location.view === "history" ? (
            <RepoHistory owner={selectedRepo.owner} repo={selectedRepo.name} branch={branch} path={location.path} commit={location.commit}
              onSelect={commit => onNavigate({ ...location, commit })}
              onPath={path => onNavigate({ ...location, path, commit: "" })} />
          ) : <div className="workspace-split flex-col lg:flex-row">
            <div className="workspace-pane max-lg:max-h-52 max-lg:w-full max-lg:border-b max-lg:border-r-0">
              {(files.length > 1 || repoFilter) && (
                <div className="p-3">
                  <input aria-label="Filter files" value={repoFilter} onChange={event => setRepoFilter(event.target.value)}
                    placeholder="Find a file" className="ui-field" />
                </div>
              )}
              <div className="min-h-0 overflow-y-auto py-2">
                {repoTreeQ.isLoading ? (
                  <LoadingState label="Loading tree..." className="py-6" />
                ) : repoTreeQ.isError ? (
                  <EmptyState title="Could not load files" className="py-4" action={<button className="underline" onClick={() => void repoTreeQ.refetch()}>Retry</button>} />
                ) : !repoTreeRoot.files.length && !Object.keys(repoTreeRoot.folders).length ? (
                  <EmptyState title={repoFilter.trim() ? "No matching files" : "This repository has no files"} className="py-4" />
                ) : (
                  renderRepoTreeNode(repoTreeRoot, "", 0)
                )}
              </div>
            </div>
            <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-white [overflow-wrap:anywhere]">
              {!repoFilePath ? (
                <EmptyState
                  icon={<FileText className="h-4 w-4" />}
                  title={repoTreeQ.isLoading ? "Loading files…" : "No file selected"}
                />
              ) : repoFileQ.isLoading ? (
                <LoadingState label={`Loading ${repoFilePath}...`} />
              ) : repoFileQ.data ? (
                <>
                  <div className="flex shrink-0 items-center justify-between gap-3 border-b border-zinc-200 bg-zinc-50 px-5 py-2 font-mono text-[13px]">
                    <span className="min-w-0 truncate font-medium text-zinc-950">{repoFileQ.data.path}</span>
                    <div className="flex shrink-0 items-center gap-2.5 text-zinc-500">
                      {languageLabel(languageFromPath(repoFileQ.data.path)) && (
                        <span className="ui-pill font-mono text-[11px]">
                          {languageLabel(languageFromPath(repoFileQ.data.path))}
                        </span>
                      )}
                      <span className="max-sm:hidden">{repoFileQ.data.size.toLocaleString()} bytes</span>
                      <button type="button" className="ui-icon" aria-label="File history" title="File history"
                        onClick={() => onNavigate({ ...location, view: "history", path: repoFileQ.data.path, commit: "" })}><History size={15} /></button>
                      <CopyCodeButton code={repoFileQ.data.content} />
                    </div>
                  </div>
                  {/\.(md|mdx)$/i.test(repoFileQ.data.path) ? (
                    <div className="flex-1 overflow-auto p-5">
                      <article className="max-w-3xl text-sm leading-7 text-zinc-800">
                        <MessageResponse mode="static">{repoFileQ.data.content}</MessageResponse>
                      </article>
                    </div>
                  ) : (
                    <div className="flex-1 overflow-auto">
                      <CodeViewer code={repoFileQ.data.content} path={repoFileQ.data.path} />
                    </div>
                  )}
                </>
              ) : (
                <EmptyState title="Unable to load file" action={<button className="underline" onClick={() => void repoFileQ.refetch()}>Retry</button>} />
              )}
            </div>
          </div>}
        </RepoTabs>
      </>
    );
  }

  return (
    <>
      <PageHeader
        title="Repositories"
        subtitle="Browse code or start an agent in a GitHub, Cloudflare Artifacts, or generic Git repository."
        actions={
          <div className="flex items-center gap-2">
            <button className="ui-secondary" onClick={() => setAddRepoOpen(true)}><Link2 size={16} />Add repo URL</button>
            <button className="ui-primary" onClick={() => setNewOrgOpen(true)}><Plus size={17} />Connect account</button>
          </div>
        }
      />
      <RepoTabs repos={repos} onOpen={openRepo}>
        <div className="min-h-0 flex-1 overflow-y-auto">
          <div className="workspace-body space-y-8">
            {repos.length > 0 ? (
              <section>
                <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
                  <h2 className="ui-section-title">Available repositories <span className="ui-meta">{repos.length}</span></h2>
                  {(repos.length > 1 || repoListSearch || repoOrgFilter !== "all") && (
                    <div className="flex min-w-0 flex-wrap gap-2">
                      {repoOrgs.length > 1 && <select aria-label="Account" className="ui-field sm:w-44" value={repoOrgFilter} onChange={e => setRepoOrgFilter(e.target.value)}>
                        <option value="all">All accounts</option>
                        {repoOrgs.map(owner => <option key={owner} value={owner}>{owner}</option>)}
                      </select>}
                      <input aria-label="Search repositories" className="ui-field sm:w-52" placeholder="Search repositories" value={repoListSearch} onChange={e => setRepoListSearch(e.target.value)} />
                    </div>
                  )}
                </div>
                <div className="ui-list">
                  {!filteredReposList.length && <EmptyState title="No matching repositories" action={<button className="ui-secondary" onClick={() => { setRepoListSearch(""); setRepoOrgFilter("all"); }}>Clear filters</button>} />}
                  {filteredReposList.map(repo => (
                    <button key={repo.ref} className="ui-row w-full text-left hover:bg-zinc-50" onClick={() => openRepo(repo)}>
                      <BookOpen size={18} className="shrink-0 text-zinc-600" />
                      <span className="min-w-0 flex-1">
                        <span className="font-medium">{repo.owner}/{repo.name}</span>
                        {configRefs.includes(repo.ref) && <span className="ui-pill ml-2">Agent config</span>}
                        <span className="ui-meta mt-1 flex items-center gap-1.5"><GitBranch size={14} />{repo.default_branch} · {repo.provider === "github" ? "GitHub" : repo.provider === "artifacts" ? "Cloudflare Artifacts" : repo.provider}</span>
                      </span>
                      <span className="ui-meta hidden sm:inline">Browse files</span>
                      <ChevronRight size={17} className="shrink-0 text-zinc-500" />
                    </button>
                  ))}
                </div>
              </section>
            ) : <EmptyState title="No repositories yet" description={orgs.length ? "Sync a connected account to load its repositories, or add a remote repo URL." : "Connect a GitHub, Cloudflare Artifacts, or generic Git account, or add a repo URL."} />}
            {!!orgs.length && (
              <section>
                <h2 className="ui-section-title mb-3">Connected accounts <span className="ui-meta">{orgs.length}</span></h2>
                <div className="ui-list">
                  {orgs.map(org => (
                    <div className="ui-row" key={org.owner}>
                      <UserRound size={18} className="shrink-0 text-zinc-600" />
                      <div className="min-w-0 flex-1">
                        <p className="font-medium">{org.owner}</p>
                        <p className="ui-meta mt-1">
                          {org.provider === "github" ? "GitHub" : org.provider === "artifacts" ? "Cloudflare Artifacts" : "Generic Git"}
                          {org.secret_name && " · " + org.secret_name}
                          {org.base_url && " · " + org.base_url}
                        </p>
                        {syncOrgReposMut.isError && syncOrgReposMut.variables === org.owner && <p role="alert" className="text-sm text-red-700">Sync failed. Check access and retry.</p>}
                      </div>
                      {(org.provider === "github" || org.provider === "artifacts") && <button className="ui-secondary" disabled={syncOrgReposMut.isPending} onClick={() => syncOrgReposMut.mutate(org.owner)}>
                        <RotateCcw size={15} />{syncOrgReposMut.isPending && syncOrgReposMut.variables === org.owner ? "Syncing…" : "Sync"}
                      </button>}
                    </div>
                  ))}
                </div>
              </section>
            )}
          </div>
        </div>
      </RepoTabs>
      {newOrgOpen && (
        <ConnectOrgModal
          secretNames={secretNames}
          secretCount={secretCount ?? secretNames.length}
          onClose={() => setNewOrgOpen(false)}
          onFlash={onFlash}
        />
      )}
      {addRepoOpen && (
        <AddRepoModal
          secretNames={secretNames}
          secretCount={secretCount ?? secretNames.length}
          onClose={() => setAddRepoOpen(false)}
          onFlash={onFlash}
        />
      )}
    </>
  );
}
