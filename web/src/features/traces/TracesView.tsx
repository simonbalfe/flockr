import { useEffect, useMemo, useState } from "react";
import { useIsFetching, useQueryClient } from "@tanstack/react-query";
import { CheckCircle2, ChevronRight, CircleAlert, RefreshCw } from "lucide-react";
import type { AgentRow, RunRow } from "../../db/collections";
import { isPreview } from "../../lib/preview";
import type { components } from "../../api/schema.gen";
import { EmptyState, PageHeader } from "../../components/app-kit";
import { CodeBlock } from "../../components/CodeBlock";
import { TraceFilters, harnessName, stepName, useTraceSources } from "./sources";

export type ActorsSpan = components["schemas"]["TraceSpan"];

export interface TracesViewProps {
  spans: ActorsSpan[];
  agents?: AgentRow[];
  runs?: RunRow[];
  initialTraceId?: string;
  onRefresh?: () => void;
}

interface TraceGroup {
  traceId: string;
  root: ActorsSpan;
  spans: ActorsSpan[];
  totalTokens: number;
  errorCount: number;
  durationMs: number;
  startedAt: string;
}

function decodeBase64UTF8(raw: string): string {
  const bin = atob(raw);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return new TextDecoder().decode(bytes);
}

function decodeSpanAttrs(raw: string | undefined): Record<string, unknown> {
  if (!raw) return {};
  try {
    return JSON.parse(decodeBase64UTF8(raw));
  } catch {
    try {
      return JSON.parse(raw);
    } catch {
      return {};
    }
  }
}

function duration(ms: number) {
  return ms < 1000 ? ms + " ms" : Number((ms / 1000).toFixed(2)) + " s";
}

function errorMessage(value: unknown): string {
  if (typeof value === "string") {
    const text = value.replace(/^Error:\s*/i, "").trim();
    if (!text.startsWith("{")) return text;
    try {
      return errorMessage(JSON.parse(text));
    } catch {
      return "";
    }
  }
  if (!value || typeof value !== "object") return "";
  if ("error" in value && value.error) return errorMessage(value.error);
  if ("message" in value) return errorMessage(value.message);
  return "";
}

function StepDetails({ span }: { span: ActorsSpan }) {
  const attrs = decodeSpanAttrs(span.attributes);
  const output = attrs.response || attrs.final_answer || attrs.output;
  const failed = span.status === "error" || !!attrs.error;
  const sections = [
    ["Error", failed ? errorMessage(attrs.error) || errorMessage(output) || "Step failed. See technical details." : null],
    ["Input", attrs.prompt],
    ["Output", failed ? null : output],
    ["Tool arguments", attrs.arguments],
    ["Tool calls", attrs.tool_calls],
    ["Message history", attrs.messages],
  ] as const;
  return (
    <div className="mb-4 space-y-3 border-l-2 border-zinc-200 pl-4 text-sm [overflow-wrap:anywhere]">
      {sections.map(([label, value]) => {
        if (!value || (Array.isArray(value) && !value.length)) return null;
        if (typeof value === "string" && label !== "Tool arguments") {
          return (
            <div key={label} className="max-w-prose">
              <h4 className={label === "Error" ? "font-semibold text-red-700" : "font-semibold"}>{label}</h4>
              <p className="mt-1 max-h-72 overflow-y-auto whitespace-pre-wrap leading-6 text-zinc-700">{value}</p>
            </div>
          );
        }
        const formatted = typeof value === "string" ? value : JSON.stringify(value, null, 2);
        const isJson = typeof value !== "string" || /^\s*[{[]/.test(value);
        return (
          <details key={label}>
            <summary className="cursor-pointer font-medium">{label}{Array.isArray(value) && " (" + value.length + ")"}</summary>
            <CodeBlock
              compact
              code={formatted}
              language={isJson ? "json" : null}
              className="mt-2 max-h-80 text-[12px]"
            />
          </details>
        );
      })}
      {span.input_tokens + span.output_tokens > 0 && <p className="ui-meta">{span.model && span.model + " · "}{span.input_tokens.toLocaleString()} input tokens · {span.output_tokens.toLocaleString()} output tokens</p>}
      <details>
        <summary className="cursor-pointer text-sm font-medium text-zinc-600">Technical details</summary>
        <CodeBlock
          compact
          code={JSON.stringify({ ...span, attributes: attrs }, null, 2)}
          language="json"
          className="mt-2 max-h-80 text-[12px]"
        />
      </details>
    </div>
  );
}

export function TracesView({ spans: recentSpans, agents = [], runs = [], initialTraceId, onRefresh }: TracesViewProps) {
  const qc = useQueryClient();
  const refreshing = useIsFetching({ queryKey: ["v1", "spans"] }) > 0;
  const [selectedTraceId, setSelectedTraceId] = useState(initialTraceId ?? "");
  const [selectedSpanId, setSelectedSpanId] = useState("");
  const sources = useTraceSources(recentSpans, initialTraceId);
  const { spans } = sources;

  useEffect(() => {
    if (initialTraceId) {
      setSelectedTraceId(initialTraceId);
      setSelectedSpanId("");
    }
  }, [initialTraceId]);

  const traceGroups: TraceGroup[] = useMemo(() => {
    const map = new Map<string, ActorsSpan[]>();
    for (const sp of spans) {
      const list = map.get(sp.trace_id) ?? [];
      list.push(sp);
      map.set(sp.trace_id, list);
    }
    const groups: TraceGroup[] = Array.from(map.entries()).map(([traceId, list]) => {
      const sorted = [...list].sort((a, b) => new Date(a.started_at).getTime() - new Date(b.started_at).getTime());
      const root =
        sorted.find((s) => !s.parent_span_id) ??
        sorted.find((s) => s.name.startsWith("agent.turn")) ??
        sorted[0];
      const totalTokens = sorted.reduce((acc, s) => acc + (s.tokens || 0), 0);
      const errorCount = sorted.filter((s) => s.status === "error").length;
      const start = new Date(sorted[0].started_at).getTime();
      const maxDur = sorted.reduce((duration, span) =>
        Math.max(duration, new Date(span.started_at).getTime() - start + span.duration_ms), 1);
      return {
        traceId,
        root,
        spans: sorted,
        totalTokens,
        errorCount,
        durationMs: maxDur,
        startedAt: sorted[0].started_at,
      };
    });
    return groups.sort((a, b) => new Date(b.startedAt).getTime() - new Date(a.startedAt).getTime());
  }, [spans]);

  const names = new Map(agents.map(agent => [agent.id, agent.name]));
  const prompts = new Map(runs.map(run => [run.request_id, run.prompt]));
  const title = (trace: TraceGroup) => {
    const prompt = prompts.get(trace.root.run_id ?? "") || decodeSpanAttrs(trace.root.attributes).prompt;
    return typeof prompt === "string" && prompt.trim() ? prompt.trim().split("\n")[0] : stepName(trace.root);
  };
  const unavailable = selectedTraceId && !sources.filtered && !traceGroups.some(trace => trace.traceId === selectedTraceId);
  const refresh = () => onRefresh ? onRefresh() : void qc.invalidateQueries({ queryKey: ["v1", "spans"] });

  return (
    <>
      <PageHeader
        title="Traces"
        subtitle="Inspect what an agent did and where it spent time."
        actions={!isPreview && <button type="button" className="ui-secondary" disabled={refreshing} onClick={refresh}>
          <RefreshCw size={16} className={refreshing ? "animate-spin" : ""} />{refreshing ? "Refreshing…" : "Refresh"}
        </button>}
      />
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="workspace-body">
          {unavailable && <div role="alert" className="mb-4 text-sm text-amber-800">Requested trace unavailable. {isPreview
            ? "Choose a sample trace."
            : <button className="underline" onClick={refresh}>Retry</button>}</div>}
          <TraceFilters sources={sources} />
          {sources.failed ? <div role="alert" className="text-sm text-amber-800">Could not load these traces. <button className="underline" onClick={refresh}>Retry</button></div>
            : sources.loading ? <p className="ui-meta">Loading traces…</p>
            : !traceGroups.length ? <EmptyState title={sources.filtered ? "No matching traces" : "No traces yet"} description={sources.filtered ? "Choose another agent or machine." : "Run an agent to see its steps and timing here."} /> : (
            <section>
              <h2 className="ui-section-title mb-3">Recent traces <span className="ui-meta">{traceGroups.length}</span></h2>
              <div className="ui-list">
                {traceGroups.map(trace => {
                  const open = trace.traceId === selectedTraceId;
                  const failed = trace.errorCount > 0;
                  const from = [names.get(trace.root.agent_id ?? "") ?? harnessName(trace.root.harness), trace.root.machine].filter(Boolean).join(" · ");
                  const model = trace.root.model || trace.spans.find(span => span.model)?.model;
                  const start = new Date(trace.startedAt);
                  const time = start.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
                  const when = start.toDateString() === new Date().toDateString() ? time : start.toLocaleDateString(undefined, { month: "short", day: "numeric" }) + ", " + time;
                  return (
                    <div key={trace.traceId}>
                      <button
                        type="button"
                        className="ui-row w-full border-0 text-left hover:bg-zinc-50"
                        aria-expanded={open}
                        onClick={() => {
                          setSelectedTraceId(open ? "" : trace.traceId);
                          setSelectedSpanId(trace.spans.find(span => span.status === "error")?.span_id ?? "");
                        }}
                      >
                        {failed ? <CircleAlert size={18} className="shrink-0 text-amber-700" /> : <CheckCircle2 size={18} className="shrink-0 text-emerald-700" />}
                        <span className="min-w-0 flex-1">
                          <span className="line-clamp-2 font-medium [overflow-wrap:anywhere]">{title(trace)}</span>
                          <span className="ui-meta mt-1 block">
                            {from && from + " · "}{model && model + " · "}{failed ? trace.errorCount + (trace.errorCount === 1 ? " error" : " errors") : "No errors"}
                            {" · "}<time dateTime={trace.startedAt} title={start.toLocaleString()}>{when}</time>
                          </span>
                        </span>
                        <span className="shrink-0 text-right text-sm tabular-nums">
                          {duration(trace.durationMs)}
                          <span className="ui-meta mt-1 block">{trace.spans.length} {trace.spans.length === 1 ? "step" : "steps"}</span>
                        </span>
                        <ChevronRight size={16} aria-hidden className={open ? "rotate-90 text-zinc-500" : "text-zinc-500"} />
                      </button>
                      {open && (
                        <div className="pb-6 pt-3 sm:pl-8">
                          <div className="mb-2 flex flex-wrap items-baseline justify-between gap-2">
                            <h3 className="font-semibold">Timeline</h3>
                            {trace.totalTokens > 0 && <span className="ui-meta">{trace.totalTokens.toLocaleString()} tokens</span>}
                          </div>
                          {trace.spans.map(span => {
                            const offset = Math.max(0, Date.parse(span.started_at) - start.valueOf());
                            const left = Math.min(99, offset / trace.durationMs * 100);
                            const width = Math.min(100 - left, Math.max(1, span.duration_ms / trace.durationMs * 100));
                            const selected = selectedSpanId === span.span_id;
                            const error = span.status === "error";
                            return (
                              <div key={span.span_id}>
                                <button
                                  type="button"
                                  className="grid min-h-11 w-full grid-cols-[minmax(0,1fr)_4.5rem] items-center gap-x-3 gap-y-1 py-2 sm:grid-cols-[minmax(0,1fr)_1fr_4.5rem] text-left text-sm hover:bg-zinc-50"
                                  aria-expanded={selected}
                                  onClick={() => setSelectedSpanId(selected ? "" : span.span_id)}
                                >
                                  <span className="flex min-w-0 items-center gap-1">
                                    <ChevronRight size={15} className={selected ? "shrink-0 rotate-90" : "shrink-0"} />
                                    <span className="min-w-0 [overflow-wrap:anywhere]" title={span.name}>{stepName(span)}</span>
                                    {error && <span className="text-xs font-medium text-amber-800">Error</span>}
                                  </span>
                                  <span className="relative h-2 rounded bg-zinc-100 max-sm:order-last max-sm:col-span-2">
                                    <span style={{ left: left + "%", width: width + "%" }} className={`absolute h-full rounded ${error ? "bg-amber-600" : span.parent_span_id ? "bg-blue-600" : "bg-zinc-700"}`} />
                                  </span>
                                  <span className="text-right tabular-nums">{duration(span.duration_ms)}</span>
                                </button>
                                {selected && <StepDetails span={span} />}
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            </section>
          )}
        </div>
      </div>
    </>
  );
}
