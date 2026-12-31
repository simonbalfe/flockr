import { Dialog } from "../../components/Dialog";
import { useEffect, useMemo, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import {
  BookOpen,
  Check,
  ChevronDown,
  ChevronRight,
  FileText,
  Folder,
  History,
  Plus,
  X,
} from "lucide-react";
import { api } from "../../api/v1";
import { EmptyState, PageHeader } from "../../components/app-kit";
import { buildTree, type CoreDoc, type CoreSkillGroup, type TreeNode } from "../../lib/flockr-helpers";
import { isSkillPath, isSuggestionPath } from "../../lib/skills";
import { DocContent, useSkillLint } from "./DocContent";
import { DocHistory } from "./DocHistory";

export interface FilesViewProps {
  docs: CoreDoc[];
  groups: CoreSkillGroup[];
  initialPath?: string;
  initialEdit?: boolean;
  onSelectPath: (path: string) => void;
  onOpenSkills: (path: string) => void;
  onFlash: (message: string) => void;
}

function apiErrorMessage(error: unknown, fallback: string): string {
  if (error && typeof error === "object" && "detail" in error && typeof error.detail === "string" && error.detail) {
    return error.detail;
  }
  return fallback;
}

interface NewFileModalProps {
  docs: CoreDoc[];
  errorMessage: string;
  defaultGroupId: string;
  isPending: boolean;
  onClose: () => void;
  onCreate: (input: { path: string; group_id: string; body: string; message: string }) => void;
}

function NewFileModal({ docs, errorMessage, defaultGroupId, isPending, onClose, onCreate }: NewFileModalProps) {
  const [newPath, setNewPath] = useState("");
  const path = newPath.trim().replace(/^\/+/, "");
  const parts = path.split("/");
  const isInvalidSkill = parts[0]?.toLowerCase() === "skills" && (parts.length < 4 || parts[0] !== "skills");
  const pathError = parts.some((part) => !part || part === "." || part === "..")
    ? "Enter a path ending in a file name."
    : isInvalidSkill
      ? "Skill paths must be skills/<category>/<name>/<file>."
      : docs.some((doc) => doc.path === path)
        ? "This file already exists. Open it to edit or choose another name."
        : "";
  const [newBody, setNewBody] = useState("# New Skill\n\n");

  return (
    <Dialog title="New file" onClose={onClose} busy={isPending}>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (pathError || isPending) return;
          onCreate({
            path,
            group_id: defaultGroupId,
            body: newBody,
            message: "Created file",
          });
        }}
      >
        <div className="flex flex-col gap-3">
          <input
            aria-label="File path"
            value={newPath}
            onChange={(e) => setNewPath(e.target.value)}
            placeholder="skills/general/my-skill/SKILL.md"
            required
            className="rounded-md border border-zinc-300 px-3 py-2 font-mono text-xs focus:border-zinc-900 focus:outline-none"
          />
          {newPath && pathError && <p role="alert" className="text-xs text-red-700">{pathError}</p>}
          {errorMessage && <p role="alert" className="text-xs text-red-700">{errorMessage}</p>}
          <textarea
            aria-label="File contents"
            value={newBody}
            onChange={(e) => setNewBody(e.target.value)}
            rows={7}
            className="rounded-md border border-zinc-300 p-3 font-mono text-xs focus:border-zinc-900 focus:outline-none"
          />
          <div className="flex justify-end gap-2">
            <button
              type="button"
              disabled={isPending}
              onClick={onClose}
              className="rounded-md border border-zinc-300 px-3 py-1.5 text-xs font-semibold"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={isPending || !!pathError}
              className="rounded-md bg-zinc-900 px-3 py-1.5 text-xs font-semibold text-white disabled:opacity-50"
            >
              Create File
            </button>
          </div>
        </div>
      </form>
    </Dialog>
  );
}

export function FilesView({ docs, groups, initialPath, initialEdit = false, onSelectPath, onOpenSkills, onFlash }: FilesViewProps) {
  const qc = useQueryClient();
  const [docFilter, setDocFilter] = useState("");
  const [groupFilter, setGroupFilter] = useState("all");
  const [selectedPath, setSelectedPath] = useState<string>(initialPath ?? "");
  const [docMode, setDocMode] = useState<"view" | "edit" | "history">(initialPath && initialEdit ? "edit" : "view");
  const [drafts, setDrafts] = useState(() => new Map<string, { body: string; message: string }>());
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({});
  const [newFileOpen, setNewFileOpen] = useState(false);
  const [browserOpen, setBrowserOpen] = useState(false);

  const { issuesByPath } = useSkillLint();
  const skillCount = useMemo(() => docs.filter((d) => isSkillPath(d.path) && d.path.endsWith("/SKILL.md")).length, [docs]);
  const searching = docFilter.trim() !== "";
  const listedDocs = useMemo(() => (searching ? docs : docs.filter((d) => !isSkillPath(d.path) && !isSuggestionPath(d.path))), [docs, searching]);
  const listedGroups = groups
    .map((g) => ({ ...g, count: listedDocs.filter((d) => d.group_id === g.id).length }))
    .filter((g) => g.count > 0);
  const activeGroup = listedGroups.some((g) => g.id === groupFilter) ? groupFilter : "all";

  useEffect(() => {
    if (initialPath) {
      setSelectedPath(initialPath);
      setDocMode(initialEdit ? "edit" : "view");
    }
  }, [initialPath, initialEdit]);

  const filteredDocs = useMemo(() => {
    const q = docFilter.trim().toLowerCase();
    return listedDocs.filter((d) => {
      const okG = activeGroup === "all" || d.group_id === activeGroup;
      return okG && (!q || d.path.toLowerCase().includes(q) || d.body.toLowerCase().includes(q));
    });
  }, [listedDocs, docFilter, activeGroup]);

  const activeDoc = useMemo(() => {
    if (selectedPath) {
      return docs.find((d) => d.path === selectedPath) ?? null;
    }
    return filteredDocs[0] ?? null;
  }, [docs, filteredDocs, selectedPath]);

  const draft = activeDoc && drafts.get(activeDoc.path);
  const draftBody = draft?.body ?? activeDoc?.body ?? "";
  const revMsg = draft?.message ?? "";
  function updateDraft(body: string, message: string) {
    if (!activeDoc) return;
    setDrafts((prev) => new Map(prev).set(activeDoc.path, { body, message }));
  }
  function discardDraft(path: string) {
    setDrafts((prev) => {
      const next = new Map(prev);
      next.delete(path);
      return next;
    });
  }

  useEffect(() => {
    if (!drafts.size) return;
    const warn = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = true;
    };
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [drafts.size]);

  const saveDocMut = useMutation({
    mutationFn: async (input: { path: string; group_id: string; body: string; message: string }) => {
      const { data, error } = await api.POST("/api/v1/docs", {
        body: {
          path: input.path,
          group_id: input.group_id,
          storage: "postgres",
          mime_type: "text/markdown",
          body: input.body,
          author: "simon",
          message: input.message || "Edited in Flockr",
        },
      });
      if (error || !data) throw new Error(apiErrorMessage(error, "Failed to save document"));
      return data;
    },
    onSuccess: (doc) => {
      qc.invalidateQueries({ queryKey: ["v1", "docs"] });
      qc.invalidateQueries({ queryKey: ["v1", "docs-lint"] });
      qc.invalidateQueries({ queryKey: ["v1", "revisions", doc.path] });
      setSelectedPath(doc.path);
      setDocMode("view");
      discardDraft(doc.path);
      setBrowserOpen(false);
      setNewFileOpen(false);
      onFlash(`Saved ${doc.path} (v${doc.version})`);
    },
  });

  const tree = useMemo(() => buildTree(filteredDocs), [filteredDocs]);
  const renderTreeNode = (node: TreeNode, prefix: string, depth: number) => {
    const folderNames = Object.keys(node.folders).sort();
    const sortedFiles = [...node.files].sort((a, b) => a.name.localeCompare(b.name));
    return (
      <div>
        {folderNames.map((name) => {
          const full = prefix ? `${prefix}/${name}` : name;
          const isCollapsed = Boolean(collapsed[full]);
          return (
            <div key={full}>
              <button
                type="button"
                onClick={() => setCollapsed((c) => ({ ...c, [full]: !c[full] }))}
                style={{ paddingLeft: `${10 + depth * 14}px` }}
                className="flex min-h-10 w-full items-center gap-2 rounded-lg py-1 pr-2 text-left text-sm font-medium text-zinc-800 hover:bg-zinc-100"
              >
                {isCollapsed ? (
                  <ChevronRight className="h-3.5 w-3.5 text-zinc-400" />
                ) : (
                  <ChevronDown className="h-3.5 w-3.5 text-zinc-400" />
                )}
                <Folder className="h-3.5 w-3.5 text-zinc-500" />
                <span className="truncate">{name}</span>
              </button>
              {!isCollapsed && renderTreeNode(node.folders[name], full, depth + 1)}
            </div>
          );
        })}
        {sortedFiles.map(({ name, doc }) => {
          const isSelected = activeDoc?.path === doc.path;
          const fileIssues = issuesByPath.get(doc.path) ?? [];
          const hasError = fileIssues.some((i) => i.severity === "error");
          return (
            <button
              key={doc.path}
              title={doc.path}
              disabled={saveDocMut.isPending}
              type="button"
              onClick={() => {
                setBrowserOpen(false);
                setSelectedPath(doc.path);
                setDocMode("view");
                saveDocMut.reset();
                onSelectPath(doc.path);
              }}
              style={{ paddingLeft: `${24 + depth * 14}px` }}
              className={`flex min-h-10 w-full items-center justify-between gap-2 rounded-lg py-1 pr-2.5 text-left text-sm ${
                isSelected ? "bg-zinc-100 font-semibold text-zinc-950" : "text-zinc-700 hover:bg-zinc-100 hover:text-zinc-950"
              }`}
            >
              <span className="flex min-w-0 items-center gap-1.5">
                <FileText className={`h-3.5 w-3.5 shrink-0 ${isSelected ? "text-zinc-800" : "text-zinc-500"}`} />
                <span className="truncate">{name}</span>
                {fileIssues.length > 0 && (
                  <span
                    className={`h-1.5 w-1.5 shrink-0 rounded-full ${hasError ? "bg-red-500" : "bg-amber-500"}`}
                    title="Needs review"
                  />
                )}
              </span>
              {drafts.has(doc.path) && <span className="ui-pill">Draft</span>}
            </button>
          );
        })}
      </div>
    );
  };

  const fileCount = docs.filter((d) => !isSkillPath(d.path) && !isSuggestionPath(d.path)).length;
  return (
    <>
      <PageHeader
        title="Files & Memory"
        className="max-w-none"
        subtitle={`${fileCount} ${fileCount === 1 ? "file" : "files"}`}
        actions={
          <button
            type="button"
            disabled={saveDocMut.isPending}
            onClick={() => { saveDocMut.reset(); setNewFileOpen(true); }}
            className="ui-primary"
          >
            <Plus size={16} /> New file
          </button>
        }
      />
      <div className="workspace-split relative">
        {docs.length > 0 && <aside className={`workspace-pane absolute inset-0 z-10 w-full gap-3 bg-white p-4 lg:static lg:flex lg:w-72 ${browserOpen ? "flex" : "hidden"}`}>
          <div className="flex items-center gap-2">
            <input
              type="search"
              aria-label="Filter files"
              value={docFilter}
              onChange={(e) => setDocFilter(e.target.value)}
              placeholder="Search files and contents"
              className="ui-field flex-1"
            />
            <button type="button" aria-label="Close file browser" onClick={() => setBrowserOpen(false)} className="ui-icon lg:hidden"><X size={18} /></button>
          </div>
          {listedGroups.length > 1 && (
            <select aria-label="File group" className="ui-field" value={activeGroup} onChange={(e) => setGroupFilter(e.target.value)}>
              <option value="all">All groups</option>
              {listedGroups.map((g) => <option key={g.id} value={g.id}>{g.name} ({g.count})</option>)}
            </select>
          )}
          {skillCount > 0 && !searching && (
            <button type="button" onClick={() => onOpenSkills("")} className="ui-quiet justify-start">
              <BookOpen size={16} /> {skillCount} {skillCount === 1 ? "skill is" : "skills are"} in Skills
              <ChevronRight size={16} className="ml-auto" />
            </button>
          )}
          <div className="min-h-0 flex-1 overflow-y-auto">
            {filteredDocs.length === 0 ? (
              <EmptyState title="No matching files" className="py-8" />
            ) : (
              renderTreeNode(tree, "", 0)
            )}
          </div>
        </aside>}

        <div className={`min-h-0 min-w-0 flex-1 flex-col overflow-hidden [overflow-wrap:anywhere] ${browserOpen ? "hidden lg:flex" : "flex"}`}>
          {docs.length > 0 && (
            <button type="button" className="ui-quiet mx-1 mt-2 self-start lg:hidden" onClick={() => setBrowserOpen(true)}>
              <Folder size={16} /> Browse files
            </button>
          )}
          {!activeDoc ? (
            <EmptyState
              icon={<FileText className="h-4 w-4" />}
              title={selectedPath ? "File unavailable" : docs.length ? "No matching files" : "No files yet"}
              description={docs.length ? "Select a file from the list or change your filters." : "Choose New file to create a document."}
            />
          ) : (
            <>
              <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 px-[var(--workspace-gutter)] py-3">
                <span title={activeDoc.path} className="ui-meta min-w-0 truncate">{activeDoc.path}</span>
                <div className="flex flex-wrap gap-1">
                  {isSkillPath(activeDoc.path) && <button type="button" className="ui-quiet" onClick={() => onOpenSkills(activeDoc.path)}><BookOpen size={15} /> Open in Skills</button>}
                  {docMode !== "view" && <button type="button" className="ui-quiet" onClick={() => setDocMode("view")}>View</button>}
                  {docMode !== "history" && <button type="button" className="ui-quiet" onClick={() => setDocMode("history")}>
                    <History size={15} /> History
                  </button>}
                  {docMode !== "edit" && <button type="button" className="ui-secondary" onClick={() => {
                    setSelectedPath(activeDoc.path);
                    setDocMode("edit");
                  }}>{draft ? "Resume draft" : "Edit"}</button>}
                </div>
              </div>

              {docMode === "view" && (
                <>
                  <div className="flex-1 overflow-y-auto px-[var(--workspace-gutter)] py-4">
                    <DocContent doc={activeDoc} issues={issuesByPath.get(activeDoc.path)} />
                  </div>
                  <div className="ui-meta shrink-0 border-t border-zinc-200 px-[var(--workspace-gutter)] py-3">
                    Updated by {activeDoc.updated_by} · v{activeDoc.version} · {activeDoc.size_bytes} bytes
                    {activeDoc.group_id && ` · ${groups.find((g) => g.id === activeDoc.group_id)?.name || activeDoc.group_id}`}
                    {activeDoc.storage === "r2" && " · R2"}
                  </div>
                </>
              )}

              {docMode === "edit" && (
                <form
                  className="flex min-h-0 flex-1 flex-col"
                  onSubmit={(e) => {
                    e.preventDefault();
                    if (saveDocMut.isPending || activeDoc.path !== selectedPath) return;
                    saveDocMut.mutate({
                      path: activeDoc.path,
                      group_id: activeDoc.group_id,
                      body: draftBody,
                      message: revMsg,
                    });
                  }}
                >
                  <textarea
                    aria-label="File contents"
                    disabled={saveDocMut.isPending}
                    value={draftBody}
                    onChange={(e) => updateDraft(e.target.value, revMsg)}
                    className="min-h-0 flex-1 resize-none border-0 px-[var(--workspace-gutter)] py-4 font-mono text-sm leading-relaxed text-zinc-900"
                  />
                  {saveDocMut.isError && <p role="alert" className="px-4 py-2 text-xs text-red-700">{saveDocMut.error.message || "Save failed. Your draft is here. Try saving again."}</p>}
                  <div className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-t border-zinc-200 bg-zinc-50 px-6 py-2.5">
                    <input
                      value={revMsg}
                      disabled={saveDocMut.isPending}
                      aria-label="Revision message"
                      onChange={(e) => updateDraft(draftBody, e.target.value)}
                      placeholder="Optional revision message..."
                      className="ui-field max-w-md sm:flex-1"
                    />
                    <div className="flex items-center gap-2">
                      <button
                        type="button"
                        disabled={saveDocMut.isPending}
                        onClick={() => { discardDraft(activeDoc.path); setDocMode("view"); }}
                        className="ui-secondary"
                      >
                        Discard
                      </button>
                      <button
                        type="submit"
                        disabled={saveDocMut.isPending}
                        className="ui-primary"
                      >
                        <Check className="h-3.5 w-3.5" />
                        Save revision (v{activeDoc.version + 1})
                      </button>
                    </div>
                  </div>
                </form>
              )}

              {docMode === "history" && (
                <div className="flex flex-1 flex-col overflow-y-auto px-[var(--workspace-gutter)] py-4">
                  <DocHistory key={activeDoc.path} doc={activeDoc} onRestored={(saved, from) => onFlash(`Restored v${from} as v${saved.version}`)} />
                </div>
              )}
            </>
          )}
        </div>
      </div>

      {newFileOpen && (
        <NewFileModal
          docs={docs}
          errorMessage={saveDocMut.isError ? saveDocMut.error.message || "Could not create this file. Try again." : ""}
          defaultGroupId={activeGroup === "all" ? "global" : activeGroup}
          isPending={saveDocMut.isPending}
          onClose={() => setNewFileOpen(false)}
          onCreate={(input) => saveDocMut.mutate(input)}
        />
      )}
    </>
  );
}
