import { stripFrontmatter, type CoreDoc, type CoreSkillGroup, type GroupProject } from "./flockr-helpers";

export interface Skill {
  dir: string;
  name: string;
  description: string;
  userOnly: boolean;
  main: CoreDoc;
  files: CoreDoc[];
  updatedAt: string;
}

export interface SkillGroup {
  id: string;
  kind: string;
  label: string;
  description: string;
  projects: string[];
  skills: Skill[];
}

export interface SkillKind {
  name: string;
  count: number;
  groups: SkillGroup[];
}

const skillFile = "/SKILL.md";
const kindOrder = ["General", "Domain"];

export const isSkillPath = (path: string) => path.startsWith("skills/");
export const isSuggestionPath = (path: string) => path.startsWith("suggestions/");

export function buildSkills(docs: CoreDoc[]): Skill[] {
  const byDir = new Map<string, CoreDoc[]>();
  const mains = docs.filter((doc) => isSkillPath(doc.path) && doc.path.endsWith(skillFile));
  for (const doc of mains) byDir.set(doc.path.slice(0, -skillFile.length), [doc]);
  for (const doc of docs) {
    if (!isSkillPath(doc.path) || doc.path.endsWith(skillFile)) continue;
    let dir = doc.path;
    while (dir.includes("/")) {
      dir = dir.slice(0, dir.lastIndexOf("/"));
      const files = byDir.get(dir);
      if (files) {
        files.push(doc);
        break;
      }
    }
  }
  return [...byDir].map(([dir, files]) => {
    const { meta } = stripFrontmatter(files[0].body);
    return {
      dir,
      name: meta.name || dir.slice(dir.lastIndexOf("/") + 1),
      description: meta.description ?? "",
      userOnly: meta["disable-model-invocation"] === "true",
      main: files[0],
      files,
      updatedAt: files.reduce((latest, file) => (file.updated_at > latest ? file.updated_at : latest), ""),
    };
  }).sort((a, b) => a.name.localeCompare(b.name));
}

export function findSkill(skills: Skill[], path: string): Skill | undefined {
  return skills.find((skill) => skill.files.some((file) => file.path === path));
}

export function groupSkills(skills: Skill[], groups: CoreSkillGroup[], projects: GroupProject[]): SkillKind[] {
  const known = new Map(groups.map((group) => [group.id, group]));
  const byGroup = new Map<string, SkillGroup>();
  for (const skill of skills) {
    const id = skill.main.group_id;
    let group = byGroup.get(id);
    if (!group) {
      const name = known.get(id)?.name ?? id;
      const split = name.indexOf(": ");
      group = {
        id,
        kind: split > 0 ? name.slice(0, split) : "Other",
        label: split > 0 ? name.slice(split + 2) : name,
        description: known.get(id)?.description ?? "",
        projects: projects.filter((project) => project.group_id === id).map((project) => project.project_name),
        skills: [],
      };
      byGroup.set(id, group);
    }
    group.skills.push(skill);
  }
  const kinds = new Map<string, SkillKind>();
  for (const group of [...byGroup.values()].sort((a, b) => a.label.localeCompare(b.label))) {
    const kind = kinds.get(group.kind) ?? { name: group.kind, count: 0, groups: [] };
    kind.count += group.skills.length;
    kind.groups.push(group);
    kinds.set(group.kind, kind);
  }
  const rank = (name: string) => {
    const index = kindOrder.indexOf(name);
    return index < 0 ? kindOrder.length : index;
  };
  return [...kinds.values()].sort((a, b) => rank(a.name) - rank(b.name) || a.name.localeCompare(b.name));
}

export function changedLabel(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.valueOf())) return "";
  const now = new Date();
  const days = Math.round((new Date(now).setHours(0, 0, 0, 0) - new Date(date).setHours(0, 0, 0, 0)) / 86_400_000);
  if (days <= 0) return "Today";
  if (days === 1) return "Yesterday";
  return date.toLocaleDateString(undefined, {
    day: "numeric",
    month: "short",
    ...(date.getFullYear() === now.getFullYear() ? {} : { year: "numeric" }),
  });
}
