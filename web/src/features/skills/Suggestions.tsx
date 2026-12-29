import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { SectionTitle } from "../../components/app-kit";
import type { CoreDoc } from "../../lib/flockr-helpers";
import { isSuggestionPath, type Skill } from "../../lib/skills";
import { Changes } from "../files/DocHistory";

interface Suggestion {
  path: string;
  name: string;
  category: string;
  base_version: number;
  files: Record<string, string>;
  message: string;
  status: string;
}

export function waitingSuggestions(docs: CoreDoc[]): Suggestion[] {
  return docs.flatMap((doc) => {
    if (!isSuggestionPath(doc.path)) return [];
    const suggestion = { ...(JSON.parse(doc.body) as Omit<Suggestion, "path">), path: doc.path };
    return suggestion.status === "waiting" ? [suggestion] : [];
  }).sort((a, b) => a.path.localeCompare(b.path));
}

function Waiting({ suggestion, skill, onFlash }: { suggestion: Suggestion; skill?: Skill; onFlash: (message: string) => void }) {
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const decide = useMutation({
    mutationFn: async (verb: "approve" | "decline") => {
      const response = await fetch(`/api/v1/skills/suggestions/${verb}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path: suggestion.path }),
      });
      const result = (await response.json()) as { error?: string; version?: number };
      if (!response.ok) throw new Error(result.error ?? "Could not save your decision");
      return { verb, version: result.version };
    },
    onSuccess: async ({ verb, version }) => {
      onFlash(verb === "approve" ? `Published ${suggestion.name} v${version}` : `Declined ${suggestion.name}`);
      await qc.invalidateQueries({ queryKey: ["v1", "docs"] });
    },
  });
  const current = new Map(skill?.files.map((file) => [file.path.slice(skill.dir.length + 1), file.body]));
  const changed = Object.keys(suggestion.files).sort().filter((name) => current.get(name) !== suggestion.files[name]);
  const moved = skill !== undefined && skill.main.version !== suggestion.base_version;
  return (
    <li className="min-w-0 py-3 text-sm [overflow-wrap:anywhere]">
      <h3 className="font-semibold text-zinc-950">
        {suggestion.name} <span className="ui-pill">{skill ? `change to v${suggestion.base_version}` : `new skill in ${suggestion.category}`}</span>
      </h3>
      {suggestion.message && <p className="mt-1 text-zinc-700">{suggestion.message}</p>}
      {moved && <p className="mt-1 text-amber-800">The skill is now v{skill.main.version}, so this cannot be approved.</p>}
      <div className="mt-2 flex flex-wrap gap-2">
        <button type="button" className="ui-secondary" aria-expanded={open} onClick={() => setOpen((on) => !on)}>{open ? "Hide changes" : "See changes"}</button>
        <button type="button" className="ui-primary" disabled={decide.isPending} onClick={() => decide.mutate("approve")}>Approve</button>
        <button type="button" className="ui-secondary" disabled={decide.isPending} onClick={() => decide.mutate("decline")}>Decline</button>
      </div>
      {decide.isError && <p role="alert" className="mt-2 text-red-700">{decide.error.message}</p>}
      {open && changed.map((name) => (
        <section key={name} aria-label={name} className="mt-3 rounded-lg border border-zinc-200">
          <h4 className="border-b border-zinc-200 bg-zinc-50 px-3 py-1.5 font-mono text-xs">{name}{current.has(name) ? "" : " (new file)"}</h4>
          <Changes before={current.get(name) ?? ""} after={suggestion.files[name]} />
        </section>
      ))}
    </li>
  );
}

export function Suggestions({ docs, skills, onFlash }: { docs: CoreDoc[]; skills: Skill[]; onFlash: (message: string) => void }) {
  const waiting = waitingSuggestions(docs);
  if (waiting.length === 0) return null;
  return (
    <section aria-label="Waiting for approval" className="max-w-4xl pt-4">
      <SectionTitle count={waiting.length}>Waiting for your approval</SectionTitle>
      <ul className="ui-list">
        {waiting.map((suggestion) => (
          <Waiting key={suggestion.path} suggestion={suggestion} onFlash={onFlash}
            skill={skills.find((skill) => skill.dir.endsWith(`/${suggestion.name}`))} />
        ))}
      </ul>
    </section>
  );
}
