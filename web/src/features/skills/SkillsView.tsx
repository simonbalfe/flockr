import { useMemo, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, ArrowLeft, BookOpen, ChevronRight, FileText, History, Pencil, Plus } from "lucide-react";
import { api } from "../../api/v1";
import { EmptyState, PageHeader } from "../../components/app-kit";
import { Dialog } from "../../components/Dialog";
import type { CoreDoc, CoreSkillGroup, GroupProject } from "../../lib/flockr-helpers";
import { buildSkills, changedLabel, findSkill, groupSkills, type Skill, type SkillGroup } from "../../lib/skills";
import { DocContent, useSkillLint, type SkillLintIssue } from "../files/DocContent";
import { DocHistory } from "../files/DocHistory";
import { Suggestions } from "./Suggestions";

export interface SkillsViewProps {
  docs: CoreDoc[];
  groups: CoreSkillGroup[];
  groupProjects: GroupProject[];
  path: string;
  onOpen: (path: string) => void;
  onEdit: (path: string) => void;
  onFlash: (message: string) => void;
}

type Issues = Map<string, SkillLintIssue[]>;

const plural = (count: number, one: string) => `${count} ${one}${count === 1 ? "" : "s"}`;
const needsReview = (skill: Skill, issues: Issues) => skill.files.some((file) => issues.has(file.path));
const validSegment = (value: string) => value !== "" && value !== "." && value !== ".." && !/[\\/]/.test(value);

function apiErrorMessage(error: unknown, fallback: string): string {
  if (error && typeof error === "object" && "detail" in error && typeof error.detail === "string" && error.detail) {
    return error.detail;
  }
  return fallback;
}

function starterSkillBody(name: string): string {
  return `---\nname: ${name}\ndescription: \n---\n\n`;
}

function NewSkillModal({ docs, categories, onClose, onCreated }: {
  docs: CoreDoc[];
  categories: string[];
  onClose: () => void;
  onCreated: (doc: CoreDoc, name: string) => void;
}) {
  const qc = useQueryClient();
  const [rawName, setRawName] = useState("");
  const [rawCategory, setRawCategory] = useState(categories[0] ?? "general");
  const [message, setMessage] = useState("Create skill");
  const [body, setBody] = useState(() => starterSkillBody(""));
  const [bodyEdited, setBodyEdited] = useState(false);

  const name = rawName.trim();
  const category = rawCategory.trim();
  const path = category && name ? `skills/${category}/${name}/SKILL.md` : "";
  const validationError = !rawName
    ? ""
    : !validSegment(name)
      ? "Enter a single skill name without slashes."
      : !validSegment(category)
        ? "Enter a single category name without slashes."
        : docs.some((doc) => doc.path === path)
          ? `A skill already exists at ${path}.`
          : "";
  const canSubmit = validSegment(name) && validSegment(category) && !docs.some((doc) => doc.path === path);

  const createMut = useMutation({
    mutationFn: async () => {
      const { data, error } = await api.POST("/api/v1/docs", {
        body: {
          path,
          group_id: "global",
          storage: "postgres",
          mime_type: "text/markdown",
          body,
          author: "simon",
          message: message.trim() || "Create skill",
        },
      });
      if (error || !data) throw new Error(apiErrorMessage(error, "Could not create skill."));
      return data;
    },
    onSuccess: async (doc) => {
      await qc.invalidateQueries({ queryKey: ["v1", "docs"] });
      void qc.invalidateQueries({ queryKey: ["v1", "docs-lint"] });
      onCreated(doc, name);
    },
  });

  return (
    <Dialog title="New skill" onClose={onClose} busy={createMut.isPending} className="max-w-2xl">
      <form
        className="flex flex-col gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (!canSubmit || createMut.isPending) return;
          createMut.mutate();
        }}
      >
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="flex flex-col gap-1">
            <span className="ui-meta font-semibold">Skill name</span>
            <input
              aria-label="Skill name"
              value={rawName}
              onChange={(e) => {
                const next = e.target.value;
                setRawName(next);
                if (!bodyEdited) setBody(starterSkillBody(next.trim()));
              }}
              placeholder="my-skill"
              required
              className="ui-field font-mono text-xs"
            />
          </label>
          <label className="flex flex-col gap-1">
            <span className="ui-meta font-semibold">Category</span>
            <input
              aria-label="Category"
              list="skill-category-options"
              value={rawCategory}
              onChange={(e) => setRawCategory(e.target.value)}
              placeholder="general"
              required
              className="ui-field font-mono text-xs"
            />
            <datalist id="skill-category-options">
              {categories.map((cat) => <option key={cat} value={cat} />)}
            </datalist>
          </label>
        </div>
        {path && <p className="ui-meta font-mono text-xs [overflow-wrap:anywhere]">{path}</p>}
        {validationError && <p role="alert" className="text-xs text-red-700">{validationError}</p>}
        <label className="flex flex-col gap-1">
          <span className="ui-meta font-semibold">Message</span>
          <input
            aria-label="Revision message"
            value={message}
            onChange={(e) => setMessage(e.target.value)}
            placeholder="Create skill"
            className="ui-field text-xs"
          />
        </label>
        <label className="flex flex-col gap-1">
          <span className="ui-meta font-semibold">SKILL.md</span>
          <textarea
            aria-label="SKILL.md contents"
            value={body}
            onChange={(e) => {
              setBodyEdited(true);
              setBody(e.target.value);
            }}
            rows={10}
            className="rounded-md border border-zinc-300 p-3 font-mono text-xs focus:border-zinc-900 focus:outline-none"
          />
        </label>
        {createMut.isError && <p role="alert" className="text-xs text-red-700">{createMut.error.message}</p>}
        <div className="flex justify-end gap-2 pt-1">
          <button type="button" disabled={createMut.isPending} onClick={onClose} className="ui-secondary">Cancel</button>
          <button type="submit" disabled={!canSubmit || createMut.isPending} className="ui-primary">
            {createMut.isPending ? "Creating…" : "Create skill"}
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function SkillLimits({ skill, group }: { skill: Skill; group?: SkillGroup }) {
  return (
    <>
      {skill.userOnly && <span className="ui-pill">Only when asked</span>}
      {group && group.projects.length > 0 && <span className="ui-pill">Only for {group.projects.join(", ")}</span>}
    </>
  );
}

function SkillRow({ skill, group, review, onOpen }: { skill: Skill; group: SkillGroup; review: boolean; onOpen: (path: string) => void }) {
  return (
    <li>
      <button type="button" onClick={() => onOpen(skill.main.path)}
        className="flex w-full min-w-0 items-center gap-4 rounded-lg px-3 py-3 text-left hover:bg-zinc-50">
        <span className="min-w-0 flex-1">
          <span className="flex flex-wrap items-center gap-2">
            <span className="font-semibold text-zinc-950 [overflow-wrap:anywhere]">{skill.name}</span>
            <SkillLimits skill={skill} group={group} />
            {review && <span className="ui-pill bg-amber-100 text-amber-900">Needs review</span>}
          </span>
          <span title={skill.description} className="ui-meta mt-0.5 line-clamp-2 md:line-clamp-1">{skill.description || "No description"}</span>
          <span className="ui-meta mt-1 block md:hidden">v{skill.main.version} · {changedLabel(skill.updatedAt)}</span>
        </span>
        <span className="ui-meta hidden w-10 shrink-0 text-right tabular-nums md:block">v{skill.main.version}</span>
        <time dateTime={skill.updatedAt} title={new Date(skill.updatedAt).toLocaleString()} className="ui-meta hidden w-20 shrink-0 text-right md:block">{changedLabel(skill.updatedAt)}</time>
        <ChevronRight aria-hidden="true" size={16} className="shrink-0 text-zinc-400" />
      </button>
    </li>
  );
}

function resolveLink(from: string, href: string): string {
  const parts = from.split("/").slice(0, -1);
  for (const part of href.split("#")[0].split("/")) {
    if (part === "..") parts.pop();
    else if (part && part !== ".") parts.push(part);
  }
  return parts.join("/");
}

function SkillDetail({ skill, group, doc, docs, issues, onOpen, onBack, onEdit, onFlash }: {
  skill: Skill;
  group?: SkillGroup;
  doc: CoreDoc;
  docs: CoreDoc[];
  issues: Issues;
  onOpen: (path: string) => void;
  onBack: () => void;
  onEdit: (path: string) => void;
  onFlash: (message: string) => void;
}) {
  const [tab, setTab] = useState<"read" | "versions">("read");
  const label = (file: CoreDoc) => file.path.slice(skill.dir.length + 1);
  const openLink = (href: string) => {
    const target = resolveLink(doc.path, href);
    const found = docs.find((other) => other.path === target || other.path === `${target}/SKILL.md`);
    if (found) onOpen(found.path);
    else onFlash(`${href} is not in Flockr`);
  };
  return (
    <div className="flex min-h-0 flex-1 flex-col max-lg:overflow-y-auto">
      <header className="shrink-0 px-[var(--workspace-gutter)] pt-4 pb-4">
        <button type="button" className="ui-quiet -ml-3.5" onClick={onBack}><ArrowLeft size={16} /> All skills</button>
        <div className="mt-2 flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 max-w-3xl flex-1 basis-72">
            <h1 className="text-2xl leading-8 font-semibold tracking-tight text-zinc-950 [overflow-wrap:anywhere]">{skill.name}</h1>
            <p className="mt-1 text-sm leading-6 text-zinc-700">{skill.description || "No description"}</p>
            <div className="ui-meta mt-2 flex flex-wrap items-center gap-2">
              <span className="ui-pill tabular-nums">v{doc.version}</span>
              {group && <span className="ui-pill">{group.label}</span>}
              <SkillLimits skill={skill} group={group} />
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button type="button" className="ui-secondary" aria-pressed={tab === "versions"} onClick={() => setTab("versions")}><History size={15} /> History</button>
            <button type="button" className="ui-secondary" onClick={() => onEdit(doc.path)}><Pencil size={15} /> Edit</button>
          </div>
        </div>
      </header>
      <div className="workspace-split flex-col max-lg:flex-none max-lg:overflow-visible lg:flex-row">
        {skill.files.length > 1 && (
          <>
            <label className="shrink-0 px-[var(--workspace-gutter)] pt-3 lg:hidden">
              <span className="ui-meta mb-1 block">File</span>
              <select className="ui-field" value={doc.path} onChange={(e) => onOpen(e.target.value)}>
                {skill.files.map((file) => <option key={file.path} value={file.path}>{label(file)}</option>)}
              </select>
            </label>
            <nav aria-label="Skill files" className="workspace-pane hidden overflow-y-auto p-3 lg:flex">
              <h2 className="ui-meta px-3 py-1 font-semibold">{plural(skill.files.length, "file")}</h2>
              {skill.files.map((file) => (
                <button key={file.path} type="button" title={label(file)} aria-current={file.path === doc.path ? "page" : undefined} onClick={() => onOpen(file.path)}
                  className={`flex min-h-10 w-full shrink-0 items-center gap-2 rounded-lg px-3 py-1 text-left text-sm ${file.path === doc.path ? "bg-zinc-100 font-semibold text-zinc-950" : "text-zinc-700 hover:bg-zinc-100"}`}>
                  <FileText size={15} className="shrink-0 text-zinc-500" /><span className="min-w-0 [overflow-wrap:anywhere]">{label(file)}</span>
                </button>
              ))}
            </nav>
          </>
        )}
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <div className="flex shrink-0 flex-wrap items-center justify-between gap-x-4 gap-y-2 px-[var(--workspace-gutter)] py-3">
            <div className="flex gap-1" role="group" aria-label="View">
              {([["read", "Read"], ["versions", "Versions"]] as const).map(([id, name]) => (
                <button key={id} type="button" aria-pressed={tab === id} onClick={() => setTab(id)} className="ui-quiet aria-pressed:bg-zinc-100 aria-pressed:text-zinc-950">{name}</button>
              ))}
            </div>
            <p className="ui-meta">v{doc.version} · {doc.updated_by} · <time dateTime={doc.updated_at} title={new Date(doc.updated_at).toLocaleString()}>{changedLabel(doc.updated_at)}</time></p>
          </div>
          <div key={doc.path + tab} className="flex min-h-0 flex-1 flex-col px-[var(--workspace-gutter)] pt-1 pb-10 [overflow-wrap:anywhere] lg:overflow-y-auto">
            {tab === "read"
              ? <div><DocContent doc={doc} issues={issues.get(doc.path)} showMeta={doc !== skill.main} onOpenFile={openLink} /></div>
              : <DocHistory doc={doc} onRestored={(saved, from) => onFlash(`Restored v${from} as v${saved.version}`)} />}
          </div>
        </div>
      </div>
    </div>
  );
}

export function SkillsView({ docs, groups, groupProjects, path, onOpen, onEdit, onFlash }: SkillsViewProps) {
  const [query, setQuery] = useState("");
  const [groupId, setGroupId] = useState("");
  const [reviewOnly, setReviewOnly] = useState(false);
  const [newSkillOpen, setNewSkillOpen] = useState(false);
  const { query: lintQ, issuesByPath } = useSkillLint();

  const skills = useMemo(() => buildSkills(docs), [docs]);
  const categories = useMemo(() => [...new Set(skills.map((skill) => skill.dir.split("/")[1]).filter(Boolean))].sort(), [skills]);
  const kinds = useMemo(() => groupSkills(skills, groups, groupProjects), [skills, groups, groupProjects]);
  const allGroups = useMemo(() => kinds.flatMap((kind) => kind.groups), [kinds]);
  const reviewCount = skills.filter((skill) => needsReview(skill, issuesByPath)).length;
  const reviewing = reviewOnly && reviewCount > 0;

  const shown = useMemo(() => {
    const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
    return kinds.map((kind) => {
      const kept = kind.groups
        .filter((group) => !groupId || group.id === groupId)
        .map((group) => ({
          ...group,
          skills: group.skills.filter((skill) => {
            const text = `${skill.name} ${skill.dir} ${skill.description}`.toLowerCase();
            return words.every((word) => text.includes(word)) && (!reviewing || needsReview(skill, issuesByPath));
          }),
        }))
        .filter((group) => group.skills.length > 0);
      return { ...kind, groups: kept, count: kept.reduce((sum, group) => sum + group.skills.length, 0) };
    }).filter((kind) => kind.count > 0);
  }, [kinds, query, groupId, reviewing, issuesByPath]);
  const shownCount = shown.reduce((sum, kind) => sum + kind.count, 0);
  const filtered = Boolean(query.trim() || groupId || reviewing);

  const openSkill = path ? findSkill(skills, path) : undefined;
  const openDoc = openSkill?.files.find((file) => file.path === path);
  const railRow = (active: boolean) => `flex min-h-9 w-full shrink-0 items-center justify-between gap-2 rounded-lg px-3 py-1 text-left text-sm ${active ? "bg-zinc-100 font-semibold text-zinc-950" : "text-zinc-700 hover:bg-zinc-100"}`;

  return (
    <>
      {path && (openSkill && openDoc ? (
        <SkillDetail key={openSkill.dir} skill={openSkill} doc={openDoc} docs={docs} issues={issuesByPath}
          group={allGroups.find((group) => group.id === openSkill.main.group_id)}
          onOpen={onOpen} onBack={() => onOpen("")} onEdit={onEdit} onFlash={onFlash} />
      ) : (
        <EmptyState icon={<BookOpen size={16} />} title="Skill not found" description={`Nothing is stored at ${path}.`}
          action={<button type="button" className="ui-secondary" onClick={() => onOpen("")}>All skills</button>} />
      ))}
      <div className={path ? "hidden" : "flex min-h-0 flex-1 flex-col"}>
        <PageHeader
          title="Skills"
          className="max-w-none"
          subtitle={`${plural(skills.length, "skill")} in ${plural(allGroups.length, "group")}`}
          actions={
            <button type="button" className="ui-primary" onClick={() => setNewSkillOpen(true)}>
              <Plus size={16} /> New skill
            </button>
          }
        />
        {lintQ.isError && <div role="alert" className="px-[var(--workspace-gutter)] pb-3 text-sm text-red-700">Could not check which skills need review. <button type="button" className="underline" onClick={() => void lintQ.refetch()}>Retry</button></div>}
        {skills.length === 0 ? (
          <EmptyState
            icon={<BookOpen size={16} />}
            title="No skills yet"
            description="A skill appears here when a file is saved as skills/<category>/<name>/SKILL.md."
            action={<button type="button" className="ui-primary" onClick={() => setNewSkillOpen(true)}><Plus size={16} /> New skill</button>}
          />
        ) : (
          <div className="workspace-split">
            <nav aria-label="Skill groups" className="workspace-pane hidden overflow-y-auto p-3 lg:flex">
              <button type="button" aria-pressed={!groupId} onClick={() => setGroupId("")} className={railRow(!groupId)}>All skills <span className="ui-meta tabular-nums">{skills.length}</span></button>
              {kinds.map((kind) => (
                <div key={kind.name} className="mt-3">
                  <h2 className="flex justify-between px-3 pb-1 text-[13px] font-semibold text-zinc-600">{kind.name}<span className="font-normal tabular-nums">{kind.count}</span></h2>
                  {kind.groups.map((group) => (
                    <button key={group.id} type="button" title={group.description} aria-pressed={groupId === group.id} onClick={() => setGroupId(group.id)} className={railRow(groupId === group.id)}>
                      <span className="min-w-0">{group.label}</span><span className="ui-meta tabular-nums">{group.skills.length}</span>
                    </button>
                  ))}
                </div>
              ))}
            </nav>
            <div className="flex min-h-0 min-w-0 flex-1 flex-col">
              <div className="flex shrink-0 flex-wrap items-center gap-2 px-[var(--workspace-gutter)] py-3">
                <input type="search" aria-label="Search skills" placeholder="Search by name or description" value={query} onChange={(e) => setQuery(e.target.value)} className="ui-field min-w-0 flex-1 basis-60" />
                <select aria-label="Skill group" value={groupId} onChange={(e) => setGroupId(e.target.value)} className="ui-field flex-1 basis-40 lg:hidden">
                  <option value="">All groups ({skills.length})</option>
                  {kinds.map((kind) => (
                    <optgroup key={kind.name} label={kind.name}>
                      {kind.groups.map((group) => <option key={group.id} value={group.id}>{group.label} ({group.skills.length})</option>)}
                    </optgroup>
                  ))}
                </select>
                {reviewCount > 0 && (
                  <button type="button" aria-pressed={reviewOnly} onClick={() => setReviewOnly((on) => !on)} className="ui-quiet text-amber-800 aria-pressed:bg-amber-50">
                    <AlertTriangle size={16} /> Needs review ({reviewCount})
                  </button>
                )}
              </div>
              <p role="status" className="sr-only">{filtered ? `${plural(shownCount, "skill")} shown` : ""}</p>
              <div className="min-h-0 flex-1 overflow-y-auto px-[var(--workspace-gutter)] pb-10">
                <Suggestions docs={docs} skills={skills} onFlash={onFlash} />
                {shownCount === 0 ? (
                  <EmptyState title="No matching skills" description="Try another word or clear the filters."
                    action={<button type="button" className="ui-secondary" onClick={() => { setQuery(""); setGroupId(""); setReviewOnly(false); }}>Clear filters</button>} />
                ) : shown.map((kind) => (
                  <section key={kind.name} className="max-w-4xl" aria-label={kind.name}>
                    <h2 className="flex items-baseline gap-2 pt-4 pb-1 text-lg font-semibold tracking-tight text-zinc-950">{kind.name}<span className="ui-meta tabular-nums">{kind.count}</span></h2>
                    {kind.groups.map((group) => (
                      <section key={group.id} aria-label={group.label} className="pb-5">
                        <div className="sticky top-0 z-[1] border-b border-zinc-200 bg-white py-2">
                          <h3 className="ui-section-title">{group.label}<span className="ui-meta tabular-nums">{group.skills.length}</span></h3>
                          {group.description && <p className="ui-meta">{group.description}</p>}
                        </div>
                        <ul className="-mx-3 pt-1">
                          {group.skills.map((skill) => <SkillRow key={skill.dir} skill={skill} group={group} review={needsReview(skill, issuesByPath)} onOpen={onOpen} />)}
                        </ul>
                      </section>
                    ))}
                  </section>
                ))}
              </div>
            </div>
          </div>
        )}
      </div>
      {newSkillOpen && (
        <NewSkillModal
          docs={docs}
          categories={categories}
          onClose={() => setNewSkillOpen(false)}
          onCreated={(doc, name) => {
            setNewSkillOpen(false);
            onFlash(`Created ${name} (v${doc.version})`);
            onOpen(doc.path);
          }}
        />
      )}
    </>
  );
}
