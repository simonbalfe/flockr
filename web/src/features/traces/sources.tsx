import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../../api/v1";
import { isPreview } from "../../lib/preview";
import type { ActorsSpan } from "./TracesView";

const HARNESS_NAMES: Record<string, string> = {
  antigravity: "Antigravity",
  "claude-code": "Claude Code",
  codex: "Codex",
  flockr: "Flockr",
  pi: "Pi",
};

const STEP_NAMES: Record<string, string> = {
  "claude_code.interaction": "Agent turn",
  "claude_code.tool.blocked_on_user": "Permission check",
  "session_task.turn": "Agent turn",
  handle_responses: "Token usage",
  try_run_sampling_request: "Model response",
};

export const harnessName = (harness: string) => HARNESS_NAMES[harness] ?? harness;

export function stepName(span: ActorsSpan) {
  const known = STEP_NAMES[span.name];
  if (known) return known;
  if (span.name.startsWith("agent.turn") || span.name.startsWith("invoke_agent")) return "Agent turn";
  if (span.name === "claude_code.tool.execution") return `Run ${span.tool_name}`;
  if (span.tool_name) return span.tool_name;
  if (span.name.startsWith("gen_ai.") || span.model) return "Model response";
  return span.name.replace(/^tool\./, "").replace(/[._]/g, " ");
}

export function useTraceSources(recent: ActorsSpan[], linkedTraceId?: string) {
  const [harness, setHarness] = useState("");
  const [machine, setMachine] = useState("");
  const filtered = !!(harness || machine);
  const sourcesQ = useQuery({
    queryKey: ["v1", "spans", "sources"],
    enabled: !isPreview,
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/spans/sources");
      if (error || !data) throw new Error("Request failed");
      return data.sources ?? [];
    },
  });
  const spansQ = useQuery({
    queryKey: ["v1", "spans", { harness, machine }],
    enabled: filtered,
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/spans", {
        params: { query: { harness: harness || undefined, machine: machine || undefined } },
      });
      if (error || !data) throw new Error("Request failed");
      return data.spans ?? [];
    },
  });
  const missing = !!linkedTraceId && !recent.some(span => span.trace_id === linkedTraceId);
  const linkedQ = useQuery({
    queryKey: ["v1", "spans", { trace: linkedTraceId }],
    enabled: missing && !isPreview,
    queryFn: async () => {
      const { data, error } = await api.GET("/api/v1/spans", { params: { query: { trace_id: linkedTraceId } } });
      if (error || !data) throw new Error("Request failed");
      return (data.spans ?? []).filter(span => !span.internal);
    },
  });
  const older = missing ? linkedQ.data : undefined;
  const latest = useMemo(() => older?.length ? [...recent, ...older] : recent, [recent, older]);
  const sources = sourcesQ.data ?? [];
  const unique = (values: string[]) => [...new Set(values.filter(Boolean))].sort();
  return {
    spans: filtered ? spansQ.data ?? [] : latest,
    loading: filtered && spansQ.isLoading,
    failed: filtered && spansQ.isError,
    filtered,
    harness,
    setHarness,
    machine,
    setMachine,
    harnesses: unique(sources.map(source => source.harness)),
    machines: unique(sources.map(source => source.machine)),
  };
}

export function TraceFilters({ sources }: { sources: ReturnType<typeof useTraceSources> }) {
  if (sources.harnesses.length < 2 && sources.machines.length < 2) return null;
  return (
    <div className="mb-4 flex flex-wrap gap-2">
      <select aria-label="Agent" className="ui-field sm:w-44" value={sources.harness} onChange={e => sources.setHarness(e.target.value)}>
        <option value="">All agents</option>
        {sources.harnesses.map(name => <option key={name} value={name}>{harnessName(name)}</option>)}
      </select>
      <select aria-label="Machine" className="ui-field sm:w-44" value={sources.machine} onChange={e => sources.setMachine(e.target.value)}>
        <option value="">All machines</option>
        {sources.machines.map(name => <option key={name} value={name}>{name}</option>)}
      </select>
    </div>
  );
}
