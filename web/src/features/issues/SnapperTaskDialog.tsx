import { createContext, useContext, type ReactNode } from "react";
import { ArrowUpRight } from "lucide-react";
import { MessageResponse } from "../../components/ai-elements/message";
import { LoadingState, SectionTitle } from "../../components/app-kit";
import { Dialog } from "../../components/Dialog";
import { KindTag, PriorityTag } from "./issueFields";
import { nameKey, statusLabel } from "./issueRows";
import { useSnapperTask, webUrl, type SnapperTask } from "./snapper";

const day = (value: string) => {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
};
const InLink = createContext(false);

function TextLink({ href, children }: { href?: string; children?: ReactNode }) {
  if (!href) return <>{children}</>;
  return (
    <InLink.Provider value>
      <a className="font-medium underline [overflow-wrap:anywhere]" href={href} target="_blank" rel="noopener noreferrer">{children}</a>
    </InLink.Provider>
  );
}

function ImageAddress({ src, alt }: { src?: string | Blob; alt?: string }) {
  const inLink = useContext(InLink);
  const address = typeof src === "string" ? src : "";
  const text = [alt, address].filter(Boolean).join(": ");
  return inLink ? <>{alt || address}</> : <TextLink href={address}>{text}</TextLink>;
}

const COMPONENTS = { a: TextLink, img: ImageAddress, source: () => null };

const resolveFrom = (base: string) => (url: string) => {
  try {
    const next = new URL(url, webUrl(base) || undefined);
    return ["http:", "https:", "mailto:"].includes(next.protocol) ? next.href : undefined;
  } catch {
    return undefined;
  }
};

export function Markdown({ base, children }: { base: string; children: string }) {
  return <div><MessageResponse mode="static" className="leading-relaxed" urlTransform={resolveFrom(base)} components={COMPONENTS}>{children}</MessageResponse></div>;
}

export function Failure({ message, onRetry }: { message: string; onRetry: () => void }) {
  return (
    <div role="alert" className="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-lg bg-amber-50 px-4 py-3 text-sm text-amber-950 [overflow-wrap:anywhere]">
      <span className="min-w-0">{message}</span>
      <button type="button" className="ui-secondary" onClick={onRetry}>Retry</button>
    </div>
  );
}

function Meta({ task }: { task: SnapperTask }) {
  return (
    <>
      <span>{statusLabel(task.status)}</span>
      {task.priority && <PriorityTag value={nameKey(task.priority)} />}
      {task.category?.split(", ").map(category => <KindTag key={category} value={nameKey(category)} />)}
      <span>{task.assignee || "Unassigned"}</span>
    </>
  );
}

export function SnapperTaskDialog({ task, onClose }: { task: SnapperTask; onClose: () => void }) {
  const query = useSnapperTask(task.identifier);
  const detail = query.data;
  const shown = detail?.task ?? task;
  const url = webUrl(shown.url);
  return (
    <Dialog title={shown.identifier} onClose={onClose} className="max-w-2xl">
      <div className="space-y-4 [overflow-wrap:anywhere]">
        <h3 className="text-lg font-semibold">{shown.title}</h3>
        <div className="ui-meta flex flex-wrap items-center gap-x-3 gap-y-1">
          <Meta task={shown} />
          {shown.system && <span>{shown.system}</span>}
          {shown.due_date && <span>Due {day(shown.due_date)}</span>}
          <span>Updated {day(shown.updated_at)}</span>
        </div>
        {url && <a className="ui-primary" href={url} target="_blank" rel="noopener noreferrer">Open in Snapper <ArrowUpRight size={15} /></a>}
        {query.isError && <Failure message={query.error.message} onRetry={() => void query.refetch()} />}
        {!detail ? query.isFetching && <LoadingState label="Getting task…" /> : (
          <>
            {detail.description ? <Markdown base={shown.url}>{detail.description}</Markdown> : <p>No description.</p>}
            {!!detail.pulls.length && (
              <section className="border-t border-zinc-200 pt-4">
                <SectionTitle count={detail.pulls.length}>Pull requests</SectionTitle>
                <ul className="ui-list">
                  {detail.pulls.map(pull => (
                    <li key={pull.ref} className="ui-row">
                      <div className="min-w-0 flex-1">
                        {webUrl(pull.url)
                          ? <a className="font-semibold hover:underline" href={webUrl(pull.url)} target="_blank" rel="noopener noreferrer">{pull.title || pull.ref}</a>
                          : <span className="font-semibold">{pull.title || pull.ref}</span>}
                        <div className="ui-meta mt-1 flex flex-wrap gap-x-3 gap-y-1">
                          <span>{pull.ref}</span>
                          {pull.state && <span>State: {pull.state.replaceAll("_", " ")}</span>}
                          {pull.review && <span>Review: {pull.review.replaceAll("_", " ")}</span>}
                          {pull.checks && <span>Checks: {pull.checks.replaceAll("_", " ")}</span>}
                        </div>
                      </div>
                    </li>
                  ))}
                </ul>
              </section>
            )}
            {!!detail.comments.length && (
              <section className="border-t border-zinc-200 pt-4">
                <SectionTitle count={detail.comments.length}>Comments</SectionTitle>
                <ul className="ui-list">
                  {detail.comments.map(comment => (
                    <li key={comment.id} className="py-3">
                      <div className="ui-meta mb-1">{comment.author} · {day(comment.created_at)}</div>
                      <Markdown base={shown.url}>{comment.body}</Markdown>
                    </li>
                  ))}
                </ul>
              </section>
            )}
          </>
        )}
      </div>
    </Dialog>
  );
}
