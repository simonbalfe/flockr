import { demoMode, useDemo } from "../issues/useWorkDemo";
import { appFetch } from "../../lib/preview";
import { Dialog } from "../../components/Dialog";
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CheckCircle2, ChevronRight, CircleAlert, ExternalLink, KeyRound, Loader2, Plus, RefreshCw } from "lucide-react";
import { api } from "../../api/v1";
import type { components } from "../../api/schema.gen";
import { EmptyState, PageHeader } from "../../components/app-kit";
import { extraAuthTypes, providerActions } from "./extras";

interface ProviderStatusItem {
  id: string;
  label: string;
  status: string;
  message?: string;
}

interface ProviderLoginSession {
  provider: string;
  url?: string;
  status: string;
  message?: string;
}

export type IntegrationItem = components["schemas"]["IntegrationView"];

export interface SecretsStatus {
  names?: string[] | null;
  count?: number;
  source?: string;
}

export interface AddIntegrationModalProps {
  secrets?: SecretsStatus | null;
  onClose: () => void;
  onFlash: (msg: string) => void;
}

export interface IntegrationsViewProps {
  integrations: IntegrationItem[];
  secrets?: SecretsStatus | null;
  onFlash: (msg: string) => void;
}

export function AddIntegrationModal({ secrets, onClose, onFlash }: AddIntegrationModalProps) {
  const qc = useQueryClient();
  const demo = useDemo();
  const [intName, setIntName] = useState("");
  const [intKind, setIntKind] = useState<"openapi" | "graphql" | "mcp">("openapi");
  const [intURL, setIntURL] = useState("");
  const [intSpecURL, setIntSpecURL] = useState("");
  const [intSpecFormat, setIntSpecFormat] = useState("");
  const [intDesc, setIntDesc] = useState("");
  const [intAuthType, setIntAuthType] = useState("bearer");
  const [intAuthHeaderName, setIntAuthHeaderName] = useState("x-api-key");
  const [intAuthUserSecret, setIntAuthUserSecret] = useState("");
  const [intSecret, setIntSecret] = useState("");
  const [intDetectError, setIntDetectError] = useState("");

  const detectIntMut = useMutation({
    mutationFn: async () => {
      setIntDetectError("");
      if (demoMode) {
        const url = new URL(intURL);
        const kind = url.pathname.includes("graphql") ? "graphql" : url.pathname.includes("mcp") ? "mcp" : "openapi";
        return { kind, url: intURL, spec_url: "", spec_format: "", description: "" };
      }
      const { data, error } = await api.POST("/api/v1/integrations/detect", {
        body: { url: intURL.trim() },
      });
      if (error || !data) {
        const msg =
          typeof error === "object" && error && "detail" in error
            ? String((error as { detail?: unknown }).detail)
            : "Detection failed";
        throw new Error(msg);
      }
      return data;
    },
    onSuccess: (det) => {
      if (det.kind === "openapi" || det.kind === "graphql" || det.kind === "mcp") {
        setIntKind(det.kind);
      }
      if (det.url) setIntURL(det.url);
      if (det.spec_url) setIntSpecURL(det.spec_url);
      if (det.spec_format) setIntSpecFormat(det.spec_format);
      if (det.description && !intDesc) setIntDesc(det.description);
      if (!intName && det.url) {
        try {
          const host = new URL(det.url).hostname.replace(/^api\./, "").split(".")[0] ?? "";
          if (/^[a-z][a-z0-9_]{1,31}$/.test(host)) setIntName(host);
        } catch {}
      }
      onFlash(`Detected ${det.kind} connector`);
    },
    onError: (err) => {
      setIntDetectError(err instanceof Error ? err.message : String(err));
    },
  });

  const needsSecret = intAuthType !== "none" && !extraAuthTypes.some((type) => type.value === intAuthType);
  const authError = needsSecret && !intSecret
    ? "Select a secret, or choose None for a public service."
    : intAuthType === "basic" && !intAuthUserSecret
      ? "Select a username secret for basic authentication."
      : (intAuthType === "header" || intAuthType === "query") && !intAuthHeaderName.trim()
        ? "Enter the header or parameter name."
        : "";
  const addIntMut = useMutation({
    mutationFn: async () => {
      const secretRef = needsSecret ? intSecret.trim() : "";
      let auth_json: {
        type: string;
        headers?: Record<string, string>;
        query?: Record<string, string>;
        username?: string;
        password?: string;
      } = { type: "none" };
      if (!needsSecret) {
        auth_json = { type: intAuthType };
      } else if (intAuthType === "bearer" && secretRef) {
        auth_json = { type: "static", headers: { Authorization: `Bearer {{${secretRef}}}` } };
      } else if (intAuthType === "header" && intAuthHeaderName.trim() && secretRef) {
        auth_json = { type: "static", headers: { [intAuthHeaderName.trim()]: `{{${secretRef}}}` } };
      } else if (intAuthType === "query" && intAuthHeaderName.trim() && secretRef) {
        auth_json = { type: "static", query: { [intAuthHeaderName.trim()]: `{{${secretRef}}}` } };
      } else if (intAuthType === "basic" && (intAuthUserSecret.trim() || secretRef)) {
        auth_json = {
          type: "basic",
          username: intAuthUserSecret.trim() ? `{{${intAuthUserSecret.trim()}}}` : "",
          password: secretRef ? `{{${secretRef}}}` : "",
        };
      }
      if (demoMode) {
        const integration: IntegrationItem = {
          name: intName.trim().toLowerCase(), kind: intKind, url: intURL.trim(), base_url: intURL.trim(),
          spec_url: intSpecURL, spec_format: intSpecFormat, description: intDesc, enabled: true, builtin: false,
          auth_json, secret_name: secretRef, required_secrets: secretRef ? [secretRef] : [],
          ready: true, missing_secrets: [], origins: [], updated_at: new Date().toISOString(),
        };
        demo.setPreviewData(data => ({ ...data, integrations: [integration, ...data.integrations.filter(item => item.name !== integration.name)] }));
        return integration;
      }
      const { data, error } = await api.POST("/api/v1/integrations", {
        body: {
          name: intName.trim().toLowerCase(),
          kind: intKind,
          url: intURL.trim(),
          base_url: intURL.trim(),
          spec_url: intSpecURL.trim() || undefined,
          spec_format: intSpecFormat.trim() || undefined,
          description: intDesc.trim() || undefined,
          auth_json,
          secret_name: secretRef,
          enabled: true,
        },
      });
      if (error || !data) throw new Error("Failed to add integration");
      return data;
    },
    onSuccess: (it) => {
      qc.invalidateQueries({ queryKey: ["v1", "integrations"] });
      onClose();
      onFlash(`Connected ${it.name}`);
    },
  });

  const secretNames = secrets?.names ?? [];
  const secretCount = secrets?.count ?? 0;

  return (
    <Dialog title="Add integration" onClose={onClose} busy={addIntMut.isPending}>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (!authError && intName.trim() && !detectIntMut.isPending && !addIntMut.isPending) addIntMut.mutate();
        }}
      >
        <div className="flex flex-col gap-4">
          <div>
            <label className="mb-1 block text-sm font-medium">
              Service URL
            </label>
            <div className="flex gap-1.5">
              <input
                type="url"
                disabled={detectIntMut.isPending}
                aria-label="Service URL"
                value={intURL}
                onChange={(e) => setIntURL(e.target.value)}
                placeholder="https://api.example.com/openapi.json"
                required
                className="ui-field flex-1"
              />
              <button
                type="button"
                disabled={!URL.canParse(intURL) || detectIntMut.isPending || addIntMut.isPending}
                onClick={() => detectIntMut.mutate()}
                className="ui-secondary shrink-0"
              >
                {detectIntMut.isPending ? "Detecting..." : "Auto-detect"}
              </button>
            </div>
            {intDetectError && <div className="mt-1 text-[11px] text-red-600">{intDetectError}</div>}
          </div>
          <div className="grid gap-2 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-sm font-medium">Tool name</label>
              <input
                aria-label="Name"
                value={intName}
                onChange={(e) => setIntName(e.target.value)}
                placeholder="e.g. stripe, linear, github"
                required
                className="ui-field"
              />
            </div>
            <div>
              <label className="mb-1 block text-sm font-medium">Service type</label>
              <select
                aria-label="Kind"
                value={intKind}
                onChange={(e) => setIntKind(e.target.value as "openapi" | "graphql" | "mcp")}
                className="ui-field"
              >
                <option value="openapi">API (OpenAPI / Swagger)</option>
                <option value="graphql">GraphQL Endpoint</option>
                <option value="mcp">Remote MCP Server</option>
              </select>
            </div>
          </div>
          {intKind === "openapi" && (
            <div>
              <label className="mb-1 block text-sm font-medium">
                OpenAPI / Swagger Spec URL (optional)
              </label>
              <input
                aria-label="Specification URL"
                value={intSpecURL}
                onChange={(e) => setIntSpecURL(e.target.value)}
                placeholder="https://api.example.com/openapi.json or bundled:meta"
                className="ui-field"
              />
            </div>
          )}
          <div>
            <label className="mb-1 block text-sm font-medium">Description</label>
            <input
              aria-label="Description"
              value={intDesc}
              onChange={(e) => setIntDesc(e.target.value)}
              placeholder="Short description shown to agents"
              className="ui-field"
            />
          </div>
          <div className="grid gap-2 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-sm font-medium">Authentication</label>
              <select
                aria-label="Authentication type"
                value={intAuthType}
                onChange={(e) => setIntAuthType(e.target.value)}
                className="ui-field"
              >
                <option value="none">None (public)</option>
                <option value="bearer">Bearer Token</option>
                <option value="header">Custom Header</option>
                <option value="query">Query Parameter</option>
                <option value="basic">Basic Auth</option>
                {extraAuthTypes.map((type) => <option key={type.value} value={type.value}>{type.label}</option>)}
              </select>
            </div>
            {(intAuthType === "header" || intAuthType === "query") && (
              <div>
                <label className="mb-1 block text-sm font-medium">
                  {intAuthType === "header" ? "Header Name" : "Query Param"}
                </label>
                <input
                  aria-label="Header or parameter name"
                  value={intAuthHeaderName}
                  onChange={(e) => setIntAuthHeaderName(e.target.value)}
                  placeholder={intAuthType === "header" ? "x-api-key" : "api_key"}
                  className="ui-field"
                />
              </div>
            )}
            {intAuthType === "basic" && (
              <div>
                <label className="mb-1 block text-sm font-medium">Username Secret</label>
                <select
                  aria-label="Username secret"
                  value={intAuthUserSecret}
                  onChange={(e) => setIntAuthUserSecret(e.target.value)}
                  className="ui-field"
                >
                  <option value="">Select secret...</option>
                  {secretNames.map((name) => (
                    <option key={name} value={name}>
                      {name}
                    </option>
                  ))}
                </select>
              </div>
            )}
          </div>
          {needsSecret && (
            <div>
              <label className="mb-1 block text-sm font-medium">
                {intAuthType === "basic" ? "Password Secret" : "Auth Secret"} (Infisical &middot; {secretCount} synced)
              </label>
              <select
                aria-label="Authentication secret"
                value={intSecret}
                onChange={(e) => setIntSecret(e.target.value)}
                className="ui-field"
              >
                <option value="">Select secret...</option>
                {secretNames.map((name) => (
                  <option key={name} value={name}>
                    {name}
                  </option>
                ))}
              </select>
            </div>
          )}
          {authError && <p className="text-xs text-amber-800" role="status">{authError}</p>}
          {addIntMut.isError && <p role="alert" className="text-xs text-red-700">Could not attach this integration. Check its URL and authentication, then retry.</p>}
          <div className="flex justify-end gap-2">
            <button
              type="button"
              disabled={addIntMut.isPending}
              onClick={onClose}
              className="ui-secondary"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={!!authError || !intName.trim() || detectIntMut.isPending || addIntMut.isPending}
              className="ui-primary"
            >
              {addIntMut.isPending ? "Connecting…" : "Connect"}
            </button>
          </div>
        </div>
      </form>
    </Dialog>
  );
}

export function IntegrationsView({ integrations, secrets, onFlash }: IntegrationsViewProps) {
  const qc = useQueryClient();
  const demo = useDemo();
  const [secretFilter, setSecretFilter] = useState("");
  const [newIntOpen, setNewIntOpen] = useState(false);
  const [codexLogin, setCodexLogin] = useState<ProviderLoginSession | null>(null);
  const [callbackUrl, setCallbackUrl] = useState("");
  const [welcomeOpen, setWelcomeOpen] = useState(false);

  const providersQ = useQuery({
    queryKey: ["providers"],
    queryFn: async () => {
      if (demoMode) {
        return [
          { id: "google-ai-ultra", label: "Google AI Ultra", status: "ready" },
          { id: "openai-codex", label: "ChatGPT plan", status: "not_ready" },
        ] as ProviderStatusItem[];
      }
      const res = await appFetch("/api/providers");
      if (!res.ok) return [] as ProviderStatusItem[];
      return (await res.json()) as ProviderStatusItem[];
    },
  });

  const providers = providersQ.data ?? [];

  const startCodexLoginMut = useMutation({
    mutationFn: async (newAccount: boolean) => {
      if (demoMode) {
        return { provider: "openai-codex", url: "https://auth.openai.com/api/accounts/authorize", status: "pending" } as ProviderLoginSession;
      }
      const res = await appFetch("/api/providers/openai-codex/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ new_account: newAccount }),
      });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data?.error || "Could not start ChatGPT sign-in");
      }
      return data as ProviderLoginSession;
    },
    onSuccess: (session) => {
      setCallbackUrl("");
      completeCodexLoginMut.reset();
      setCodexLogin(session);
      qc.invalidateQueries({ queryKey: ["providers"] });
    },
  });

  const completeCodexLoginMut = useMutation({
    mutationFn: async (pasted: string) => {
      const res = await appFetch("/api/providers/openai-codex/complete", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ callback_url: pasted }),
      });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data?.error || "Could not finish ChatGPT sign-in");
      }
      return data as { first_sign_in?: boolean };
    },
    gcTime: 0,
    onSuccess: (data) => {
      setCallbackUrl("");
      setCodexLogin(null);
      if (data.first_sign_in) setWelcomeOpen(true);
      onFlash("Connected ChatGPT plan");
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["providers"] });
      qc.invalidateQueries({ queryKey: ["provider-models", "openai-codex"] });
    },
  });

  const logoutCodexMut = useMutation({
    mutationFn: async () => {
      if (demoMode) return "";
      const res = await appFetch("/api/providers/openai-codex/logout", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: "{}",
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        throw new Error(data?.error || "Could not disconnect ChatGPT");
      }
      return (data?.warning as string) || "";
    },
    onSuccess: (warning) => {
      setCodexLogin(null);
      qc.invalidateQueries({ queryKey: ["providers"] });
      qc.invalidateQueries({ queryKey: ["provider-models", "openai-codex"] });
      onFlash(warning || "Disconnected ChatGPT plan");
    },
  });

  const closeCodexLogin = () => {
    setCallbackUrl("");
    setCodexLogin(null);
  };

  const [setupName, setSetupName] = useState("");
  const setup = integrations.find(item => item.name === setupName);
  const enable = useMutation({
    mutationFn: async (item: IntegrationItem) => {
      if (demoMode) {
        demo.setPreviewData(data => ({ ...data, integrations: data.integrations.map(i => i.name === item.name ? { ...i, enabled: true, ready: true } : i) }));
        return;
      }
      const { name, kind, url, base_url, spec_url, spec_format, description, auth_json, origins, secret_name } = item;
      if (item.builtin || !["openapi", "graphql", "mcp", "api"].includes(kind)) throw new Error("Unsupported integration");
      const { error } = await api.POST("/api/v1/integrations", { body: {
        name, kind: kind as components["schemas"]["UpsertIntegrationInputBody"]["kind"], url, base_url,
        spec_url, spec_format, description, auth_json, origins, secret_name, enabled: true,
      } });
      if (error) throw new Error("Could not enable integration");
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: ["v1", "integrations"] }),
  });
  const [deleteName, setDeleteName] = useState("");
  const deleteIntMut = useMutation({
    mutationFn: async (name: string) => {
      if (demoMode) {
        demo.setPreviewData(data => ({ ...data, integrations: data.integrations.filter(item => item.name !== name) }));
        return name;
      }
      const { error } = await api.DELETE("/api/v1/integrations/{name}", {
        params: { path: { name } },
      });
      if (error) throw new Error("Failed to remove integration");
      return name;
    },
    onSuccess: (name) => {
      setDeleteName("");
      qc.invalidateQueries({ queryKey: ["v1", "integrations"] });
      onFlash(`Removed ${name}`);
    },
  });

  const syncSecretsMut = useMutation({
    mutationFn: async () => {
      if (demoMode) {
        const names = Array.from(new Set([...(secrets?.names ?? []), ...integrations.flatMap(item => item.missing_secrets ?? [])]));
        demo.setPreviewData(data => ({
          ...data, secrets: { source: "Preview", names, count: names.length },
          integrations: data.integrations.map(item => item.missing_secrets?.length ? { ...item, ready: item.enabled, missing_secrets: [] } : item),
        }));
        return { count: names.length };
      }
      const { data, error } = await api.POST("/api/v1/secrets/sync");
      if (error || !data) throw new Error("Failed to sync from Infisical");
      return data;
    },
    onSuccess: (st) => {
      qc.invalidateQueries({ queryKey: ["v1", "secrets"] });
      qc.invalidateQueries({ queryKey: ["v1", "integrations"] });
      onFlash(`Synced ${st.count} secret ${st.count === 1 ? "name" : "names"} from Infisical`);
    },
  });

  const readyIntegrations = integrations.filter((i) => i.ready);
  const missingIntegrations = integrations.filter((i) => !i.ready);
  const secretNames = secrets?.names ?? [];
  const secretCount = secrets?.count ?? 0;
  const filteredSecretNames = secretNames.filter(
    (name) => !secretFilter.trim() || name.toLowerCase().includes(secretFilter.trim().toLowerCase())
  );

  return (
    <>
      <PageHeader
        title="Integrations"
        subtitle="Manage the services your agents can use."
        actions={<button className="ui-primary" onClick={() => setNewIntOpen(true)}><Plus size={17} />Add integration</button>}
      />
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="workspace-body space-y-8">
          <section>
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
              <h2 className="ui-section-title">AI Providers <span className="ui-meta">{providers.length}</span></h2>
              <button className="ui-secondary" disabled={providersQ.isFetching} onClick={() => providersQ.refetch()}>
                <RefreshCw size={15} className={providersQ.isFetching ? "animate-spin" : ""} />Refresh
              </button>
            </div>
            {startCodexLoginMut.isError && (
              <p role="alert" className="mb-3 text-sm text-red-700">
                {startCodexLoginMut.error instanceof Error ? startCodexLoginMut.error.message : "Could not start sign-in."}
              </p>
            )}
            <div className="ui-list">
              {(providers.length > 0 ? providers : [{ id: "openai-codex", label: "ChatGPT plan", status: "not_ready" }]).map((prov) => {
                const isReady = prov.status === "ready";
                const isPending = prov.status === "pending";
                const isCodex = prov.id === "openai-codex";
                const ProviderActions = providerActions[prov.id];
                return (
                  <div key={prov.id} className="ui-row flex-col items-stretch gap-3 sm:flex-row sm:items-center">
                    <div className="flex min-w-0 flex-1 items-center gap-3">
                      {isReady ? (
                        <CheckCircle2 size={18} className="shrink-0 text-emerald-700" />
                      ) : isPending ? (
                        <Loader2 size={18} className="shrink-0 animate-spin text-amber-700" />
                      ) : (
                        <CircleAlert size={18} className="shrink-0 text-amber-700" />
                      )}
                      <span className="min-w-0 flex-1">
                        <span className="block font-medium">{prov.label}</span>
                        <span className="ui-meta mt-0.5 block">
                          {isCodex
                            ? prov.message || "Uses your ChatGPT plan (openai-codex/*)"
                            : prov.message || prov.id}
                        </span>
                      </span>
                    </div>
                    <div className="flex flex-wrap items-center gap-2 sm:shrink-0 sm:justify-end">
                      <span className={"whitespace-nowrap rounded-full px-2.5 py-0.5 text-xs font-medium " + (isReady ? "bg-emerald-50 text-emerald-800" : isPending ? "bg-amber-50 text-amber-800" : "bg-zinc-100 text-zinc-700")}>
                        {isReady ? "Connected" : isPending ? "Waiting for sign-in" : prov.status === "invalid" ? "Invalid or expired" : "Not connected"}
                      </span>
                      {ProviderActions && <ProviderActions connected={isReady} onFlash={onFlash} />}
                      {isCodex && isReady && (
                        <a href="https://chatgpt.com/settings/usage" target="_blank" rel="noopener noreferrer" className="ui-secondary inline-flex shrink-0 items-center gap-1.5">
                          Manage usage
                          <ExternalLink size={15} />
                        </a>
                      )}
                      {isCodex && isReady && (
                        <button type="button" disabled={startCodexLoginMut.isPending} onClick={() => startCodexLoginMut.mutate(true)} className="ui-secondary shrink-0">
                          Use a different account
                        </button>
                      )}
                      {isCodex && (
                        isReady ? (
                          <button
                            type="button"
                            disabled={logoutCodexMut.isPending}
                            onClick={() => logoutCodexMut.mutate()}
                            className="ui-secondary shrink-0"
                          >
                            {logoutCodexMut.isPending ? "Disconnecting…" : "Disconnect"}
                          </button>
                        ) : (
                          <button
                            type="button"
                            disabled={startCodexLoginMut.isPending}
                            onClick={() => startCodexLoginMut.mutate(false)}
                            className="ui-primary shrink-0"
                          >
                            {startCodexLoginMut.isPending ? "Starting…" : "Continue with ChatGPT"}
                          </button>
                        )
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          </section>
          {!integrations.length && <EmptyState title="No integrations yet" description="Connect an OpenAPI, GraphQL or MCP service to give agents more tools." />}
          {[{ title: "Needs setup", items: missingIntegrations }, { title: "Ready", items: readyIntegrations }].map(({ title, items }) =>
            items.length > 0 && (
              <section key={title}>
                <h2 className="ui-section-title mb-3">{title} <span className="ui-meta">{items.length}</span></h2>
                <div className="ui-list">
                  {items.map(item => (
                    <details key={item.name} className="group">
                      <summary className="ui-row cursor-pointer list-none border-0 hover:bg-zinc-50">
                        {item.ready ? <CheckCircle2 size={18} className="shrink-0 text-emerald-700" /> : <CircleAlert size={18} className="shrink-0 text-amber-700" />}
                        <span className="min-w-0 flex-1">
                          <span className="font-medium">{item.name}</span>
                          {item.description && <span className="ui-meta mt-1 block">{item.description}</span>}
                          {!item.ready && <span className="mt-1 block text-[13px] text-amber-800">
                            {item.missing_secrets?.length ? "Missing " + item.missing_secrets.join(", ") : "Disabled"}
                          </span>}
                        </span>
                        <span className="ui-meta">{item.kind === "graphql" ? "GraphQL" : item.kind === "openapi" ? "OpenAPI" : item.kind.toUpperCase()}</span>
                        <ChevronRight size={16} className="shrink-0 text-zinc-500 group-open:rotate-90" />
                      </summary>
                      <div className="mb-4 space-y-2 border-l-2 border-zinc-200 pl-4 text-sm [overflow-wrap:anywhere] sm:ml-8">
                        <p><span className="ui-meta">Service </span>{item.base_url || item.url}</p>
                        {item.spec_url && <p><span className="ui-meta">Specification </span>{item.spec_url}</p>}
                        <p><span className="ui-meta">Tools </span><code>{item.name}.*</code>{item.builtin && " · Built in"}</p>
                        {!!item.required_secrets?.length && <p><span className="ui-meta">Required secrets </span>{item.required_secrets.join(", ")}</p>}
                        <div className="flex flex-wrap items-center gap-2">
                          {!item.ready && <button className="ui-secondary" onClick={() => { enable.reset(); syncSecretsMut.reset(); setSetupName(item.name); }}>Configure</button>}
                          <details>
                            <summary className="cursor-pointer py-3 text-zinc-600">More actions</summary>
                            <button className="ui-danger" onClick={() => { deleteIntMut.reset(); setDeleteName(item.name); }}>Delete integration</button>
                          </details>
                        </div>
                      </div>
                    </details>
                  ))}
                </div>
              </section>
            )
          )}
          <section>
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
              <h2 className="ui-section-title">Secrets <span className="ui-meta">{secretCount}</span></h2>
              <button className="ui-secondary" disabled={syncSecretsMut.isPending} onClick={() => syncSecretsMut.mutate()}>
                <RefreshCw size={15} className={syncSecretsMut.isPending ? "animate-spin" : ""} />{syncSecretsMut.isPending ? "Syncing…" : "Sync from Infisical"}
              </button>
            </div>
            {syncSecretsMut.isError && <p role="alert" className="mb-3 text-sm text-red-700">Sync failed. Check Infisical access and retry.</p>}
            {secretNames.length ? (
              <details className="group border-t border-zinc-200">
                <summary className="ui-row cursor-pointer list-none border-0">
                  <KeyRound size={18} className="text-zinc-600" />
                  <span className="flex-1 font-medium">View secret names</span>
                  <ChevronRight size={16} className="text-zinc-500 group-open:rotate-90" />
                </summary>
                <p className="ui-meta mb-3">{secrets?.source || "Infisical"} · Values stay private.</p>
                {secretNames.length > 1 && <input className="ui-field mb-3 max-w-sm" aria-label="Filter secret names" placeholder="Filter secret names" value={secretFilter} onChange={e => setSecretFilter(e.target.value)} />}
                {!filteredSecretNames.length && <p className="ui-meta">No matching secret names.</p>}
                <ul className="space-y-2 font-mono text-[13px] [overflow-wrap:anywhere]">{filteredSecretNames.map(name => <li key={name}>{name}</li>)}</ul>
              </details>
            ) : <p className="ui-meta">Sync to make secret names available when connecting a service.</p>}
          </section>
        </div>
      </div>

      {setup && (
        <Dialog title={"Configure " + setup.name} onClose={() => setSetupName("")} busy={syncSecretsMut.isPending || enable.isPending}>
          <div className="space-y-4 [overflow-wrap:anywhere]">
            {setup.ready ? <p role="status">Ready to use.</p> : setup.builtin || setup.missing_secrets?.length ? <>
              {!!setup.missing_secrets?.length && <>
                <p>Add these missing secrets in Infisical, then sync.</p>
                <ul className="list-disc pl-5 font-mono">{setup.missing_secrets.map(name => <li key={name}>{name}</li>)}</ul>
              </>}
              <p>Sync checks all integrations and enables built-in services with the required secrets.</p>
              <button className="ui-primary" disabled={syncSecretsMut.isPending} onClick={() => syncSecretsMut.mutate()}>{syncSecretsMut.isPending ? "Syncing…" : "Sync from Infisical"}</button>
              {syncSecretsMut.isError && <p role="alert">Sync failed. Check Infisical access and retry.</p>}
            </> : <>
              <p>Enable {setup.name} with its saved settings at {setup.base_url || setup.url}.</p>
              <button className="ui-primary" disabled={enable.isPending} onClick={() => enable.mutate(setup)}>{enable.isPending ? "Enabling…" : "Enable integration"}</button>
              {enable.isError && <p role="alert">Could not enable this integration. Check its configuration and retry.</p>}
            </>}
          </div>
        </Dialog>
      )}
      {deleteName && (
        <Dialog title={`Delete ${deleteName}?`} onClose={() => setDeleteName("")} busy={deleteIntMut.isPending}>
          <p className="text-sm text-zinc-700">Agents using this integration will lose access to its tools.</p>
          {deleteIntMut.isError && <p role="alert" className="mt-3 text-xs text-red-700">Could not delete this integration. Try again.</p>}
          <div className="mt-5 flex justify-end gap-3">
            <button data-autofocus disabled={deleteIntMut.isPending} onClick={() => setDeleteName("")} className="ui-secondary">Cancel</button>
            <button disabled={deleteIntMut.isPending} onClick={() => deleteIntMut.mutate(deleteName)} className="ui-primary bg-red-700 enabled:hover:bg-red-800">Delete integration</button>
          </div>
        </Dialog>
      )}

      {codexLogin && (
        <Dialog title="Sign in with ChatGPT" onClose={closeCodexLogin} busy={completeCodexLoginMut.isPending}>
          <form
            className="space-y-4 text-sm text-zinc-700"
            onSubmit={(event) => {
              event.preventDefault();
              if (callbackUrl.trim()) completeCodexLoginMut.mutate(callbackUrl.trim());
            }}
          >
            <p>1. Open ChatGPT and approve Flockr.</p>
            <button type="button" className="underline" disabled={startCodexLoginMut.isPending} onClick={() => startCodexLoginMut.mutate(true)}>Use a different account</button>
            <a href={codexLogin.url} target="_blank" rel="noopener noreferrer" className="ui-primary inline-flex w-full items-center justify-center gap-2">
              Open ChatGPT sign-in
              <ExternalLink size={15} />
            </a>
            <p>2. Your browser then shows a page that fails to load. That is expected. Copy its full address and paste it here.</p>
            <label className="block">
              <span className="mb-1 block text-xs font-medium text-zinc-600">Address of the page that failed to load</span>
              <input
                className="ui-field w-full"
                value={callbackUrl}
                onChange={(event) => setCallbackUrl(event.target.value)}
                placeholder="http://127.0.0.1:1455/auth/callback?..."
                autoComplete="off"
                spellCheck={false}
              />
            </label>
            {completeCodexLoginMut.isError && (
              <p role="alert" className="text-red-700">
                {completeCodexLoginMut.error instanceof Error ? completeCodexLoginMut.error.message : "Could not finish sign-in."}
                {" "}
                <button type="button" className="underline" onClick={() => startCodexLoginMut.mutate(false)}>Start again</button>
              </p>
            )}
            <div className="flex justify-end gap-2">
              <button type="button" onClick={closeCodexLogin} disabled={completeCodexLoginMut.isPending} className="ui-secondary">Cancel</button>
              <button type="submit" disabled={!callbackUrl.trim() || completeCodexLoginMut.isPending} className="ui-primary">
                {completeCodexLoginMut.isPending ? "Finishing…" : "Finish sign-in"}
              </button>
            </div>
          </form>
        </Dialog>
      )}
      {welcomeOpen && (
        <Dialog title="You're using your ChatGPT plan" onClose={() => setWelcomeOpen(false)}>
          <div className="space-y-4 text-sm text-zinc-700">
            <p>Eligible AI requests in Flockr now use your ChatGPT plan. You can manage usage in ChatGPT settings.</p>
            <div className="flex justify-end">
              <button type="button" className="ui-primary" onClick={() => setWelcomeOpen(false)}>Got it</button>
            </div>
          </div>
        </Dialog>
      )}
      {newIntOpen && (
        <AddIntegrationModal secrets={secrets} onClose={() => setNewIntOpen(false)} onFlash={onFlash} />
      )}
    </>
  );
}
