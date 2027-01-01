import { useQuery } from "@tanstack/react-query";
import { api } from "../../api/v1";
import type { components } from "../../api/schema.gen";

export type SnapperTask = components["schemas"]["SnapperTask"];

const EVERY = 5 * 60_000;
const refresh = { refetchInterval: EVERY, refetchOnWindowFocus: "always", retry: false } as const;
const ID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|^[a-z]+_(?=[A-Za-z]*\d)[A-Za-z0-9]{8,}$|^(?=[a-z]*\d)[a-z0-9]{24,}$/i;

const plain = (value: unknown) =>
  typeof value === "string" ? value.split(", ").filter(part => !ID.test(part)).join(", ") || null : null;

const readable = (task: SnapperTask): SnapperTask => ({
  ...task,
  priority: plain(task.priority),
  category: plain(task.category),
  system: plain(task.system),
  assignee: plain(task.assignee),
});

export const snapperPrefix = (tasks: SnapperTask[]) => tasks[0]?.identifier.replace(/-\d+$/, "");

function unwrap<T>({ data, error, response }: { data?: T; error?: { detail?: string }; response: Response }) {
  if (!data) throw new Error(error?.detail || `Request failed with status ${response.status}`);
  return data;
}

export function useSnapperTasks(used: (tasks: SnapperTask[]) => boolean) {
  return useQuery({
    queryKey: ["v1", "snapper", "tasks"],
    queryFn: async () => {
      const data = unwrap(await api.GET("/api/v1/snapper/tasks", { params: { query: { include_done: true } } }));
      return { ...data, tasks: data.tasks.map(readable) };
    },
    enabled: query => !query.state.data || used(query.state.data.tasks),
    staleTime: EVERY,
    ...refresh,
  });
}

export function useSnapperTask(identifier: string) {
  return useQuery({
    queryKey: ["v1", "snapper", "task", identifier],
    queryFn: async () => {
      const data = unwrap(await api.GET("/api/v1/snapper/tasks/{identifier}", { params: { path: { identifier } } }));
      return { ...data, task: readable(data.task) };
    },
    ...refresh,
  });
}

export function webUrl(url: string) {
  return /^https?:\/\//i.test(url) ? url : "";
}
