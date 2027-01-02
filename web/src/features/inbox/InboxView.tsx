import { Streamdown } from "streamdown/core";
import { streamdownCodePlugin } from "../../lib/code-highlight";
import { Failure, Markdown } from "../issues/SnapperTaskDialog";
import { webUrl } from "../issues/snapper";
import { useAnswerSnapper, type ExternalDecision, type ExternalDecisions } from "./externalDecisions";
import { createContext, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { demoMode, useDemo } from "../issues/useWorkDemo";
import { useMutation } from "@tanstack/react-query";
import { api } from "../../api/v1";
import { ArrowUpRight, ChevronDown, ChevronRight, CircleAlert, Maximize2 } from "lucide-react";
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

const Id = ({ label }: { label: string }) => (
  <span className="mr-1 whitespace-nowrap font-mono text-xs font-normal text-zinc-600">{label} </span>
);

function Details({ children }: { children: ReactNode }) {
  return (
    <details>
      <summary className="inline-flex min-h-11 cursor-pointer list-none items-center text-[13px] text-zinc-600 underline underline-offset-2 [&::-webkit-details-marker]:hidden">
        Details
      </summary>
      <div className="space-y-3 pb-1">{children}</div>
    </details>
  );
}

function Detail({ heading, children }: { heading: string; children: ReactNode }) {
  return (
    <div className="text-[13px] leading-relaxed text-zinc-700">
      <h4 className="font-semibold text-zinc-950">{heading}</h4>
      {children}
    </div>
  );
}

function outsideChange(externalWrite: string): string {
  const generic = /^(Customers?|The|Our|An?)\b/.test(externalWrite);
  return "Changes " + (generic ? externalWrite[0].toLowerCase() + externalWrite.slice(1) : externalWrite);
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
    <div className="min-w-0 max-w-2xl py-4 text-sm [overflow-wrap:anywhere]">
      <h3 className="text-base font-semibold leading-snug text-zinc-950">
        {d.task && <Id label={d.task} />}
        {d.title}
      </h3>
      <p className="mt-1 text-[13px] text-zinc-600">{d.source}{d.asked_by && ` · Asked by ${d.asked_by}`}</p>
      {!!d.options.length && <ul className="mt-2 list-disc pl-5">
        {d.options.map(opt => <li key={opt}>{opt}{opt === d.recommended && <span className="font-semibold"> (recommended)</span>}</li>)}
      </ul>}
      {d.kind === "question" && <Answer decision={d} onFlash={onFlash} />}
      {url && <a className="ui-secondary mt-2 max-sm:w-full" href={url} target="_blank" rel="noopener noreferrer">Open {d.kind === "request" ? "request" : "task"} in {d.source} <ArrowUpRight size={15} /></a>}
      {d.context && <div><Details><Markdown base={d.url}>{d.context}</Markdown></Details></div>}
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

export function Decision({ decision: d, onFlash }: { decision: DecisionRow; onFlash: (msg: string) => void }) {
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
  const consequences = optionItems.filter(opt => opt.follows);
  const hasDetails = Boolean(consequences.length || brief?.risks || brief?.undo || d.context || diagram);

  return (
    <div className="min-w-0 max-w-2xl py-4 text-sm [overflow-wrap:anywhere]">
      <h3 className="text-base font-semibold leading-snug text-zinc-950">
        {decisionKey && <Id label={decisionKey} />}
        {d.title}
      </h3>
      {brief?.summary && <p className="mt-1 text-sm leading-relaxed text-zinc-700">{brief.summary}</p>}

      {resolveDecisionMut.isSuccess ? (
        <p role="status" className="mt-3 text-sm font-medium text-emerald-800 dark:text-emerald-300">
          {decisionKey ? `${decisionKey} resolved` : "Resolved"} · {resolveDecisionMut.variables.chosen}
        </p>
      ) : (
        <div className="mt-3 flex flex-col gap-2">
          {!optionItems.length && <p role="alert">Options unavailable. Refresh before deciding.</p>}
          {optionItems.map((opt, idx) => {
            const saving = resolveDecisionMut.isPending && resolveDecisionMut.variables?.chosen === opt.label;
            return (
              <button
                type="button"
                key={`${opt.label}-${idx}`}
                disabled={resolveDecisionMut.isPending}
                className={`min-h-11 w-full rounded-lg border px-3.5 py-2 text-left disabled:opacity-50 ${
                  opt.recommended
                    ? "border-emerald-600 bg-emerald-50 text-emerald-950 enabled:hover:bg-emerald-100 dark:bg-emerald-950 dark:text-emerald-50 dark:enabled:hover:bg-emerald-900"
                    : "border-slate-300 bg-white text-zinc-900 enabled:hover:bg-slate-50 dark:border-slate-700 dark:enabled:hover:bg-slate-900"
                }`}
                onClick={() => resolveDecisionMut.mutate({ id: d.id, chosen: opt.label })}
              >
                <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="text-sm font-semibold leading-snug">{saving ? "Saving…" : opt.label}</span>
                  {opt.recommended && <span className="text-xs font-medium text-emerald-800 dark:text-emerald-300">Recommended</span>}
                  {opt.destructive && (
                    <span className="rounded bg-red-700 px-1.5 py-0.5 text-xs font-semibold text-white">Cannot undo</span>
                  )}
                </span>
                {opt.does && (
                  <span className={`mt-0.5 block text-[13px] leading-snug ${opt.recommended ? "text-emerald-900 dark:text-emerald-100" : "text-zinc-600"}`}>
                    {opt.does}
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

      {!externalWrite ? (
        <p className="mt-2.5 text-xs text-zinc-500">Outside changes not stated</p>
      ) : externalWrite.toLowerCase() !== "none" && (
        <p className="mt-2.5 text-[13px] font-medium text-amber-800 dark:text-amber-300">{outsideChange(externalWrite)}</p>
      )}

      {hasDetails && (
        <div>
          <Details>
            {!!consequences.length && (
              <Detail heading="If you choose">
                <ul className="list-disc pl-5">
                  {consequences.map(opt => <li key={opt.label}><span className="font-medium">{opt.label}.</span> {opt.follows}</li>)}
                </ul>
              </Detail>
            )}
            {brief?.risks && <Detail heading="Could go wrong"><p>{brief.risks}</p></Detail>}
            {brief?.undo && <Detail heading="To undo"><p>{brief.undo}</p></Detail>}
            {d.context && <DecisionMarkdown>{d.context}</DecisionMarkdown>}
            {diagram && <DecisionDiagram title={d.title} diagram={diagram} />}
          </Details>
        </div>
      )}
    </div>
  );
}

export function InboxView({ decisions, external, onFlash }: InboxViewProps) {
  const [picked, setPicked] = useState("");
  const scroller = useRef<HTMLDivElement>(null);
  const question = useRef<HTMLDivElement>(null);
  const rows = [
    ...decisions.map(d => ({ key: d.id, at: Date.parse(d.created_at), label: formatDecisionKey(d.number), title: d.title, node: <Decision key={d.id} decision={d} onFlash={onFlash} /> })),
    ...external.items.map(d => ({ key: d.source + d.id, at: Date.parse(d.asked_at), label: d.task, title: d.title, node: <External key={d.source + d.id} decision={d} onFlash={onFlash} /> })),
  ].sort((a, b) => a.at - b.at);
  const shown = rows.find(row => row.key === picked) ?? rows[0];
  const shownKey = shown?.key ?? "";
  useEffect(() => {
    if (!external.pending && shownKey !== picked) setPicked(shownKey);
  }, [external.pending, shownKey, picked]);
  useEffect(() => {
    scroller.current?.scrollTo({ top: 0 });
  }, [shownKey]);
  const next = rows.filter(row => row !== shown);
  const open = (key: string) => {
    setPicked(key);
    question.current?.focus({ preventScroll: true });
  };
  return (
    <>
      <PageHeader title="Inbox" />
      <div ref={scroller} className="min-h-0 flex-1 overflow-y-auto">
        <div className="workspace-body">
          {external.error && <Failure message={external.error} onRetry={external.retry} />}
          {shown ? (
            <section className="max-w-2xl">
              <SectionTitle count={rows.length}>
                <CircleAlert className="text-amber-700" size={18} />Needs you
              </SectionTitle>
              <div ref={question} tabIndex={-1} className="ui-list" aria-label={shown.title} role="group">{shown.node}</div>
              {!!next.length && (
                <div className="mt-1">
                  <h3 className="mb-1 text-[13px] font-semibold text-zinc-600">Next</h3>
                  <ul className="ui-list">
                    {next.map(row => (
                      <li key={row.key}>
                        <button type="button" onClick={() => open(row.key)} className="block min-h-11 w-full py-2.5 text-left text-sm text-zinc-800 [overflow-wrap:anywhere] hover:bg-zinc-50">
                          {row.label && <Id label={row.label} />}
                          {row.title}
                        </button>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </section>
          ) : external.pending ? <LoadingState label="Getting decisions…" />
            : !external.error && <EmptyState title="No decisions waiting" description="Agent requests will appear here." />}
        </div>
      </div>
    </>
  );
}
