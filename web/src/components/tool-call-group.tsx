import { ChevronDown, ChevronRight, Loader2 } from "lucide-react";
import { useState } from "react";
import { CodeBlock } from "./CodeBlock";

export type GroupedToolStep = {
  id: string;
  name: string;
  status: "running" | "done" | "error";
  durationMs?: number;
  input?: unknown;
  output?: unknown;
  errorText?: string;
};

type ToolCallGroupProps = {
  steps: GroupedToolStep[];
  active?: boolean;
};

function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

function formatPayload(val: unknown): string {
  if (val === undefined || val === null || val === "") return "";
  if (typeof val === "string") return val;
  try {
    return JSON.stringify(val, null, 2);
  } catch {
    return String(val);
  }
}

function isJsonLike(val: unknown, text: string): boolean {
  if (val !== null && typeof val === "object") return true;
  const trimmed = text.trim();
  return (trimmed.startsWith("{") && trimmed.endsWith("}")) || (trimmed.startsWith("[") && trimmed.endsWith("]"));
}

function summarizeStep(step: GroupedToolStep): string {
  if (step.name === "codemode_exec" && step.output && typeof step.output === "object") {
    const calls = (step.output as { calls?: unknown[] }).calls;
    if (Array.isArray(calls) && calls.length > 0) {
      return `${calls.length} nested calls`;
    }
  }
  if (step.input && typeof step.input === "object") {
    const obj = step.input as Record<string, unknown>;
    const hint = obj.path ?? obj.command ?? obj.query ?? obj.repo ?? obj.branch ?? obj.name;
    if (typeof hint === "string" && hint.trim()) {
      return hint.trim().slice(0, 72);
    }
  }
  return "";
}

export function ToolCallGroup({ steps, active = false }: ToolCallGroupProps) {
  const [open, setOpen] = useState(false);
  const [openStepIds, setOpenStepIds] = useState<Record<string, boolean>>({});

  if (steps.length === 0) return null;

  const runningCount = steps.filter((s) => s.status === "running").length;
  const errorCount = steps.filter((s) => s.status === "error").length;
  const totalMs = steps.reduce((acc, s) => acc + (s.durationMs ?? 0), 0);
  const isRunning = active || runningCount > 0;
  const latest = steps[steps.length - 1];

  const uniqueNames = Array.from(new Set(steps.map((s) => s.name)));
  const previewNames = uniqueNames.slice(0, 3).join(" · ") + (uniqueNames.length > 3 ? ` +${uniqueNames.length - 3}` : "");

  const label = isRunning
    ? `Running ${runningCount || steps.length} ${ (runningCount || steps.length) === 1 ? "tool" : "tools"}`
    : `Used ${steps.length} ${steps.length === 1 ? "tool" : "tools"}`;

  return (
    <div className="my-1 overflow-hidden rounded-md border border-zinc-200 bg-zinc-50/70">
      <button
        type="button"
        onClick={() => setOpen((prev) => !prev)}
        className="flex w-full cursor-pointer items-center justify-between gap-3 px-2.5 py-1.5 text-left text-xs text-zinc-700 transition-colors hover:bg-zinc-100/80 hover:text-zinc-950"
      >
        <span className="flex min-w-0 items-center gap-2">
          {isRunning ? (
            <Loader2 className="size-3.5 shrink-0 animate-spin text-zinc-900" />
          ) : open ? (
            <ChevronDown className="size-3.5 shrink-0 text-zinc-500" />
          ) : (
            <ChevronRight className="size-3.5 shrink-0 text-zinc-500" />
          )}
          <span className="shrink-0 font-semibold text-zinc-900">{label}</span>
          <span className="truncate font-mono text-[11px] text-zinc-500">
            {isRunning && latest ? `${latest.name}${summarizeStep(latest) ? ` · ${summarizeStep(latest)}` : ""}` : previewNames}
          </span>
          {errorCount > 0 && (
            <span className="shrink-0 rounded border border-zinc-300 bg-white px-1.5 py-0.2 font-mono text-[10px] font-semibold text-zinc-800">
              {errorCount} err
            </span>
          )}
        </span>
        <span className="flex shrink-0 items-center gap-2 font-mono text-[11px] text-zinc-500">
          {totalMs > 0 && <span>{formatDuration(totalMs)}</span>}
          <span>{open ? "Hide" : "Inspect"}</span>
        </span>
      </button>

      {open && (
        <div className="divide-y divide-zinc-100 border-t border-zinc-200 bg-white">
          {steps.map((step) => {
            const stepOpen = Boolean(openStepIds[step.id]);
            const summary = summarizeStep(step);
            const inText = formatPayload(step.input);
            const outText = formatPayload(step.output);
            return (
              <div key={step.id}>
                <button
                  type="button"
                  onClick={() =>
                    setOpenStepIds((prev) => ({
                      ...prev,
                      [step.id]: !prev[step.id],
                    }))
                  }
                  className="flex w-full cursor-pointer items-center justify-between gap-2 px-3 py-1.5 text-left text-[11.5px] hover:bg-zinc-50"
                >
                  <span className="flex min-w-0 items-center gap-2">
                    {step.status === "running" ? (
                      <Loader2 className="size-3 shrink-0 animate-spin text-zinc-700" />
                    ) : (
                      <span className={`size-1.5 shrink-0 rounded-full ${step.status === "error" ? "bg-zinc-950" : "bg-zinc-400"}`} />
                    )}
                    <span className="shrink-0 font-mono font-medium text-zinc-900">{step.name}</span>
                    {summary && <span className="truncate font-mono text-[11px] text-zinc-500">{summary}</span>}
                    {step.status === "error" && (
                      <span className="shrink-0 font-mono text-[10px] font-semibold text-zinc-900">error</span>
                    )}
                  </span>
                  <span className="flex shrink-0 items-center gap-2 font-mono text-[10.5px] text-zinc-400">
                    {step.durationMs ? <span>{formatDuration(step.durationMs)}</span> : null}
                    {stepOpen ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
                  </span>
                </button>
                {stepOpen && (
                  <div className="space-y-2 border-t border-zinc-100 bg-zinc-50/80 px-4 py-2 font-mono text-[11px] text-zinc-700">
                    {inText && (
                      <div>
                        <div className="mb-0.5 text-[10px] font-semibold uppercase tracking-wider text-zinc-400">Input</div>
                        <CodeBlock
                          compact
                          code={inText}
                          language={isJsonLike(step.input, inText) ? "json" : null}
                          className="max-h-48"
                        />
                      </div>
                    )}
                    {step.errorText && (
                      <div>
                        <div className="mb-0.5 text-[10px] font-semibold uppercase tracking-wider text-zinc-600">Error</div>
                        <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-all rounded border border-zinc-300 bg-white p-2 text-zinc-900">{step.errorText}</pre>
                      </div>
                    )}
                    {outText && (
                      <div>
                        <div className="mb-0.5 text-[10px] font-semibold uppercase tracking-wider text-zinc-400">Output</div>
                        <CodeBlock
                          compact
                          code={outText}
                          language={isJsonLike(step.output, outText) ? "json" : null}
                          className="max-h-56"
                        />
                      </div>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
