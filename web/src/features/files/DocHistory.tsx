import { useMemo, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { RotateCcw } from "lucide-react";
import { api } from "../../api/v1";
import { EmptyState, LoadingState } from "../../components/app-kit";
import { Dialog } from "../../components/Dialog";
import { computeDiffLines, type CoreDoc, type DiffLine } from "../../lib/flockr-helpers";

const contextLines = 3;
const revisionLimit = 50;

export function Changes({ before, after }: { before: string; after: string }) {
  const rows = useMemo(() => {
    const lines = computeDiffLines(before, after);
    const near = new Set<number>();
    lines.forEach((line, index) => {
      if (line.kind === "same") return;
      for (let i = index - contextLines; i <= index + contextLines; i++) near.add(i);
    });
    const out: (DiffLine | null)[] = [];
    lines.forEach((line, index) => {
      if (near.has(index)) out.push(line);
      else if (out.length > 0 && out[out.length - 1] !== null) out.push(null);
    });
    if (out[out.length - 1] === null) out.pop();
    return out;
  }, [before, after]);

  if (rows.length === 0) return <p className="ui-meta p-4">The text is the same in both versions.</p>;
  const tone = {
    add: "bg-emerald-50 text-emerald-900",
    del: "bg-red-50 text-red-800",
    same: "text-zinc-600",
  };
  const sign = { add: "+ ", del: "- ", same: "  " };
  return (
    <div className="max-h-[60dvh] overflow-y-auto p-2 font-mono text-xs leading-5" tabIndex={0} role="region" aria-label="What changed">
      {rows.map((line, index) => line === null
        ? <div key={index} className="px-1.5 text-zinc-500">⋯</div>
        : <div key={index} className={`whitespace-pre-wrap px-1.5 ${tone[line.kind]}`}>{sign[line.kind]}{line.text}</div>)}
    </div>
  );
}

export function DocHistory({ doc, onRestored }: { doc: CoreDoc; onRestored: (doc: CoreDoc, from: number) => void }) {
  const qc = useQueryClient();
  const changesRef = useRef<HTMLElement>(null);
  const [picked, setPicked] = useState<{ from: number; to: number } | null>(null);
  const [restoring, setRestoring] = useState<number | null>(null);

  const query = useQuery({
    queryKey: ["v1", "revisions", doc.path, doc.version],
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/docs/revisions", { params: { query: { path: doc.path } } });
      if (error) throw new Error("Could not load history");
      return data?.revisions ?? [];
    },
  });

  const restore = useMutation({
    mutationFn: async (version: number) => {
      const { data, error } = await api.POST("/api/v1/docs/revert", { body: { path: doc.path, version, author: "simon" } });
      if (error || !data) {
        const detail = error && typeof error === "object" && "detail" in error && typeof error.detail === "string" && error.detail ? error.detail : "Failed to restore";
        throw new Error(detail);
      }
      return data;
    },
    onSuccess: async (restored, version) => {
      await qc.invalidateQueries({ queryKey: ["v1", "docs"] });
      void qc.invalidateQueries({ queryKey: ["v1", "docs-lint"] });
      void qc.invalidateQueries({ queryKey: ["v1", "revisions", doc.path] });
      setRestoring(null);
      setPicked(null);
      onRestored(restored, version);
    },
  });

  if (query.isLoading) return <LoadingState label="Loading versions..." />;
  if (query.isError) {
    return <EmptyState title="Could not load versions" action={<button type="button" className="ui-secondary" onClick={() => void query.refetch()}>Try again</button>} />;
  }
  const revisions = query.data ?? [];
  if (revisions.length === 0) return <EmptyState title="No earlier versions" description="Versions are kept from the next save." />;

  const byVersion = new Map(revisions.map((rev) => [rev.version, rev]));
  const range = picked ?? { from: (revisions[1] ?? revisions[0]).version, to: revisions[0].version };
  const from = byVersion.get(range.from);
  const to = byVersion.get(range.to);
  const picker = (label: string, value: number, choose: (version: number) => void) => (
    <label className="ui-meta flex items-center gap-2">
      {label}
      <select className="ui-field w-auto" value={value} onChange={(e) => choose(Number(e.target.value))}>
        {revisions.map((rev) => <option key={rev.id} value={rev.version}>v{rev.version}</option>)}
      </select>
    </label>
  );

  return (
    <div className="flex max-w-3xl flex-col gap-6">
      {revisions.length > 1 && (
        <section ref={changesRef} aria-label="Compare versions" className="scroll-mt-4 rounded-lg border border-zinc-200">
          <div className="flex flex-wrap items-center gap-3 border-b border-zinc-200 bg-zinc-50 px-3 py-2">
            {picker("Compare", range.from, (version) => setPicked({ ...range, from: version }))}
            {picker("with", range.to, (version) => setPicked({ ...range, to: version }))}
          </div>
          {from && to && <Changes before={from.body} after={to.body} />}
        </section>
      )}
      <ol className="ui-list border-b" aria-label="Versions">
        {revisions.map((rev, index) => {
          const older = revisions[index + 1];
          const when = new Date(rev.created_at);
          return (
            <li key={rev.id} className="ui-row flex-wrap justify-between gap-y-2">
              <div className="min-w-0 flex-1 basis-60">
                <p className="font-medium text-zinc-950">
                  <span className="ui-pill mr-2 tabular-nums">v{rev.version}</span>
                  {rev.message || "Saved"}
                </p>
                <p className="ui-meta mt-1">
                  {rev.author} · <time dateTime={rev.created_at}>{when.toLocaleString(undefined, { day: "numeric", month: "short", year: "numeric", hour: "numeric", minute: "2-digit" })}</time>
                  {rev.version === doc.version && " · Current"}
                </p>
              </div>
              <div className="flex gap-1">
                {older && (
                  <button type="button" className="ui-quiet" aria-label={`See what changed in v${rev.version}`} onClick={() => {
                    setPicked({ from: older.version, to: rev.version });
                    changesRef.current?.scrollIntoView({ block: "start" });
                  }}>See changes</button>
                )}
                {rev.version !== doc.version && (
                  <button type="button" className="ui-secondary" aria-label={`Restore v${rev.version}`} onClick={() => { restore.reset(); setRestoring(rev.version); }}>
                    <RotateCcw size={15} /> Restore
                  </button>
                )}
              </div>
            </li>
          );
        })}
      </ol>
      {revisions.length >= revisionLimit && <p className="ui-meta">Showing the newest {revisionLimit} versions.</p>}
      {restoring !== null && (
        <Dialog title={`Restore v${restoring}?`} busy={restore.isPending} onClose={() => setRestoring(null)}>
          <p>This saves the v{restoring} text of <span className="font-mono text-xs [overflow-wrap:anywhere]">{doc.path}</span> as v{doc.version + 1}. Agents use it straight away, and every version stays in the history.</p>
          {restore.isError && <p role="alert" className="mt-3 text-red-700">{restore.error.message || "Could not restore this version. Nothing was confirmed as changed. Try again."}</p>}
          <div className="mt-5 flex flex-wrap justify-end gap-2">
            <button type="button" className="ui-secondary" disabled={restore.isPending} onClick={() => setRestoring(null)}>Cancel</button>
            <button type="button" className="ui-primary" disabled={restore.isPending} onClick={() => restore.mutate(restoring)}>{restore.isPending ? "Restoring…" : `Restore v${restoring}`}</button>
          </div>
        </Dialog>
      )}
    </div>
  );
}
