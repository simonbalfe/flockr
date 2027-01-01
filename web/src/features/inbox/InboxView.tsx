import { MessageResponse } from "../../components/ai-elements/message";
import { Failure, Markdown } from "../issues/SnapperTaskDialog";
import { webUrl } from "../issues/snapper";
import { useAnswerSnapper, type ExternalDecision, type ExternalDecisions } from "./externalDecisions";
import { useState, type ReactNode } from "react";
import { demoMode, useDemo } from "../issues/useWorkDemo";
import { useMutation } from "@tanstack/react-query";
import { api } from "../../api/v1";
import { ArrowUpRight, ChevronDown, ChevronRight, CircleAlert, Maximize2 } from "lucide-react";
import { EmptyState, LoadingState, PageHeader, SectionTitle } from "../../components/app-kit";
import { Dialog } from "../../components/Dialog";
import type { DecisionRow } from "../../db/collections";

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

function parseDecisionOptions(options: string[] | string): string[] {
  if (Array.isArray(options) && options.length > 0) {
    return options.map(String);
  }
  if (typeof options === "string" && options) {
    try {
      const parsed = JSON.parse(decodeBase64UTF8(options));
      if (Array.isArray(parsed) && parsed.length > 0) return parsed.map(String);
    } catch {
      try {
        const parsed = JSON.parse(options);
        if (Array.isArray(parsed) && parsed.length > 0) return parsed.map(String);
      } catch {
        return [];
      }
    }
  }
  return [];
}

const Source = ({ name }: { name: string }) => (
  <span className="mb-1 inline-block rounded-md bg-zinc-100 px-1.5 py-0.5 text-xs font-medium text-zinc-600">{name}</span>
);

function Details({ children }: { children: ReactNode }) {
  return (
    <details className="mt-1 max-w-prose">
      <summary className="cursor-pointer py-2 font-medium text-zinc-600 hover:text-zinc-950">Decision details</summary>
      {children}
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
      <Source name={d.source} />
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

  const options = parseDecisionOptions(d.options);
  const diagram = d.diagram?.trim();
  return (
    <div className="min-w-0 py-4 text-sm [overflow-wrap:anywhere]">
      {source && <Source name={source} />}
      <h3 className="font-semibold">{d.title}</h3>
      {d.context && <Details><MessageResponse mode="static" className="leading-relaxed">{d.context}</MessageResponse></Details>}
      {diagram && <DecisionDiagram title={d.title} diagram={diagram} />}
      {resolveDecisionMut.isSuccess ? <p role="status">Resolved · {resolveDecisionMut.variables.chosen}</p> :
        <div className="mt-2 flex flex-wrap gap-2 max-sm:flex-col">
          {!options.length && <p role="alert">Options unavailable. Refresh before deciding.</p>}
          {options.map(opt => (
            <button type="button" key={opt} disabled={resolveDecisionMut.isPending}
              className="ui-secondary"
              onClick={() => resolveDecisionMut.mutate({ id: d.id, chosen: opt })}>
              {resolveDecisionMut.isPending && resolveDecisionMut.variables.chosen === opt ? "Saving…" : opt}
            </button>
          ))}
        </div>}
      {resolveDecisionMut.isError && <p role="alert" className="mt-2 text-red-700">Could not confirm your decision. Check the inbox before trying again.</p>}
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
