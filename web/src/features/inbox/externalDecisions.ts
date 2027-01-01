import { useQuery } from "@tanstack/react-query";
import { api } from "../../api/v1";
import type { components } from "../../api/schema.gen";

export type ExternalDecision = components["schemas"]["ExternalDecision"];

export function useExternalDecisions() {
  const query = useQuery({
    queryKey: ["v1", "external-decisions"],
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
