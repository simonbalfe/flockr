import { useState } from "react";
import { AlertCircle, CheckCircle2, ChevronDown, ChevronRight, GitBranch, Loader2 } from "lucide-react";
import type { LiveSubagentRun } from "../lib/flockr-helpers";
import { MessageResponse } from "./ai-elements/message";

function formatDuration(ms?: number): string {
  if (!ms || ms <= 0) return "";
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

export function SubagentCard({ run }: { run: LiveSubagentRun }) {
  const [open, setOpen] = useState(false);
  const runningStep = run.steps.find((s) => s.status === "running");
  const dur = formatDuration(run.durationMs);

  return (
    <div className="rounded-lg border border-zinc-200 bg-zinc-50/70 text-xs">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left hover:bg-zinc-100/70"
      >
        <span className="flex min-w-0 items-center gap-2">
          {open ? (
            <ChevronDown className="size-3.5 shrink-0 text-zinc-400" />
          ) : (
            <ChevronRight className="size-3.5 shrink-0 text-zinc-400" />
          )}
          {run.status === "running" ? (
            <Loader2 className="size-3.5 shrink-0 animate-spin text-zinc-600" />
          ) : run.status === "error" ? (
            <AlertCircle className="size-3.5 shrink-0 text-red-600" />
          ) : (
            <CheckCircle2 className="size-3.5 shrink-0 text-emerald-600" />
          )}
          <GitBranch className="size-3.5 shrink-0 text-zinc-400" />
          <span className="font-semibold text-zinc-900">Subagent</span>
          <span className="truncate rounded bg-zinc-200/80 px-1.5 py-0.5 font-mono text-[11px] text-zinc-800">
            {run.role}
          </span>
          {run.status === "running" && runningStep && (
            <span className="truncate text-zinc-500">· {runningStep.name}</span>
          )}
        </span>
        <span className="shrink-0 font-mono text-[11px] text-zinc-500">
          {run.steps.length} {run.steps.length === 1 ? "tool" : "tools"}
          {dur ? ` · ${dur}` : ""}
        </span>
      </button>

      {open && (
        <div className="space-y-2.5 border-t border-zinc-200 bg-white px-3 py-2.5">
          {run.prompt && (
            <div>
              <div className="mb-1 text-[11px] font-semibold uppercase tracking-wider text-zinc-400">
                Task
              </div>
              <div className="max-h-28 overflow-y-auto whitespace-pre-wrap rounded border border-zinc-200 bg-zinc-50 px-2.5 py-1.5 font-mono text-[11px] text-zinc-700">
                {run.prompt}
              </div>
            </div>
          )}

          {run.steps.length > 0 && (
            <div>
              <div className="mb-1 text-[11px] font-semibold uppercase tracking-wider text-zinc-400">
                Steps ({run.steps.length})
              </div>
              <div className="flex flex-wrap gap-1.5">
                {run.steps.map((st) => (
                  <span
                    key={st.id}
                    className={`inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[11px] ${
                      st.status === "error"
                        ? "border-red-200 bg-red-50 text-red-700"
                        : st.status === "running"
                          ? "border-zinc-300 bg-zinc-100 text-zinc-800"
                          : "border-zinc-200 bg-zinc-50 text-zinc-600"
                    }`}
                  >
                    {st.status === "running" && <Loader2 className="size-2.5 animate-spin" />}
                    {st.name}
                    {st.durationMs ? ` ${formatDuration(st.durationMs)}` : ""}
                  </span>
                ))}
              </div>
            </div>
          )}

          {run.reply && (
            <div>
              <div className="mb-1 text-[11px] font-semibold uppercase tracking-wider text-zinc-400">
                Result
              </div>
              <div className="max-h-48 overflow-y-auto rounded border border-zinc-200 bg-zinc-50 px-2.5 py-1.5 text-xs leading-relaxed text-zinc-800">
                <MessageResponse mode="static">{run.reply}</MessageResponse>
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
