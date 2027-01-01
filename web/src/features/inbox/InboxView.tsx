import { Streamdown } from "streamdown/core";
import { streamdownCodePlugin } from "../../lib/code-highlight";
import { Failure, Markdown } from "../issues/SnapperTaskDialog";
import { webUrl } from "../issues/snapper";
import { useAnswerSnapper, type ExternalDecision, type ExternalDecisions } from "./externalDecisions";
import { createContext, useContext, useState, type ReactNode } from "react";
import { demoMode, useDemo } from "../issues/useWorkDemo";
import { useMutation } from "@tanstack/react-query";
import { api } from "../../api/v1";
import { AlertTriangle, ArrowUpRight, ChevronDown, ChevronRight, CircleAlert, Maximize2 } from "lucide-react";
import { EmptyState, LoadingState, PageHeader, SectionTitle } from "../../components/app-kit";
import { Dialog } from "../../components/Dialog";
import type { DecisionBrief, DecisionOptionDetail, DecisionRow } from "../../db/collections";

export interface InboxViewProps {
  decisions: DecisionRow[];
  external: ExternalDecisions;
  onFlash: (msg: string) => void;
}

function decodeBase64UTF8(raw: string): string {
  const bin = atob(raw);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return new TextDecoder().decode(bytes);
}

function formatDecisionKey(num?: number | string): string | null {
  if (num == null) return null;
  const raw = String(num).trim();
  if (!raw) return null;
  const parsed = Number(raw);
  if (!Number.isInteger(parsed) || parsed <= 0) return null;
  return `D-${parsed}`;
}

function parseJsonValue(raw: string): unknown {
  try {
    return JSON.parse(decodeBase64UTF8(raw));
  } catch {
    try {
      return JSON.parse(raw);
    } catch {
      return null;
    }
  }
}

function parseDecisionOptions(options: string[] | string): string[] {
  if (Array.isArray(options) && options.length > 0) {
    return options.map(String);
  }
  if (typeof options === "string" && options) {
    const parsed = parseJsonValue(options);
    if (Array.isArray(parsed) && parsed.length > 0) return parsed.map(String);
  }
  return [];
}

function nonEmptyString(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return trimmed ? trimmed : undefined;
}

function parseDecisionBrief(raw: DecisionRow["brief"]): DecisionBrief | null {
  if (!raw) return null;
  const candidate = typeof raw === "string" ? (raw.trim() ? parseJsonValue(raw.trim()) : null) : raw;
  if (typeof candidate !== "object" || candidate === null || Array.isArray(candidate)) {
    return null;
  }
  const obj = candidate as Record<string, unknown>;
  const summary = nonEmptyString(obj.summary);
  const externalWrite = nonEmptyString(obj.external_write);
  const risks = nonEmptyString(obj.risks);
  const undo = nonEmptyString(obj.undo);
  let options: DecisionOptionDetail[] | undefined;
  if (Array.isArray(obj.options)) {
    const parsedOptions: DecisionOptionDetail[] = [];
    for (const entry of obj.options) {
      if (typeof entry !== "object" || entry === null || Array.isArray(entry)) continue;
      const item = entry as Record<string, unknown>;
      const label = nonEmptyString(item.label);
      if (!label) continue;
      parsedOptions.push({
        label,
        does: typeof item.does === "string" ? item.does.trim() : "",
        follows: typeof item.follows === "string" ? item.follows.trim() : "",
        recommended: item.recommended === true,
        destructive: item.destructive === true,
      });
    }
    if (parsedOptions.length > 0) options = parsedOptions;
  }
  if (!summary && !externalWrite && !options && !risks && !undo) return null;
  return {
    summary,
    external_write: externalWrite,
    options,
    risks,
    undo,
  };
}

function safeDecisionUrl(url: string): string | undefined {
  try {
    const parsed = new URL(url);
    return ["http:", "https:", "mailto:"].includes(parsed.protocol) ? parsed.href : undefined;
  } catch {
    return undefined;
  }
}

const DecisionInLink = createContext(false);

function DecisionLink({ href, children }: { href?: string; children?: ReactNode }) {
  if (!href) return <>{children}</>;
  return (
    <DecisionInLink.Provider value>
      <a className="font-medium underline [overflow-wrap:anywhere]" href={href} target="_blank" rel="noopener noreferrer">
        {children}
      </a>
    </DecisionInLink.Provider>
  );
}

function DecisionImage({ src, alt }: { src?: string | Blob; alt?: string }) {
  const inLink = useContext(DecisionInLink);
  const address = typeof src === "string" ? src : "";
  const safe = address ? safeDecisionUrl(address) : undefined;
  const text = [alt, address].filter(Boolean).join(": ");
  if (inLink || !safe) return <>{alt || address}</>;
  return <DecisionLink href={safe}>{text}</DecisionLink>;
}

const DECISION_MARKDOWN_COMPONENTS = {
  a: DecisionLink,
  img: DecisionImage,
  source: () => null,
};
const DECISION_STREAMDOWN_PLUGINS = { code: streamdownCodePlugin };
const DECISION_STREAMDOWN_THEMES: [string, string] = ["github-light-default", "github-dark-default"];
const DECISION_STREAMDOWN_CONTROLS = { table: false, code: { copy: true, download: false } };

function DecisionMarkdown({ children }: { children: string }) {
  return (
    <Streamdown
      mode="static"
      controls={DECISION_STREAMDOWN_CONTROLS}
      plugins={DECISION_STREAMDOWN_PLUGINS}
      shikiTheme={DECISION_STREAMDOWN_THEMES}
      urlTransform={safeDecisionUrl}
      components={DECISION_MARKDOWN_COMPONENTS}
      className="md size-full text-sm leading-relaxed text-zinc-800 [&>*:first-child]:mt-0 [&>*:last-child]:mb-0 [&_h1]:mt-3 [&_h1]:mb-1.5 [&_h1]:text-base [&_h1]:font-semibold [&_h2]:mt-3 [&_h2]:mb-1.5 [&_h2]:text-sm [&_h2]:font-semibold [&_h3]:mt-2.5 [&_h3]:mb-1 [&_h3]:text-sm [&_h3]:font-semibold [&_div:has(>table)]:!max-h-none [&_div:has(>table)]:!overflow-y-visible"
    >
      {children}
    </Streamdown>
  );
}

const KeyBadge = ({ label }: { label: string }) => (
  <span className="inline-flex items-center rounded-md border border-slate-300 bg-slate-100 px-2 py-0.5 font-mono text-xs font-bold tracking-tight text-slate-900 dark:border-slate-600 dark:bg-slate-800 dark:text-slate-100">
    {label}
  </span>
);

const Source = ({ name }: { name: string }) => (
  <span className="inline-flex items-center rounded-md bg-slate-100 px-1.5 py-0.5 text-xs font-medium text-slate-700 dark:bg-slate-800 dark:text-slate-300">
    {name}
  </span>
);

function Details({ label = "Decision details", children }: { label?: string; children: ReactNode }) {
  return (
    <details className="mt-2 max-w-2xl">
      <summary className="cursor-pointer py-1.5 text-sm font-medium text-slate-700 hover:text-slate-950 dark:text-slate-300 dark:hover:text-white">
        {label}
      </summary>
      <div className="mt-1.5">{children}</div>
    </details>
  );
}

function Answer({ decision: d, onFlash }: { decision: ExternalDecision; onFlash: (msg: string) => void }) {
  const [text, setText] = useState("");
  const send = useAnswerSnapper(d, () => onFlash("Answer sent to "+d.source));
  return (
    <form className="mt-2 flex max-w-prose flex-col items-start gap-2 max-sm:items-stretch"
      onSubmit={e => { e.preventDefault(); send.mutate(text); }}>
      <textarea rows={3} maxLength={20000} value={text} onChange={e => setText(e.target.value)} readOnly={send.isPending}
        aria-label={"Your answer to "+d.task} placeholder="Your answer"
        className="w-full rounded-md border border-zinc-300 bg-white p-2 text-base sm:text-sm dark:border-border dark:bg-card" />
      <button type="submit" className="ui-primary" disabled={send.isPending || !text.trim()}>
        {send.isPending ? "Sending…" : "Send answer"}
      </button>
      {send.isError && <p role="alert" className="text-red-700">Not confirmed: {send.error.message}. Your text is still here.</p>}
    </form>
  );
}

function External({ decision: d, onFlash }: { decision: ExternalDecision; onFlash: (msg: string) => void }) {
  const url = webUrl(d.url);
  return (
    <div className="min-w-0 py-4 text-sm [overflow-wrap:anywhere]">
      <div className="mb-1.5 flex flex-wrap items-center gap-2">
        {d.task && <KeyBadge label={d.task} />}
        <Source name={d.source} />
      </div>
      <h3 className="font-semibold">{d.title}</h3>
      {d.asked_by && <p className="ui-meta">Asked by {d.asked_by}</p>}
      {d.context && <Details><Markdown base={d.url}>{d.context}</Markdown></Details>}
      {!!d.options.length && <ul className="mt-2 list-disc pl-5">
        {d.options.map(opt => <li key={opt}>{opt}{opt === d.recommended && <span className="font-semibold"> (recommended)</span>}</li>)}
      </ul>}
      {d.kind === "question" && <Answer decision={d} onFlash={onFlash} />}
      {url && <a className="ui-secondary mt-2 max-sm:w-full" href={url} target="_blank" rel="noopener noreferrer">Open {d.kind === "request" ? "request" : "task"} in {d.source} <ArrowUpRight size={15} /></a>}
    </div>
  );
}

function DecisionDiagram({ title, diagram }: { title: string; diagram: string }) {
  const [open, setOpen] = useState(true);
  const [expanded, setExpanded] = useState(false);
  return (
    <div className="mt-3 overflow-hidden rounded-lg border border-zinc-200 bg-zinc-50 dark:border-border dark:bg-card">
      <div className="flex items-center justify-between gap-2 border-b border-zinc-200 px-3 py-1.5 text-xs dark:border-border">
        <button
          type="button"
          className="inline-flex items-center gap-1.5 font-medium text-zinc-700 hover:text-zinc-950 dark:text-zinc-300 dark:hover:text-zinc-50"
          aria-expanded={open}
          onClick={() => setOpen(v => !v)}
        >
          {open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
          Diagram
        </button>
        <button
          type="button"
          className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 font-medium text-zinc-600 hover:bg-zinc-200/70 hover:text-zinc-950 dark:text-zinc-300 dark:hover:bg-zinc-800 dark:hover:text-zinc-50"
          onClick={() => setExpanded(true)}
        >
          <Maximize2 size={12} />
          Expand
        </button>
      </div>
      {open && (
        <iframe
          srcDoc={diagram}
          sandbox=""
          title={`Diagram for ${title}`}
          className="block h-[460px] w-full border-0"
          style={{ backgroundColor: "#ffffff" }}
        />
      )}
      {expanded && (
        <Dialog title={title} onClose={() => setExpanded(false)} className="max-w-[94vw]">
          <iframe
            srcDoc={diagram}
            sandbox=""
            title={`Diagram for ${title}`}
            className="block h-[82vh] w-full rounded-md border border-zinc-200"
            style={{ backgroundColor: "#ffffff" }}
          />
        </Dialog>
      )}
    </div>
  );
}

export function Decision({ decision: d, source, onFlash }: { decision: DecisionRow; source?: string; onFlash: (msg: string) => void }) {
  const demo = useDemo();
  const resolveDecisionMut = useMutation({
    mutationFn: async (input: { id: string; chosen: string }) => {
      if (demoMode) return demo.resolve(input.id);
      const { error } = await api.POST("/api/v1/decisions/{id}/resolve", {
        params: { path: { id: input.id } },
        body: { chosen: input.chosen },
      });
      if (error) throw new Error("Failed to resolve decision");
    },
    onSuccess: () => {
      onFlash("Decision resolved");
    },
  });

  const decisionKey = formatDecisionKey(d.number);
  const brief = parseDecisionBrief(d.brief);
  const externalWrite = brief?.external_write?.trim() ?? "";
  const externalWriteIsNone = externalWrite.toLowerCase() === "none";
  const externalWriteYes = externalWrite !== "" && !externalWriteIsNone;
  const optionItems: DecisionOptionDetail[] = brief?.options?.length
    ? brief.options
    : parseDecisionOptions(d.options).map(label => ({
        label,
        does: "",
        follows: "",
        recommended: false,
        destructive: false,
      }));
  const diagram = d.diagram?.trim();

  return (
    <div className="min-w-0 py-4 text-sm [overflow-wrap:anywhere]">
      {(decisionKey || source) && (
        <div className="mb-1.5 flex flex-wrap items-center gap-2">
          {decisionKey && <KeyBadge label={decisionKey} />}
          {source && <Source name={source} />}
        </div>
      )}

      <h3 className="text-base font-semibold leading-snug text-zinc-950">{d.title}</h3>
      {brief?.summary && (
        <p className="mt-1.5 max-w-2xl text-sm leading-relaxed text-zinc-700">
          <span className="font-semibold text-zinc-950">In short: </span>
          {brief.summary}
        </p>
      )}

      {brief != null && (
        <div className="mt-2.5 flex flex-wrap items-center gap-2">
          {externalWriteYes ? (
            <span className="inline-flex items-center gap-1.5 rounded-md border border-amber-400 bg-amber-100 px-2.5 py-1 text-xs font-semibold text-amber-950 dark:border-amber-700 dark:bg-amber-950 dark:text-amber-100">
              <AlertTriangle size={14} className="shrink-0" aria-hidden="true" />
              <span>Changes something outside? Yes: {externalWrite}</span>
            </span>
          ) : (
            <span className="inline-flex items-center gap-1.5 rounded-md border border-slate-300 bg-slate-100 px-2.5 py-1 text-xs font-medium text-slate-800 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200">
              <span>Changes something outside? {externalWriteIsNone ? "No" : "Not stated"}</span>
            </span>
          )}
        </div>
      )}

      {resolveDecisionMut.isSuccess ? (
        <p role="status" className="mt-3 text-sm font-medium text-emerald-800 dark:text-emerald-300">
          {decisionKey ? `${decisionKey} resolved` : "Resolved"} · {resolveDecisionMut.variables.chosen}
        </p>
      ) : (
        <div className="mt-3 flex max-w-2xl flex-col gap-2.5">
          {!optionItems.length && <p role="alert">Options unavailable. Refresh before deciding.</p>}
          {optionItems.map((opt, idx) => {
            const isRecommended = Boolean(opt.recommended);
            const isDestructive = Boolean(opt.destructive);
            const buttonClasses = isRecommended
              ? "border-emerald-800 bg-emerald-700 text-white enabled:hover:bg-emerald-800 dark:border-emerald-500 dark:bg-emerald-700 dark:text-white dark:enabled:hover:bg-emerald-800"
              : isDestructive
                ? "border-red-400 bg-red-50 text-red-950 enabled:hover:bg-red-100 dark:border-red-700 dark:bg-red-950 dark:text-red-50 dark:enabled:hover:bg-red-900"
                : "border-blue-300 bg-blue-50 text-slate-950 enabled:hover:bg-blue-100 dark:border-blue-800 dark:bg-blue-950 dark:text-blue-50 dark:enabled:hover:bg-blue-900";
            const subClasses = isRecommended
              ? "text-emerald-50"
              : isDestructive
                ? "text-red-900 dark:text-red-100"
                : "text-slate-700 dark:text-blue-200";
            const subLabelClasses = isRecommended
              ? "font-semibold text-white"
              : isDestructive
                ? "font-semibold text-red-950 dark:text-white"
                : "font-semibold text-slate-950 dark:text-white";
            const saving = resolveDecisionMut.isPending && resolveDecisionMut.variables?.chosen === opt.label;
            return (
              <button
                type="button"
                key={`${opt.label}-${idx}`}
                disabled={resolveDecisionMut.isPending}
                className={`min-h-[48px] w-full rounded-lg border px-4 py-3 text-left disabled:opacity-50 ${buttonClasses}`}
                onClick={() => resolveDecisionMut.mutate({ id: d.id, chosen: opt.label })}
              >
                <span className="flex flex-wrap items-center gap-2">
                  <span className="text-sm font-semibold leading-snug">{saving ? "Saving…" : opt.label}</span>
                  {isRecommended && (
                    <span className="inline-flex items-center rounded bg-emerald-950/60 px-2 py-0.5 text-xs font-semibold text-white">
                      Recommended
                    </span>
                  )}
                  {isDestructive && (
                    <span className="inline-flex items-center rounded bg-red-700 px-2 py-0.5 text-xs font-semibold text-white dark:bg-red-600 dark:text-white">
                      Cannot undo
                    </span>
                  )}
                </span>
                {opt.does && (
                  <span className={`mt-1 block text-[13px] leading-snug ${subClasses}`}>
                    <span className={subLabelClasses}>What it does: </span>
                    {opt.does}
                  </span>
                )}
                {opt.follows && (
                  <span className={`mt-0.5 block text-[13px] leading-snug ${subClasses}`}>
                    <span className={subLabelClasses}>What follows: </span>
                    {opt.follows}
                  </span>
                )}
              </button>
            );
          })}
        </div>
      )}

      {resolveDecisionMut.isError && (
        <p role="alert" className="mt-2 text-red-700 dark:text-red-400">
          Could not confirm your decision. Check the inbox before trying again.
        </p>
      )}

      {(brief?.risks || brief?.undo) && (
        <dl className="mt-3 max-w-2xl space-y-1.5 rounded-lg border border-slate-200 bg-slate-50 px-3.5 py-2.5 text-[13px] leading-relaxed text-slate-800 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200">
          {brief.risks && (
            <div>
              <dt className="inline font-semibold text-slate-950 dark:text-white">What could go wrong: </dt>
              <dd className="inline">{brief.risks}</dd>
            </div>
          )}
          {brief.undo && (
            <div>
              <dt className="inline font-semibold text-slate-950 dark:text-white">How to undo it: </dt>
              <dd className="inline">{brief.undo}</dd>
            </div>
          )}
        </dl>
      )}

      {d.context && (
        <Details label="More detail">
          <DecisionMarkdown>{d.context}</DecisionMarkdown>
        </Details>
      )}
      {diagram && <DecisionDiagram title={d.title} diagram={diagram} />}
    </div>
  );
}

export function InboxView({ decisions, external, onFlash }: InboxViewProps) {
  const tag = external.items.length ? "Flockr" : undefined;
  const rows = [
    ...decisions.map(d => ({ key: d.id, at: Date.parse(d.created_at), node: <Decision key={d.id} decision={d} source={tag} onFlash={onFlash} /> })),
    ...external.items.map(d => ({ key: d.source + d.id, at: Date.parse(d.asked_at), node: <External key={d.source + d.id} decision={d} onFlash={onFlash} /> })),
  ].sort((a, b) => a.at - b.at);
  return (
    <>
      <PageHeader title="Inbox" />
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="workspace-body">
          {external.error && <Failure message={external.error} onRetry={external.retry} />}
          {rows.length ? (
            <section>
              <SectionTitle count={rows.length}>
                <CircleAlert className="text-amber-700" size={18} />Needs you
              </SectionTitle>
              <div className="ui-list">{rows.map(row => row.node)}</div>
            </section>
          ) : external.pending ? <LoadingState label="Getting decisions…" />
            : !external.error && <EmptyState title="No decisions waiting" description="Agent requests will appear here." />}
        </div>
      </div>
    </>
  );
}
