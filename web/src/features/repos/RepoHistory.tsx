import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { ArrowLeft, FileText, X } from "lucide-react";
import { api } from "../../api/v1";
import type { components } from "../../api/schema.gen";
import { EmptyState, LoadingState } from "../../components/app-kit";

type CommitFile = components["schemas"]["RepoCommitFile"];

const pageSize = 30;

function when(iso: string) {
  const date = new Date(iso);
  return Number.isNaN(date.valueOf()) ? "" : date.toLocaleString(undefined, { day: "numeric", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit" });
}

function lineTone(line: string) {
  if (line.startsWith("+")) return "bg-emerald-50 text-emerald-900";
  if (line.startsWith("-")) return "bg-red-50 text-red-900";
  if (line.startsWith("@@")) return "bg-zinc-100 text-zinc-500";
  return "text-zinc-700";
}

function FileDiff({ file, open, onHistory }: { file: CommitFile; open: boolean; onHistory: () => void }) {
  return (
    <details open={open} className="overflow-hidden rounded-lg border border-zinc-200">
      <summary className="flex min-h-11 items-center gap-2 bg-zinc-50 px-3 py-2">
        <span className="min-w-0 flex-1 break-all font-mono text-[13px] font-medium">
          {file.old_path ? file.old_path + " → " : ""}{file.path}
        </span>
        {!file.binary && <span className="shrink-0 font-mono text-xs tabular-nums">
          <span className="text-emerald-700">+{file.additions}</span> <span className="text-red-700">−{file.deletions}</span>
        </span>}
        <button type="button" className="ui-icon" title="History of this file" aria-label={"History of " + file.path}
          onClick={event => { event.preventDefault(); onHistory(); }}><FileText size={15} /></button>
      </summary>
      {file.binary ? <p className="ui-meta p-3">Binary file, no text diff.</p>
        : file.truncated ? <p className="ui-meta p-3">Diff too large to show.</p>
        : !file.patch ? <p className="ui-meta p-3">No line changes.</p>
        : <pre className="border-t border-zinc-200 py-1 font-mono text-xs leading-5">
          {file.patch.split("\n").map((line, index) => (
            <div key={index} className={"whitespace-pre-wrap break-all px-3 " + lineTone(line)}>{line || " "}</div>
          ))}
        </pre>}
    </details>
  );
}

interface RepoHistoryProps {
  owner: string;
  repo: string;
  branch?: string;
  path: string;
  commit: string;
  onSelect: (commit: string) => void;
  onPath: (path: string) => void;
}

export function RepoHistory({ owner, repo, branch, path, commit, onSelect, onPath }: RepoHistoryProps) {
  const commits = useInfiniteQuery({
    queryKey: ["v1", "repo-commits", owner, repo, branch, path],
    initialPageParam: 0,
    queryFn: async ({ pageParam }) => {
      const { data, error } = await api.GET("/api/v1/repos/{owner}/{repo}/commits", {
        params: { path: { owner, repo }, query: { branch, path: path || undefined, skip: pageParam, limit: pageSize } },
      });
      if (error || !data) throw new Error("Could not load history");
      return data;
    },
    getNextPageParam: (last, pages) => (last.has_more ? pages.length * pageSize : undefined),
  });
  const list = commits.data?.pages.flatMap(page => page.commits ?? []) ?? [];
  const sha = commit || list[0]?.sha || "";
  const detail = useQuery({
    queryKey: ["v1", "repo-commit", owner, repo, sha],
    enabled: Boolean(sha),
    staleTime: Infinity,
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/repos/{owner}/{repo}/commits/{sha}", {
        params: { path: { owner, repo, sha } },
      });
      if (error || !data) throw new Error("Could not load commit");
      return data;
    },
  });
  const inPath = (file: CommitFile) => Boolean(path) && (file.path === path || file.path.startsWith(path + "/"));
  const files = [...(detail.data?.files ?? [])].sort((a, b) => Number(inPath(b)) - Number(inPath(a)));

  return (
    <div className="workspace-split flex-col lg:flex-row">
      <div className={"workspace-pane max-lg:w-full max-lg:border-r-0 " + (commit ? "max-lg:hidden" : "max-lg:flex-1")}>
        {path && (
          <div className="flex items-center gap-2 border-b border-zinc-200 bg-zinc-50 py-1 pl-4 pr-2">
            <span className="min-w-0 flex-1 break-all font-mono text-[13px]">{path}</span>
            <button type="button" className="ui-icon" aria-label="Show all commits" title="Show all commits" onClick={() => onPath("")}><X size={15} /></button>
          </div>
        )}
        <div className="min-h-0 flex-1 overflow-y-auto">
          {commits.isLoading ? <LoadingState label="Loading history…" />
            : commits.isError ? <EmptyState title="Could not load history" action={<button className="underline" onClick={() => void commits.refetch()}>Retry</button>} />
            : !list.length ? <EmptyState title="No commits yet" />
            : <ul className="divide-y divide-zinc-200">
              {list.map(item => (
                <li key={item.sha}>
                  <button type="button" aria-current={item.sha === sha ? "true" : undefined} onClick={() => onSelect(item.sha)}
                    className="block w-full px-4 py-2.5 text-left hover:bg-zinc-50 lg:aria-[current=true]:bg-zinc-100">
                    <span className="line-clamp-2 break-words font-medium">{item.subject}</span>
                    <span className="ui-meta block">{item.author} · {when(item.date)}</span>
                  </button>
                </li>
              ))}
            </ul>}
          {commits.hasNextPage && (
            <div className="p-3"><button className="ui-secondary w-full" disabled={commits.isFetchingNextPage} onClick={() => void commits.fetchNextPage()}>
              {commits.isFetchingNextPage ? "Loading…" : "Older commits"}
            </button></div>
          )}
        </div>
      </div>
      <div className={"min-h-0 min-w-0 flex-1 overflow-y-auto bg-white " + (commit ? "" : "max-lg:hidden")}>
        {!sha ? null
          : detail.isLoading ? <LoadingState label="Loading diff…" />
          : !detail.data ? <EmptyState title="Could not load commit" action={<button className="underline" onClick={() => void detail.refetch()}>Retry</button>} />
          : <div className="space-y-4 p-4 lg:p-5">
            {commit && <button className="ui-secondary lg:hidden" onClick={() => onSelect("")}><ArrowLeft size={16} />Commits</button>}
            <header>
              <h2 className="ui-section-title">{detail.data.subject}</h2>
              <p className="ui-meta">{detail.data.author} · {when(detail.data.date)} · <span className="font-mono">{detail.data.sha.slice(0, 8)}</span></p>
              {detail.data.body && <p className="ui-meta mt-2 whitespace-pre-wrap">{detail.data.body}</p>}
            </header>
            {detail.data.history_start && <p className="ui-meta">Older history is not loaded, so this commit has no diff.</p>}
            {files.map((file, index) => (
              <FileDiff key={sha + file.path} file={file} open={inPath(file) || (!path && index < 10)} onHistory={() => onPath(file.path)} />
            ))}
            {!!detail.data.hidden_files && <p className="ui-meta">{detail.data.hidden_files} more files not shown.</p>}
          </div>}
      </div>
    </div>
  );
}
