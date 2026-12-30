import { isPreview } from "./preview";
import { useCallback, useEffect, useState } from "react";
import type { QueryClient } from "@tanstack/react-query";
import { messagesCollection } from "../db/collections";
import type { LiveAgentStream } from "./flockr-helpers";

const SYNCED_SSE_TOPICS = new Set([
  "agents",
  "boards",
  "board",
  "issues",
  "decisions",
  "agent-messages",
  "thread-messages",
]);

interface FlockrSSEPayload {
  topic?: string;
  type?: string;
  agentId?: string;
  threadId?: string;
  runId?: string;
  messageId?: string;
  delta?: string;
  toolCallId?: string;
  toolCallName?: string;
  parentToolCallId?: string;
  stepName?: string;
  role?: string;
  code?: string;
  content?: string;
  message?: string;
  error?: string;
  outcome?: { type?: string };
}

export function useFlockrEvents(qc: QueryClient) {
  const [streamByAgent, setStreamByAgent] = useState<Record<string, LiveAgentStream>>({});
  const [pendingAgentRun, setPendingAgentRun] = useState<Record<string, boolean>>({});
  const [threadIdHintByAgent, setThreadIdHintByAgent] = useState<Record<string, string>>({});

  useEffect(() => {
    if (isPreview) return;
    const es = new EventSource("/api/v1/events");
    es.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data) as FlockrSSEPayload;
        if (msg.type && msg.agentId) {
          const aid = msg.agentId;
          const rid = msg.runId ?? "";
          switch (msg.type) {
            case "RUN_STARTED":
              setPendingAgentRun((prev) => ({ ...prev, [aid]: true }));
              setStreamByAgent((prev) => ({ ...prev, [aid]: { runId: rid, text: "", tools: [] } }));
              return;
            case "TEXT_MESSAGE_START":
              setStreamByAgent((prev) => {
                const cur = prev[aid];
                if (cur && cur.runId === rid) {
                  const text = cur.text ? cur.text + "\n\n" : "";
                  return { ...prev, [aid]: { ...cur, text, messageStart: cur.text.length } };
                }
                return { ...prev, [aid]: { runId: rid, text: "", tools: [] } };
              });
              return;
            case "TEXT_MESSAGE_RESET":
              setStreamByAgent((prev) => {
                const cur = prev[aid];
                if (!cur || cur.runId !== rid) return prev;
                return { ...prev, [aid]: { ...cur, text: cur.text.slice(0, cur.messageStart ?? 0) } };
              });
              return;
            case "TEXT_MESSAGE_CONTENT":
              if (msg.delta) {
                const delta = msg.delta;
                setStreamByAgent((prev) => {
                  const cur = prev[aid];
                  if (cur && cur.runId === rid) {
                    return { ...prev, [aid]: { ...cur, text: cur.text + delta } };
                  }
                  return { ...prev, [aid]: { runId: rid, text: delta, tools: [] } };
                });
                setPendingAgentRun((prev) => (prev[aid] ? { ...prev, [aid]: false } : prev));
              }
              return;
            case "TEXT_MESSAGE_END":
              return;
            case "TOOL_CALL_START":
              if (msg.toolCallId && msg.toolCallName) {
                const toolId = msg.toolCallId;
                const toolName = msg.toolCallName;
                setStreamByAgent((prev) => {
                  const cur =
                    prev[aid] && prev[aid].runId === rid
                      ? prev[aid]
                      : { runId: rid, text: "", tools: [] };
                  if (cur.tools.some((t) => t.id === toolId)) return prev;
                  return {
                    ...prev,
                    [aid]: {
                      ...cur,
                      tools: [
                        ...cur.tools,
                        { id: toolId, name: toolName, status: "running", argsRaw: "" },
                      ],
                    },
                  };
                });
                setPendingAgentRun((prev) => (prev[aid] ? { ...prev, [aid]: false } : prev));
              }
              return;
            case "TOOL_CALL_ARGS":
              if (msg.toolCallId && msg.delta) {
                const toolId = msg.toolCallId;
                const delta = msg.delta;
                setStreamByAgent((prev) => {
                  const cur = prev[aid];
                  if (!cur || (rid && cur.runId !== rid)) return prev;
                  return {
                    ...prev,
                    [aid]: {
                      ...cur,
                      tools: cur.tools.map((t) =>
                        t.id === toolId ? { ...t, argsRaw: t.argsRaw + delta } : t
                      ),
                    },
                  };
                });
              }
              return;
            case "TOOL_CALL_END":
              return;
            case "TOOL_CALL_RESULT":
              if (msg.toolCallId) {
                const toolId = msg.toolCallId;
                const resultContent = msg.content;
                const errorText = msg.error;
                setStreamByAgent((prev) => {
                  const cur = prev[aid];
                  if (!cur || (rid && cur.runId !== rid)) return prev;
                  return {
                    ...prev,
                    [aid]: {
                      ...cur,
                      tools: cur.tools.map((t) =>
                        t.id === toolId
                          ? {
                              ...t,
                              status: errorText ? "error" : "done",
                              result: resultContent ?? t.result,
                              errorText: errorText ?? t.errorText,
                            }
                          : t
                      ),
                    },
                  };
                });
              }
              return;
            case "STEP_STARTED":
              if (msg.parentToolCallId && (msg.stepName === "subagent" || msg.stepName === "subagent_tool")) {
                const subId = msg.parentToolCallId;
                const role = msg.role ?? "subagent";
                const prompt = msg.content ?? "";
                const innerId = msg.toolCallId ?? "";
                const innerName = msg.toolCallName ?? "";
                const isOuter = msg.stepName === "subagent";
                setStreamByAgent((prev) => {
                  const cur =
                    prev[aid] && prev[aid].runId === rid
                      ? prev[aid]
                      : { runId: rid, text: "", tools: [], subagents: [] };
                  const list = cur.subagents ?? [];
                  const existing = list.find((s) => s.id === subId);
                  let nextList = list;
                  if (isOuter) {
                    if (!existing) {
                      nextList = [
                        ...list,
                        { id: subId, role, prompt, status: "running", steps: [] },
                      ];
                    }
                  } else if (innerId && innerName) {
                    if (!existing) {
                      nextList = [
                        ...list,
                        {
                          id: subId,
                          role,
                          prompt: "",
                          status: "running",
                          steps: [{ id: innerId, name: innerName, status: "running" }],
                        },
                      ];
                    } else {
                      nextList = list.map((s) =>
                        s.id === subId && !s.steps.some((st) => st.id === innerId)
                          ? { ...s, steps: [...s.steps, { id: innerId, name: innerName, status: "running" }] }
                          : s
                      );
                    }
                  }
                  return { ...prev, [aid]: { ...cur, subagents: nextList } };
                });
                setPendingAgentRun((prev) => (prev[aid] ? { ...prev, [aid]: false } : prev));
              }
              return;
            case "STEP_FINISHED":
              if (msg.parentToolCallId && (msg.stepName === "subagent" || msg.stepName === "subagent_tool")) {
                const subId = msg.parentToolCallId;
                const isOuter = msg.stepName === "subagent";
                const innerId = msg.toolCallId ?? "";
                const stepStatus: "done" | "error" = msg.code === "error" ? "error" : "done";
                const reply = msg.content;
                setStreamByAgent((prev) => {
                  const cur = prev[aid];
                  if (!cur || (rid && cur.runId !== rid)) return prev;
                  const list = cur.subagents ?? [];
                  const nextList = list.map((s) => {
                    if (s.id !== subId) return s;
                    if (isOuter) {
                      return { ...s, status: stepStatus, reply: reply ?? s.reply };
                    }
                    return {
                      ...s,
                      steps: s.steps.map((st) =>
                        st.id === innerId ? { ...st, status: stepStatus } : st
                      ),
                    };
                  });
                  return { ...prev, [aid]: { ...cur, subagents: nextList } };
                });
              }
              return;
            case "RUN_FINISHED":
            case "RUN_ERROR":
              setPendingAgentRun((prev) => (prev[aid] ? { ...prev, [aid]: false } : prev));
              setStreamByAgent((prev) => {
                const cur = prev[aid];
                if (!cur || (rid && cur.runId !== rid)) return prev;
                const alreadySynced = Array.from(messagesCollection.values()).some(
                  (m) => m.role === "assistant" && m.run_id === cur.runId
                );
                if (alreadySynced) {
                  const next = { ...prev };
                  delete next[aid];
                  return next;
                }
                return { ...prev, [aid]: { ...cur, finished: true } };
              });
              window.setTimeout(() => {
                setStreamByAgent((prev) => {
                  const cur = prev[aid];
                  if (!cur || !cur.finished || (rid && cur.runId !== rid)) return prev;
                  if (msg.outcome?.type === "cancelled" && cur.text) return prev;
                  const next = { ...prev };
                  delete next[aid];
                  return next;
                });
              }, 4000);
              return;
            default:
              return;
          }
        }
        if (!msg.topic || msg.topic === "connected" || SYNCED_SSE_TOPICS.has(msg.topic)) return;
        qc.invalidateQueries({ queryKey: ["v1", msg.topic] });
        if (msg.topic === "spans") {
          qc.invalidateQueries({ queryKey: ["v1", "agent-spans"] });
        }
      } catch {
        return;
      }
    };
    return () => es.close();
  }, [qc]);

  const markMessageSent = useCallback((agentId: string, threadId?: string) => {
    setPendingAgentRun((prev) => ({ ...prev, [agentId]: true }));
    if (threadId) {
      setThreadIdHintByAgent((prev) => ({ ...prev, [agentId]: threadId }));
    }
  }, []);

  const setThreadHint = useCallback((agentId: string, threadId: string) => {
    if (!threadId) return;
    setThreadIdHintByAgent((prev) => ({ ...prev, [agentId]: threadId }));
  }, []);

  const clearFinishedStream = useCallback((agentId: string, runId?: string) => {
    setPendingAgentRun((prev) => (prev[agentId] ? { ...prev, [agentId]: false } : prev));
    setStreamByAgent((prev) => {
      if (!prev[agentId] || (runId && prev[agentId]?.runId !== runId)) return prev;
      const next = { ...prev };
      delete next[agentId];
      return next;
    });
  }, []);

  const clearAgentState = useCallback((agentId: string) => {
    setStreamByAgent((prev) => {
      if (!prev[agentId]) return prev;
      const next = { ...prev };
      delete next[agentId];
      return next;
    });
    setPendingAgentRun((prev) => {
      if (!prev[agentId]) return prev;
      const next = { ...prev };
      delete next[agentId];
      return next;
    });
  }, []);

  return {
    streamByAgent,
    pendingAgentRun,
    threadIdHintByAgent,
    markMessageSent,
    setThreadHint,
    clearFinishedStream,
    clearAgentState,
  };
}
