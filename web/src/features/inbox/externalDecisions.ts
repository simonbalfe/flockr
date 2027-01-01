import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../../api/v1";
import type { components } from "../../api/schema.gen";

export type ExternalDecision = components["schemas"]["ExternalDecision"];

const queryKey = ["v1", "external-decisions"];

export function useAnswerSnapper(decision: ExternalDecision, onSent: () => void) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (answer: string) => {
      const { error, response } = await api.POST("/api/v1/snapper/tasks/{identifier}/answer", {
        params: { path: { identifier: decision.task } },
        body: { answer },
      });
      if (!response.ok) throw new Error((error?.detail || `Request failed with status ${response.status}`).replace(/\.$/, ""));
    },
    onSuccess: async () => {
      onSent();
      await client.cancelQueries({ queryKey });
      client.setQueryData<components["schemas"]["SnapperDecisionsResponseBody"]>(queryKey, data =>
        data && { ...data, decisions: data.decisions.filter(d => d.id !== decision.id) });
      await client.invalidateQueries({ queryKey });
    },
  });
}

export function useExternalDecisions() {
  const query = useQuery({
    queryKey,
    queryFn: async () => {
      const { data, error, response } = await api.GET("/api/v1/snapper/decisions");
      if (!data) throw new Error(error?.detail || `Request failed with status ${response.status}`);
      return data;
    },
    refetchInterval: q => q.state.data?.configured === false ? false : 2 * 60_000,
    refetchOnWindowFocus: "always",
    retry: false,
  });
  return {
    items: query.data?.decisions ?? [],
    pending: query.isPending,
    error: query.error ? `Some decisions did not load: ${query.error.message}` : "",
    retry: () => void query.refetch(),
  };
}

export type ExternalDecisions = ReturnType<typeof useExternalDecisions>;
