import { useEffect, useState } from "react";
import { queryOptions, skipToken, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Loader2, X } from "lucide-react";
import { api } from "../../api/v1";
import type { AgentRow } from "../../db/collections";
import { appFetch, isPreview } from "../../lib/preview";
import { useDemo } from "../issues/useWorkDemo";

type Provider = { id: string; label: string; status: string };
type Model = { id: string; name: string };
type Selection = Pick<AgentRow, "provider" | "model">;

async function loadOptions<T>(url: string): Promise<T[]> {
  const response = await appFetch(url);
  if (!response.ok) throw new Error("Could not load options");
  const data = await response.json();
  if (!Array.isArray(data)) throw new Error("Invalid options");
  return data;
}

export function useProviders() {
  return useQuery({
    queryKey: ["providers", "picker"],
    queryFn: () => loadOptions<Provider>("/api/providers"),
    staleTime: 30000,
    retry: 1,
  });
}

function modelOptions(provider: string) {
  return queryOptions({
    queryKey: ["provider-models", provider],
    queryFn: () => loadOptions<Model>(`/api/models?provider=${encodeURIComponent(provider)}`),
    staleTime: 300000,
    retry: 1,
  });
}

export function useProviderModels(provider: string) {
  return useQuery({ ...modelOptions(provider), enabled: !!provider });
}

export function resolveAgentProvider(provider: string, model: string, providers: Provider[]) {
  if (providers.some(p => p.id === provider)) return provider;
  if (provider === "pi") return providers.find(p => model.startsWith(p.id + "/"))?.id ?? "pi-acp";
  return provider || "google-ai-ultra";
}

interface PickerProps extends Selection {
  layout: "compact" | "stacked" | "grid";
  saving?: boolean;
  disabled?: boolean;
  onChange: (selection: Selection) => void;
}

export function ProviderModelPicker({ provider, model, layout, saving, disabled, onChange }: PickerProps) {
  const providers = useProviders();
  const models = useProviderModels(provider);
  const [custom, setCustom] = useState<string | null>(null);
  const current = providers.data?.find(p => p.id === provider);
  const compact = layout === "compact";
  const field = compact ? "ui-field min-h-8 rounded-md px-2 py-1 text-xs shadow-none" : "ui-field";
  const label = compact ? "sr-only" : "mb-1 block text-xs font-medium text-zinc-600";
  const loading = models.isLoading && !model;
  const apply = () => {
    if (!custom?.trim() || disabled) return;
    onChange({ provider, model: custom.trim() });
    setCustom(null);
  };

  return (
    <div className={compact
      ? "order-first grid w-full @3xl:order-none min-w-0 max-w-full grid-cols-[minmax(0,9fr)_minmax(0,11fr)] items-center gap-1.5 @3xl:w-[23rem]"
      : `grid min-w-0 max-w-full grid-cols-1 gap-2.5 ${layout === "grid" ? "sm:grid-cols-2" : ""}`}
      onClick={event => event.stopPropagation()}>
      <label className="min-w-0">
        <span className={label}>Provider</span>
        <span className="relative block">
          <span className={`pointer-events-none absolute top-1/2 left-2.5 size-1.5 -translate-y-1/2 rounded-full ${current?.status === "ready" ? "bg-emerald-500" : current ? "bg-amber-500" : "bg-zinc-400"}`} />
          <select aria-label="Provider" title={current?.label ?? provider} className={`${field} truncate pl-6`}
            value={provider} disabled={disabled || !providers.data?.length}
            onChange={event => {
              setCustom(null);
              onChange({ provider: event.target.value, model: "" });
            }}>
            {!current && <option value={provider}>{provider || (providers.isLoading ? "Loading providers..." : "No providers")}</option>}
            {providers.data?.map(p => (
              <option key={p.id} value={p.id}>{p.label}{p.status !== "ready" && ` (${p.status.replaceAll("_", " ")})`}</option>
            ))}
          </select>
        </span>
      </label>
      <label className="min-w-0">
        <span className={label}>Model</span>
        <span className="flex min-w-0 items-center gap-1">
          <select aria-label="Model" title={model} className={`${field} truncate`}
            disabled={disabled || !provider || loading} value={custom !== null ? "__custom__" : model}
            onChange={event => {
              const value = event.target.value;
              setCustom(value === "__custom__" ? "" : null);
              if (value !== "__custom__") onChange({ provider, model: value });
            }}>
            {!model && custom === null && <option disabled value="">{loading ? "Loading models..." : "Select model"}</option>}
            {model && !models.data?.some(m => m.id === model) && <option value={model}>{model}</option>}
            {models.data?.map(m => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
            <option value="__custom__">Custom model...</option>
          </select>
          {saving && <Loader2 role="status" aria-label="Saving model" size={14} className="shrink-0 animate-spin text-zinc-500" />}
        </span>
      </label>
      {custom !== null && (
        <div className="col-span-full flex min-w-0 items-center gap-1.5">
          <input autoFocus aria-label="Custom model ID" className={field} placeholder="Custom model ID"
            value={custom} disabled={disabled} onChange={event => setCustom(event.target.value)}
            onKeyDown={event => {
              if (event.key === "Enter") {
                event.preventDefault();
                if (!event.nativeEvent.isComposing) apply();
              }
              if (event.key === "Escape") {
                event.stopPropagation();
                setCustom(null);
              }
            }} />
          <button type="button" className="ui-secondary shrink-0" disabled={disabled || !custom.trim()} onClick={apply}>Apply</button>
          <button type="button" className="ui-icon" aria-label="Cancel custom model" onClick={() => setCustom(null)}><X size={15} /></button>
        </div>
      )}
      {(providers.isError || models.isError) && (
        <p role="alert" className="ui-meta col-span-full">
          Could not load {providers.isError ? "providers" : "models"}.{" "}
          <button type="button" className="underline" onClick={() => void (providers.isError ? providers : models).refetch()}>Retry</button>
        </p>
      )}
    </div>
  );
}

type Override = Selection & { saving: boolean; original: Selection };

export function AgentModelPicker({ agent, compact, onFlash }: {
  agent: AgentRow;
  compact?: boolean;
  onFlash: (message: string) => void;
}) {
  const qc = useQueryClient();
  const demo = useDemo();
  const providers = useProviders();
  const { id, provider, model } = agent;
  const key = ["agent-model", id];
  const { data: override } = useQuery<Override | null>({ queryKey: key, queryFn: skipToken, initialData: null });
  const changed = override && (override.original.provider !== provider || override.original.model !== model);
  useEffect(() => {
    if (changed && !override.saving) qc.setQueryData(["agent-model", id], null);
  }, [changed, override, qc, id]);

  const save = useMutation({
    onMutate: ({ next, original }) => {
      qc.setQueryData(key, { ...next, original, saving: true });
      return override;
    },
    mutationFn: async ({ next, original, previous }: { next: Selection; original: Selection; previous: string }) => {
      let selected = next;
      if (!next.model) {
        const list = await qc.ensureQueryData(modelOptions(next.provider));
        selected = { provider: next.provider, model: list.find(m => m.id === previous)?.id ?? list[0]?.id ?? "" };
        if (!selected.model) return selected;
        qc.setQueryData(key, { ...selected, original, saving: true });
      }
      if (isPreview) {
        demo.setPreviewData(data => ({ ...data, agents: data.agents.map(a => a.id === id ? { ...a, ...selected } : a) }));
      } else {
        const { error, response } = await api.PATCH("/api/v1/agents/{id}", {
          params: { path: { id } }, body: selected,
        });
        if (error || !response.ok) throw new Error("Could not save model");
      }
      return selected;
    },
    onSuccess: (selected, { original }) => {
      qc.setQueryData(key, { ...selected, original, saving: false });
      onFlash(selected.model ? `Switched to ${selected.model}` : "No models listed. Enter a custom model to switch.");
    },
    onError: (_, __, snapshot) => {
      qc.setQueryData(key, snapshot ?? null);
      onFlash("Could not switch provider or model. Please try again.");
    },
  });

  const value = override ?? {
    provider: providers.data ? resolveAgentProvider(provider, model, providers.data) : "",
    model,
  };
  return <ProviderModelPicker key={id + ":" + value.provider} provider={value.provider} model={value.model}
    layout={compact ? "compact" : "stacked"} saving={override?.saving && !!value.model}
    disabled={override?.saving} onChange={next => save.mutate({ next, original: { provider, model }, previous: value.model || model })} />;
}
