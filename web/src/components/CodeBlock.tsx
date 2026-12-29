import { useEffect, useMemo, useState, type CSSProperties } from "react";
import { Check, Copy } from "lucide-react";
import type { HighlightResult, HighlightToken } from "streamdown/core";
import {
  createPlainResult,
  highlightCodeAsync,
  highlightCodeSync,
  languageFromPath,
  languageLabel,
  resolveLanguage,
} from "../lib/code-highlight";
import { cn } from "../lib/utils";

function useHighlightedTokens(code: string, lang: string | null): HighlightResult {
  const syncResult = useMemo(() => highlightCodeSync(code, lang), [code, lang]);
  const [asyncEntry, setAsyncEntry] = useState<{ key: string; result: HighlightResult } | null>(null);
  const key = `${lang ?? ""}\0${code}`;

  useEffect(() => {
    if (syncResult || !lang) return;
    let active = true;
    void highlightCodeAsync(code, lang).then((result) => {
      if (active) setAsyncEntry({ key, result });
    });
    return () => {
      active = false;
    };
  }, [code, lang, key, syncResult]);

  return useMemo(() => {
    if (syncResult) return syncResult;
    if (asyncEntry?.key === key) return asyncEntry.result;
    return createPlainResult(code);
  }, [syncResult, asyncEntry, key, code]);
}

function tokenStyle(token: HighlightToken): CSSProperties | undefined {
  const style: Record<string, string> = {};
  if (token.color) style["--shiki-light"] = token.color;
  if (token.bgColor) style["--shiki-light-bg"] = token.bgColor;
  if (token.htmlStyle) {
    for (const [prop, val] of Object.entries(token.htmlStyle)) {
      if (prop === "color") style["--shiki-light"] = val;
      else if (prop === "background-color") style["--shiki-light-bg"] = val;
      else style[prop] = val;
    }
  }
  return Object.keys(style).length > 0 ? (style as CSSProperties) : undefined;
}

function TokenLine({ tokens }: { tokens: HighlightToken[] }) {
  if (tokens.length === 0) return <>{"\n"}</>;
  return (
    <>
      {tokens.map((token, idx) => (
        <span key={idx} className="shiki-token" style={tokenStyle(token)}>
          {token.content}
        </span>
      ))}
    </>
  );
}

export function CopyCodeButton({ code, className }: { code: string; className?: string }) {
  const [copied, setCopied] = useState(false);

  const handleCopy = () => {
    void navigator.clipboard?.writeText(code).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    });
  };

  return (
    <button
      type="button"
      onClick={handleCopy}
      aria-label={copied ? "Copied" : "Copy code"}
      title={copied ? "Copied" : "Copy code"}
      className={cn(
        "inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium text-zinc-500 transition-colors hover:bg-zinc-200/70 hover:text-zinc-900 dark:text-zinc-400 dark:hover:bg-zinc-800 dark:hover:text-zinc-100",
        className
      )}
    >
      {copied ? <Check className="size-3" /> : <Copy className="size-3" />}
      <span>{copied ? "Copied" : "Copy"}</span>
    </button>
  );
}

export interface CodeBlockProps {
  code: string;
  language?: string | null;
  compact?: boolean;
  className?: string;
}

export function CodeBlock({ code, language, compact = false, className }: CodeBlockProps) {
  const resolved = resolveLanguage(language);
  const result = useHighlightedTokens(code, resolved);
  const label = languageLabel(resolved) || (language?.trim() ?? "");

  if (compact) {
    return (
      <pre
        className={cn(
          "code-surface max-h-56 overflow-auto rounded border border-zinc-200 p-2 font-mono text-[11px] leading-5 dark:border-[#242429]",
          className
        )}
      >
        <code className="block min-w-max">
          {result.tokens.map((line, i) => (
            <span key={i} className="block whitespace-pre">
              <TokenLine tokens={line} />
            </span>
          ))}
        </code>
      </pre>
    );
  }

  return (
    <div
      className={cn(
        "code-surface my-2 min-w-0 max-w-full overflow-hidden rounded-lg border border-zinc-200 dark:border-[#242429]",
        className
      )}
    >
      <div className="flex items-center justify-between gap-2 border-b border-zinc-200 bg-zinc-100/80 px-3 py-1.5 text-[11px] dark:border-[#242429] dark:bg-[#1b1b1f]">
        <span className="font-mono font-medium text-zinc-600 dark:text-zinc-400">
          {label || "text"}
        </span>
        <CopyCodeButton code={code} />
      </div>
      <pre className="overflow-x-auto p-3 font-mono text-[13px] leading-5">
        <code className="block min-w-max">
          {result.tokens.map((line, i) => (
            <span key={i} className="block whitespace-pre">
              <TokenLine tokens={line} />
            </span>
          ))}
        </code>
      </pre>
    </div>
  );
}

export interface CodeViewerProps {
  code: string;
  path: string;
  className?: string;
}

export function CodeViewer({ code, path, className }: CodeViewerProps) {
  const lang = languageFromPath(path);
  const trimmed = code.replace(/\r?\n$/, "");
  const result = useHighlightedTokens(trimmed, lang);
  const isDiff = lang === "diff";
  const gutterWidth = Math.max(2, String(result.tokens.length).length);

  return (
    <div className={cn("code-surface min-h-full w-full overflow-x-auto", className)}>
      <pre className="m-0 py-4 font-mono text-[13px] leading-6">
        <code className="block min-w-max">
          {result.tokens.map((line, i) => {
            const firstChar = isDiff ? line[0]?.content[0] : "";
            const lineTone =
              firstChar === "+"
                ? "bg-emerald-50/90 dark:bg-emerald-950/35"
                : firstChar === "-"
                  ? "bg-red-50/90 dark:bg-red-950/35"
                  : firstChar === "@"
                    ? "bg-blue-50/70 dark:bg-blue-950/30"
                    : "hover:bg-zinc-100/70 dark:hover:bg-white/[0.03]";
            return (
              <div key={i} className={cn("flex px-5", lineTone)}>
                <span
                  style={{ minWidth: `${gutterWidth + 1}ch` }}
                  className="mr-5 shrink-0 select-none text-right text-zinc-400 tabular-nums dark:text-zinc-600"
                >
                  {i + 1}
                </span>
                <span className="whitespace-pre">
                  <TokenLine tokens={line} />
                </span>
              </div>
            );
          })}
        </code>
      </pre>
    </div>
  );
}
