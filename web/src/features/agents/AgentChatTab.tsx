import { useMemo } from "react";
import { Bot } from "lucide-react";
import type { MessageRow } from "../../db/collections";
import {
  decodeSpanAttrs,
  parseToolPayload,
  type ActorsSpan,
  type AgentRow,
  type AvailableSkill,
  type LiveAgentStream,
  type LiveSubagentRun,
  type LiveSubagentStep,
} from "../../lib/flockr-helpers";
import {
  Conversation,
  ConversationContent,
  ConversationEmptyState,
  ConversationScrollButton,
} from "../../components/ai-elements/conversation";
import {
  Message,
  MessageContent,
  MessageResponse,
} from "../../components/ai-elements/message";
import { Shimmer } from "../../components/ai-elements/shimmer";
import {
  ToolCallGroup,
  type GroupedToolStep,
} from "../../components/tool-call-group";
import { SubagentCard } from "../../components/subagent-card";
import { AgentComposer } from "./AgentComposer";

export interface AgentChatTabProps {
  activeAgent: AgentRow;
  onFlash: (message: string) => void;
  threadId: string;
  readOnly: boolean;
  canCancel: boolean;
  messages: MessageRow[];
  activeStream?: LiveAgentStream;
  pendingRun: boolean;
  showTools: boolean;
  spans: ActorsSpan[];
  spansLoading: boolean;
  availableSkills: AvailableSkill[];
  readyConnectorsCount: number;
  onOpenConfig: () => void;
  onMessageSent: (agentId: string, threadId?: string) => void;
  onCancelRun: (recipient: string) => void;
}

export function AgentChatTab({
  activeAgent,
  onFlash,
  threadId,
  readOnly,
  canCancel,
  messages,
  activeStream,
  pendingRun,
  showTools,
  spans,
  spansLoading,
  availableSkills,
  readyConnectorsCount,
  onOpenConfig,
  onMessageSent,
  onCancelRun,
}: AgentChatTabProps) {
  const { toolSpansByRunId, subagentsByRunId } = useMemo(() => {
    const toolMap: Record<string, ActorsSpan[]> = {};
    const subMap: Record<string, LiveSubagentRun[]> = {};
    for (const sp of spans) {
      if (!sp.run_id) continue;
      if (sp.name.startsWith("tool.")) {
        if (!toolMap[sp.run_id]) toolMap[sp.run_id] = [];
        toolMap[sp.run_id].push(sp);
      } else if (sp.name.startsWith("subagent.")) {
        const attrs = decodeSpanAttrs(sp.attributes);
        const rawSteps = Array.isArray(attrs.steps) ? attrs.steps : [];
        const steps: LiveSubagentStep[] = rawSteps.map((st, idx) => {
          const item = (st && typeof st === "object" ? st : {}) as Record<string, unknown>;
          return {
            id: typeof item.id === "string" && item.id ? item.id : `${sp.span_id}-${idx}`,
            name: typeof item.name === "string" ? item.name : "tool",
            status: item.status === "error" ? "error" : "done",
            durationMs: typeof item.duration_ms === "number" ? item.duration_ms : undefined,
          };
        });
        if (!subMap[sp.run_id]) subMap[sp.run_id] = [];
        subMap[sp.run_id].push({
          id: sp.span_id,
          role: typeof attrs.role === "string" && attrs.role ? attrs.role : sp.name.replace(/^subagent\./, ""),
          prompt: typeof attrs.prompt === "string" ? attrs.prompt : "",
          status: sp.status === "error" ? "error" : "done",
          steps,
          reply: typeof attrs.reply === "string" ? attrs.reply : undefined,
          durationMs: sp.duration_ms,
        });
      }
    }
    for (const key of Object.keys(toolMap)) {
      toolMap[key].sort((a, b) => new Date(a.started_at).getTime() - new Date(b.started_at).getTime());
    }
    return { toolSpansByRunId: toolMap, subagentsByRunId: subMap };
  }, [spans]);

  const activeStreamText = activeStream?.text ?? "";
  const activeStreamTools = activeStream?.tools ?? [];
  const activeStreamSubagents = activeStream?.subagents ?? [];
  const lastMsgIsUser = messages.length === 0 || messages[messages.length - 1]?.role === "user";
  const showThinking = pendingRun && lastMsgIsUser && activeStreamTools.length === 0 && activeStreamSubagents.length === 0;
  const isStreaming = Boolean(
    activeStreamText ||
      activeStreamTools.length > 0 ||
      activeStreamSubagents.length > 0 ||
      showThinking
  );

  return (
    <>
      <Conversation className="min-h-0 flex-1 border-t border-zinc-200 bg-white">
        <ConversationContent className="mx-auto w-full max-w-[1040px] gap-6 px-[var(--workspace-gutter)] py-6 text-sm [overflow-wrap:anywhere]">
          {messages.length === 0 &&
          !activeStreamText &&
          activeStreamTools.length === 0 &&
          !pendingRun ? (
            <ConversationEmptyState
              icon={<Bot className="size-8 text-muted-foreground" />}
              title={`${activeAgent.name} is ready`}
              description={activeAgent.role || `Start a conversation with ${activeAgent.name}.`}
            >
              <div className="flex flex-col items-center gap-2 text-center">
                <div className="flex size-10 items-center justify-center rounded-full border border-border bg-secondary text-foreground">
                  <Bot className="size-5" />
                </div>
                <div className="space-y-1">
                  <h3 className="text-sm font-medium text-foreground">
                    {activeAgent.name} is ready
                  </h3>
                  {activeAgent.role && (
                    <p className="max-w-md text-xs leading-relaxed text-muted-foreground">
                      {activeAgent.role}
                    </p>
                  )}
                </div>
              </div>
            </ConversationEmptyState>
          ) : (
            <>
              {showTools && spansLoading && messages.length > 0 && (
                <div className="px-1 py-0.5 text-xs text-zinc-400">Loading tool activity...</div>
              )}
              {messages.map((m) => {
                const runSubagents =
                  showTools && m.role !== "user" && m.run_id
                    ? (subagentsByRunId[m.run_id] ?? [])
                    : [];
                const runTools =
                  showTools && m.role !== "user" && m.run_id
                    ? (toolSpansByRunId[m.run_id] ?? []).filter(
                        (sp) => runSubagents.length === 0 || sp.name !== "tool.subagent"
                      )
                    : [];
                const groupedSteps: GroupedToolStep[] = runTools.map((sp) => {
                  const attrs = decodeSpanAttrs(sp.attributes);
                  const rawIn = attrs.args ?? attrs.arguments ?? attrs.input;
                  const rawOut = attrs.output ?? attrs.result;
                  const errTxt =
                    typeof attrs.error === "string" && attrs.error ? attrs.error : undefined;
                  return {
                    id: sp.span_id,
                    name: sp.name.replace(/^tool\./, ""),
                    status: sp.status === "error" || errTxt ? "error" : "done",
                    durationMs: sp.duration_ms,
                    input: typeof rawIn === "string" ? parseToolPayload(rawIn) : rawIn,
                    output: typeof rawOut === "string" ? parseToolPayload(rawOut) : rawOut,
                    errorText: errTxt,
                  };
                });
                return (
                  <div key={m.id} className="flex flex-col gap-1.5">
                    {runSubagents.map((sub) => (
                      <SubagentCard key={sub.id} run={sub} />
                    ))}
                    {groupedSteps.length > 0 && <ToolCallGroup steps={groupedSteps} />}
                    <Message from={m.role === "user" ? "user" : "assistant"}>
                      <MessageContent className="[&_img]:my-1.5 [&_img]:max-h-56 [&_img]:max-w-full [&_img]:rounded-md [&_img]:border [&_img]:border-zinc-200 [&_img]:object-contain">
                        {m.role === "user" && !m.content.includes("/api/v1/uploads/") ? (
                          <span className="whitespace-pre-wrap">{m.content}</span>
                        ) : (
                          <MessageResponse>{m.content || ""}</MessageResponse>
                        )}
                      </MessageContent>
                    </Message>
                  </div>
                );
              })}
              {showTools && activeStreamSubagents.map((sub) => (
                <SubagentCard key={sub.id} run={sub} />
              ))}
              {showTools &&
                activeStreamTools.filter((tc) => activeStreamSubagents.length === 0 || tc.name !== "subagent").length >
                  0 && (
                <ToolCallGroup
                  active={pendingRun}
                  steps={activeStreamTools
                    .filter((tc) => activeStreamSubagents.length === 0 || tc.name !== "subagent")
                    .map((tc) => ({
                      id: tc.id,
                      name: tc.name,
                      status:
                        tc.status === "done"
                          ? "done"
                          : tc.status === "error"
                            ? "error"
                            : "running",
                      input: parseToolPayload(tc.argsRaw),
                      output: tc.result !== undefined ? parseToolPayload(tc.result) : undefined,
                      errorText: tc.errorText,
                    }))}
                />
              )}
              {activeStreamText ? (
                <Message from="assistant">
                  <MessageContent>
                    <MessageResponse isAnimating>{activeStreamText}</MessageResponse>
                  </MessageContent>
                </Message>
              ) : showThinking ? (
                <Message from="assistant">
                  <MessageContent>
                    <Shimmer className="text-sm">Thinking...</Shimmer>
                  </MessageContent>
                </Message>
              ) : null}
            </>
          )}
        </ConversationContent>
        <ConversationScrollButton />
      </Conversation>

      {readOnly ? (
        <div className="ui-meta border-t border-zinc-200 py-4 text-center">Read-only conversation</div>
      ) : <AgentComposer
        onFlash={onFlash}
        activeAgent={activeAgent}
        threadId={threadId}
        canCancel={canCancel}
        isStreaming={isStreaming || pendingRun}
        availableSkills={availableSkills}
        readyConnectorsCount={readyConnectorsCount}
        onOpenConfig={onOpenConfig}
        onMessageSent={onMessageSent}
        onCancelRun={onCancelRun}
      />}
    </>
  );
}
