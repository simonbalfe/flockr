import { useMemo, type ComponentProps } from "react";
import { useQuery } from "@tanstack/react-query";
import { CodeViewer, CopyCodeButton } from "../../components/CodeBlock";
import { MessageResponse, type MessageResponseProps } from "../../components/ai-elements/message";
import { languageFromPath, languageLabel } from "../../lib/code-highlight";
import { stripFrontmatter, type CoreDoc } from "../../lib/flockr-helpers";
import { appFetch } from "../../lib/preview";

export interface SkillLintIssue {
  path: string;
  severity: "error" | "warn";
  rule: string;
  message: string;
}

interface SkillLintReport {
  issues: SkillLintIssue[];
}

export function useSkillLint() {
  const query = useQuery({
    queryKey: ["v1", "docs-lint"],
    queryFn: async (): Promise<SkillLintReport> => {
      const resp = await appFetch("/api/v1/docs/lint");
      if (!resp.ok) throw new Error("Could not check skills");
      return (await resp.json()) as SkillLintReport;
    },
  });
  const issuesByPath = useMemo(() => {
    const map = new Map<string, SkillLintIssue[]>();
    for (const issue of query.data?.issues ?? []) map.set(issue.path, [...(map.get(issue.path) ?? []), issue]);
    return map;
  }, [query.data]);
  return { query, issuesByPath };
}

const outsideLink = /^([a-z][a-z0-9+.-]*:|\/\/|#)/i;

function linkTo(onOpenFile: (href: string) => void): MessageResponseProps["components"] {
  function DocLink({ href = "", children }: ComponentProps<"a">) {
    const className = "font-medium text-blue-700 underline underline-offset-2 [overflow-wrap:anywhere]";
    if (!href || outsideLink.test(href)) return <a href={href} target="_blank" rel="noreferrer" className={className}>{children}</a>;
    return <button type="button" className={`${className} text-left`} onClick={() => onOpenFile(href)}>{children}</button>;
  }
  return { a: DocLink } as MessageResponseProps["components"];
}

export function DocContent({ doc, issues = [], showMeta = true, onOpenFile }: {
  doc: CoreDoc;
  issues?: SkillLintIssue[];
  showMeta?: boolean;
  onOpenFile?: (href: string) => void;
}) {
  const { meta, content, codeLang } = useMemo(() => {
    const lang = languageFromPath(doc.path);
    if (lang && lang !== "markdown" && lang !== "mdx") {
      return { meta: {} as Record<string, string>, content: doc.body, codeLang: lang };
    }
    return { ...stripFrontmatter(doc.body), codeLang: null };
  }, [doc]);

  return (
    <>
      {issues.length > 0 && (
        <div className="mb-4 max-w-3xl rounded-md border border-amber-200 bg-amber-50 px-4 py-2.5 text-xs text-amber-950">
          <div className="font-semibold">Needs review</div>
          <ul className="mt-1 space-y-1">
            {issues.map((issue) => <li key={issue.rule + issue.message}>{issue.message}</li>)}
          </ul>
        </div>
      )}
      {showMeta && (meta.name || meta.description) && (
        <div className="mb-5 max-w-3xl rounded-md border border-zinc-200 bg-zinc-50 px-4 py-2.5 text-xs text-zinc-600">
          {meta.name && <div className="font-mono text-xs font-bold text-zinc-950">{meta.name}</div>}
          {meta.description && <p className={meta.name ? "mt-0.5 text-zinc-700" : "text-zinc-800"}>{meta.description}</p>}
        </div>
      )}
      {codeLang ? (
        <div className="max-w-4xl overflow-hidden rounded-lg border border-zinc-200 dark:border-[#242429]">
          <div className="flex items-center justify-between gap-2 border-b border-zinc-200 bg-zinc-50 px-4 py-1.5 font-mono text-xs text-zinc-600 dark:border-[#242429] dark:bg-[#1b1b1f]">
            <span>{languageLabel(codeLang)}</span>
            <CopyCodeButton code={content} />
          </div>
          <CodeViewer code={content} path={doc.path} />
        </div>
      ) : (
        <article className="max-w-3xl text-sm leading-7 text-zinc-800 [&_h1]:text-xl [&_h2]:text-lg [&_h3]:text-base">
          <MessageResponse mode="static" {...(onOpenFile ? { components: linkTo(onOpenFile) } : {})}>{content}</MessageResponse>
        </article>
      )}
    </>
  );
}
