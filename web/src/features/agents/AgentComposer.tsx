import { AgentModelPicker } from "./ProviderModelPicker";
import { appFetch, isPreview } from "../../lib/preview";
import { useRecipientState } from "./useRecipientState";
import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FileText, Loader2, Paperclip, Send, Slash, Square, X } from "lucide-react";
import { api } from "../../api/v1";
import {
  selectedSkillsForAgent,
  type AgentRow,
  type AvailableSkill,
} from "../../lib/flockr-helpers";
import type { ChatStatus } from "../../lib/ui-types";
import {
  PromptInput,
  PromptInputBody,
  PromptInputFooter,
  PromptInputSubmit,
  PromptInputTextarea,
  PromptInputTools,
} from "../../components/ai-elements/prompt-input";

const MAX_UPLOAD_BYTES = 1 << 30;
const MAX_BUFFERED_RETRY_BYTES = 100 * (1 << 20);

async function postUpload(form: FormData, fileSize: number): Promise<Response> {
  const resp = await appFetch("/api/v1/uploads", { method: "POST", body: form });
  const desktopDroppedBody = window.location.protocol === "wails:" && resp.status === 400;
  if (!desktopDroppedBody || fileSize > MAX_BUFFERED_RETRY_BYTES) return resp;
  const encoded = new Response(form);
  return appFetch("/api/v1/uploads", {
    method: "POST",
    headers: { "Content-Type": encoded.headers.get("Content-Type") ?? "" },
    body: await encoded.arrayBuffer(),
  });
}

export interface UploadedAttachment {
  id: string;
  name: string;
  mime_type: string;
  size_bytes: number;
  url: string;
  path: string;
  is_image: boolean;
  text_body?: string;
}

export interface AgentComposerProps {
  activeAgent: AgentRow;
  onFlash: (message: string) => void;
  threadId: string;
  canCancel: boolean;
  isStreaming: boolean;
  availableSkills: AvailableSkill[];
  readyConnectorsCount: number;
  onOpenConfig: () => void;
  onMessageSent: (agentId: string, threadId?: string) => void;
  onCancelRun: (recipient: string) => void;
}

function shortSkillName(raw: string): string {
  const parts = raw.split("/").filter(Boolean);
  return parts[parts.length - 1] ?? raw;
}

function skillCategory(raw: string): string {
  const parts = raw.split("/").filter(Boolean);
  return parts.length >= 2 ? parts[parts.length - 2] : "";
}

function activeSlashToken(text: string): { query: string; start: number } | null {
  const m = text.match(/(?:^|\s)\/([a-zA-Z0-9_-]*)$/);
  if (!m) return null;
  const slashIdx = text.lastIndexOf("/");
  if (slashIdx < 0) return null;
  return { query: m[1].toLowerCase(), start: slashIdx };
}

function formatAttachmentBlock(att: UploadedAttachment): string {
  if (att.is_image) {
    return `![${att.name}](${att.url})`;
  }
  if (att.text_body) {
    return `[${att.name}](${att.url})\n\`\`\`\n${att.text_body}\n\`\`\``;
  }
  return `[${att.name}](${att.url}) (path: \`${att.path}\`, ${att.size_bytes} bytes)`;
}

export function AgentComposer({
  activeAgent,
  onFlash,
  threadId,
  canCancel,
  isStreaming,
  availableSkills,
  readyConnectorsCount,
  onOpenConfig,
  onMessageSent,
  onCancelRun,
}: AgentComposerProps) {
  const qc = useQueryClient();
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const agentId = activeAgent.id;
  const draftKey = `${agentId}:${threadId}`;
  const [chatInput, setChatInput] = useRecipientState(draftKey, "");
  const [attachments, setAttachments] = useRecipientState<UploadedAttachment[]>(draftKey, []);
  const [queuedMessages, setQueuedMessages] = useRecipientState<string[]>(draftKey, []);
  const [uploadingCount, setUploadingCount] = useRecipientState(draftKey, 0);
  const [uploadError, setUploadError] = useRecipientState(draftKey, "");
  const [sendError, setSendError] = useRecipientState(draftKey, "");
  const [slashIndex, setSlashIndex] = useState(0);
  const [dragOver, setDragOver] = useState(false);

  const selectedSkills = useMemo(() => selectedSkillsForAgent(activeAgent), [activeAgent]);
  const scopedSkills = useMemo(() => {
    if (selectedSkills.length === 0) return availableSkills;
    const set = new Set(selectedSkills.map((s) => s.toLowerCase()));
    return availableSkills.filter((sk) => {
      const full = sk.name.toLowerCase();
      const short = shortSkillName(sk.name).toLowerCase();
      return set.has(full) || set.has(short) || set.has(sk.id.toLowerCase());
    });
  }, [availableSkills, selectedSkills]);

  const slashMatch = useMemo(() => activeSlashToken(chatInput), [chatInput]);
  const slashMatches = useMemo(() => {
    if (!slashMatch) return [];
    const q = slashMatch.query;
    return scopedSkills
      .filter((s) => {
        const short = shortSkillName(s.name).toLowerCase();
        return !q || short.includes(q) || s.name.toLowerCase().includes(q) || s.desc.toLowerCase().includes(q);
      })
      .slice(0, 8);
  }, [scopedSkills, slashMatch]);

  const sendMsgMut = useMutation({
    mutationFn: async ({ recipient, content }: { key: string; recipient: string; content: string }) => {
      const { data, error } = await api.POST("/api/v1/agents/{id}/messages", {
        params: { path: { id: recipient } },
        body: { content },
      });
      if (error || !data) throw new Error("Failed to send message");
      return data;
    },
    onError: (_, { key, content }) => {
      setQueuedMessages((prev) => [content, ...prev], key);
      setSendError("Message not sent. Retry or remove it to resume the queue.", key);
    },
    onSuccess: (data, { recipient }) => {
      onMessageSent(recipient, data.thread_id);
      qc.invalidateQueries({ queryKey: ["v1", "agent-spans", recipient] });
      qc.invalidateQueries({ queryKey: ["v1", "spans"] });
    },
  });

  const uploadFiles = async (files: File[]) => {
    if (files.length === 0) return;
    setUploadError("");
    setUploadingCount((c) => c + files.length);
    const reportUploadError = (message: string) =>
      setUploadError((prev) => (prev ? `${prev}\n${message}` : message));
    for (const file of files) {
      const name = file.name || "pasted-image.png";
      try {
        if (file.size > MAX_UPLOAD_BYTES) {
          reportUploadError(`${name} is over the 1 GB upload limit and was not uploaded.`);
          continue;
        }
        const fd = new FormData();
        fd.append("file", file, name);
        const resp = await postUpload(fd, file.size);
        if (!resp.ok) {
          throw new Error((await resp.text()) || `Upload failed (${resp.status})`);
        }
        const uploaded = (await resp.json()) as UploadedAttachment;
        setAttachments((prev) => [...prev, uploaded]);
      } catch (err) {
        reportUploadError(`${name}: ${err instanceof Error ? err.message.trim() : "Upload failed"}`);
      } finally {
        setUploadingCount((c) => Math.max(0, c - 1));
      }
    }
  };

  const applySlashSkill = (skill: AvailableSkill) => {
    if (!slashMatch) return;
    const prefix = chatInput.slice(0, slashMatch.start);
    const short = shortSkillName(skill.name);
    setChatInput(`${prefix}/${short} `);
    setSlashIndex(0);
    requestAnimationFrame(() => {
      textareaRef.current?.focus();
    });
  };

  const cancelMut = useMutation({
    mutationFn: async (recipient: string) => {
      const response = await appFetch(`/api/v1/agents/${encodeURIComponent(recipient)}/cancel`, { method: "POST" });
      if (!response.ok) throw new Error("Could not stop this run");
    },
    onSuccess: (_, recipient) => {
      onCancelRun(recipient);
      qc.invalidateQueries({ queryKey: ["v1", "agent-spans", recipient] });
    },
  });

  const sending = useRef(false);
  const send = (content: string) => {
    sending.current = true;
    sendMsgMut.mutate({ key: draftKey, recipient: agentId, content }, {
      onSettled: () => { sending.current = false; },
    });
  };

  useEffect(() => {
    if (!isStreaming && !sending.current && !sendMsgMut.isPending && !cancelMut.isPending && !sendError && queuedMessages.length) {
      const [next, ...rest] = queuedMessages;
      setQueuedMessages(rest);
      send(next);
    }
  }, [draftKey, isStreaming, sendMsgMut.isPending, cancelMut.isPending, sendError, queuedMessages]);

  const forceSendQueued = async (idx: number) => {
    const target = queuedMessages[idx];
    if (!target || sending.current || cancelMut.isPending || (isStreaming && !canCancel)) return;
    if (isStreaming) {
      try {
        await cancelMut.mutateAsync(agentId);
      } catch {
        return;
      }
    }
    setSendError("");
    setQueuedMessages((prev) => prev.filter((_, i) => i !== idx));
    send(target);
  };

  const submitCurrent = () => {
    const trimmed = chatInput.trim();
    if ((!trimmed && attachments.length === 0) || uploadingCount > 0) return;
    const parts: string[] = [];
    if (trimmed) parts.push(trimmed);
    for (const att of attachments) {
      parts.push(formatAttachmentBlock(att));
    }
    const payload = parts.join("\n\n");
    setChatInput("");
    setAttachments([]);
    setUploadError("");
    if (isStreaming || sending.current || queuedMessages.length || cancelMut.isPending) {
      setQueuedMessages((prev) => [...prev, payload]);
    } else {
      send(payload);
    }
  };

  const chatStatus: ChatStatus = sendMsgMut.isPending
    ? "submitted"
    : isStreaming
      ? "streaming"
      : "ready";

  const selectedSkillCount = selectedSkillsForAgent(activeAgent).length;

  return (
    <div
      className="@container shrink-0 border-t border-border bg-white px-[var(--workspace-gutter)] py-4"
      onDragOver={(e) => {
        e.preventDefault();
        setDragOver(true);
      }}
      onDragLeave={() => setDragOver(false)}
      onDrop={(e) => {
        e.preventDefault();
        setDragOver(false);
        if (isPreview) return;
        const files = Array.from(e.dataTransfer.files ?? []);
        if (files.length > 0) void uploadFiles(files);
      }}
    >
      <div className="relative mx-auto w-full max-w-[976px]">
        {slashMatches.length > 0 && (
          <div className="absolute bottom-full left-0 right-0 z-20 mb-1.5 max-h-64 overflow-y-auto rounded-lg border border-zinc-200 bg-white p-1 shadow-lg">
            <div className="px-2 py-1 text-[11px] font-semibold uppercase tracking-wider text-zinc-400">
              Skills — Tab or Enter to insert
            </div>
            {slashMatches.map((sk, idx) => {
              const short = shortSkillName(sk.name);
              const cat = skillCategory(sk.name);
              return (
                <button
                  key={sk.id}
                  type="button"
                  onMouseDown={(e) => {
                    e.preventDefault();
                    applySlashSkill(sk);
                  }}
                  onClick={() => applySlashSkill(sk)}
                  className={`flex w-full items-baseline justify-between gap-3 rounded-md px-2.5 py-1.5 text-left text-xs ${
                    idx === slashIndex ? "bg-zinc-900 text-white" : "text-zinc-800 hover:bg-zinc-100"
                  }`}
                >
                  <span className="flex shrink-0 items-baseline gap-2">
                    <span className="font-mono font-semibold">/{short}</span>
                    {cat && (
                      <span
                        className={`rounded px-1 py-0.5 text-[10px] ${
                          idx === slashIndex ? "bg-zinc-800 text-zinc-300" : "bg-zinc-100 text-zinc-500"
                        }`}
                      >
                        {cat}
                      </span>
                    )}
                  </span>
                  <span
                    className={`truncate text-[11px] ${
                      idx === slashIndex ? "text-zinc-300" : "text-zinc-500"
                    }`}
                  >
                    {sk.desc}
                  </span>
                </button>
              );
            })}
          </div>
        )}

        {queuedMessages.length > 0 && (
          <div className="mb-2 flex max-h-36 flex-col gap-1 overflow-y-auto rounded-lg border border-zinc-200 bg-zinc-50 px-3 py-2 text-xs">
            <div className="text-[11px] font-semibold uppercase tracking-wider text-zinc-400">
              Queued for {activeAgent.name} ({queuedMessages.length})
            </div>
            {sendError && <p role="alert" className="text-red-700">{sendError}</p>}
            {queuedMessages.map((qMsg, idx) => (
              <div
                key={`${idx}-${qMsg.slice(0, 16)}`}
                className="flex items-center justify-between gap-2 rounded bg-white px-2 py-1 text-zinc-700 ring-1 ring-zinc-200/70"
              >
                <span className="truncate">{qMsg}</span>
                <div className="flex shrink-0 items-center gap-1">
                  {(!isStreaming || canCancel) && <button
                    type="button"
                    onClick={() => void forceSendQueued(idx)}
                    disabled={sendMsgMut.isPending || cancelMut.isPending}
                    className="inline-flex items-center gap-1 rounded border border-zinc-200 bg-zinc-50 px-1.5 py-0.5 text-[11px] font-medium text-zinc-700 hover:border-zinc-900 hover:bg-zinc-900 hover:text-white disabled:opacity-50"
                    title="Cancel current turn and send now"
                  >
                    <Send className="size-2.5" />
                    <span>{sendError && idx === 0 ? "Retry" : "Send now"}</span>
                  </button>}
                  <button
                    type="button"
                    disabled={cancelMut.isPending}
                    onClick={() => {
                      if (idx === 0) setSendError("");
                      setQueuedMessages((prev) => prev.filter((_, i) => i !== idx));
                    }}
                    className="rounded p-0.5 text-zinc-400 hover:bg-zinc-100 hover:text-zinc-800"
                    aria-label="Remove queued message"
                  >
                    <X className="size-3" />
                  </button>
                </div>
              </div>
            ))}
          </div>
        )}

        {attachments.length > 0 && (
          <div className="mb-2 flex flex-wrap gap-2">
            {attachments.map((att) => (
              <div
                key={att.id}
                className="inline-flex items-center gap-1.5 rounded-md border border-zinc-200 bg-zinc-50 px-2 py-1 text-xs text-zinc-700"
              >
                {att.is_image ? (
                  <img
                    src={att.url}
                    alt={att.name}
                    className="h-6 w-6 rounded object-cover"
                  />
                ) : (
                  <FileText className="size-3.5 text-zinc-500" />
                )}
                <span className="max-w-[180px] truncate font-mono text-[11px]">{att.name}</span>
                <button
                  type="button"
                  onClick={() => setAttachments((prev) => prev.filter((x) => x.id !== att.id))}
                  className="rounded p-0.5 text-zinc-400 hover:bg-zinc-200 hover:text-zinc-800"
                  aria-label={`Remove ${att.name}`}
                >
                  <X className="size-3" />
                </button>
              </div>
            ))}
          </div>
        )}

        {cancelMut.isError && cancelMut.variables === agentId && (
          <p role="alert" className="text-xs text-red-700">Could not stop this run. Try again.</p>
        )}
        {uploadError && (
          <div role="alert" className="mb-1.5 whitespace-pre-line text-xs text-red-600">{uploadError}</div>
        )}

        <input
          ref={fileInputRef}
          type="file"
          multiple
          className="hidden"
          onChange={(e) => {
            const files = Array.from(e.target.files ?? []);
            if (files.length > 0) void uploadFiles(files);
            e.target.value = "";
          }}
        />

        <PromptInput
          className={dragOver ? "ring-2 ring-zinc-900" : undefined}
          onSubmit={() => {
            if (slashMatches.length > 0) {
              applySlashSkill(slashMatches[Math.min(slashIndex, slashMatches.length - 1)]);
              return;
            }
            submitCurrent();
          }}
        >
          <PromptInputBody>
            <PromptInputTextarea
              disabled={isPreview}
              ref={textareaRef}
              value={chatInput}
              onChange={(e) => {
                setChatInput(e.currentTarget.value);
                setSlashIndex(0);
              }}
              onPaste={(e) => {
                const items = Array.from(e.clipboardData?.items ?? []);
                const files: File[] = [];
                for (const item of items) {
                  if (item.kind === "file") {
                    const f = item.getAsFile();
                    if (f) files.push(f);
                  }
                }
                if (files.length > 0) {
                  e.preventDefault();
                  void uploadFiles(files);
                }
              }}
              onKeyDown={(e) => {
                if (slashMatches.length === 0) return;
                if (e.key === "ArrowDown") {
                  e.preventDefault();
                  setSlashIndex((i) => (i + 1) % slashMatches.length);
                } else if (e.key === "ArrowUp") {
                  e.preventDefault();
                  setSlashIndex((i) => (i - 1 + slashMatches.length) % slashMatches.length);
                } else if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey)) {
                  e.preventDefault();
                  applySlashSkill(slashMatches[Math.min(slashIndex, slashMatches.length - 1)]);
                } else if (e.key === "Escape") {
                  e.preventDefault();
                  setChatInput((prev) => (slashMatch ? prev.slice(0, slashMatch.start) : prev));
                }
              }}
              aria-label={`Message ${activeAgent.name}`}
              placeholder={isPreview ? "Read-only conversation" : `Message ${activeAgent.name}…`}
            />
          </PromptInputBody>
          <PromptInputFooter className="min-w-0 flex-wrap gap-2">
            <PromptInputTools className="max-w-full flex-wrap">
              <button
                type="button"
                onClick={() => fileInputRef.current?.click()}
                disabled={isPreview || uploadingCount > 0}
                className="inline-flex items-center gap-1 rounded px-1.5 py-1 text-xs text-zinc-500 transition-colors hover:bg-zinc-100 hover:text-zinc-900 disabled:opacity-50"
                title="Upload files or images"
              >
                {uploadingCount > 0 ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : (
                  <Paperclip className="size-3.5" />
                )}
                <span className="sr-only @sm:not-sr-only">Attach</span>
              </button>
              <button
                type="button"
                onClick={() => {
                  setChatInput((prev) => (prev.endsWith("/") ? prev : `${prev}${prev && !prev.endsWith(" ") ? " " : ""}/`));
                  setSlashIndex(0);
                }}
                className="inline-flex items-center gap-1 rounded px-1.5 py-1 text-xs text-zinc-500 transition-colors hover:bg-zinc-100 hover:text-zinc-900"
                disabled={isPreview}
                title="Insert /skill command"
              >
                <Slash className="size-3" />
                <span className="sr-only @sm:not-sr-only">Skills</span>
              </button>
              <span className="mx-1 hidden h-3.5 w-px bg-zinc-200 @lg:block" />
              <button
                type="button"
                onClick={onOpenConfig}
                className="hidden text-xs text-zinc-500 transition-colors hover:text-zinc-900 @lg:block"
              >
                {selectedSkillCount === 0
                  ? `All ${availableSkills.length} ${availableSkills.length === 1 ? "skill" : "skills"}`
                  : `${selectedSkillCount} ${selectedSkillCount === 1 ? "skill" : "skills"}`}
                {" · "}
                {readyConnectorsCount} {readyConnectorsCount === 1 ? "connector" : "connectors"}
              </button>
            </PromptInputTools>
            <AgentModelPicker key={agentId} agent={activeAgent} compact onFlash={onFlash} />
            <div className="ml-auto flex items-center gap-1.5">
              {!isPreview && isStreaming && canCancel && (
                <button
                  type="button"
                  onClick={() => cancelMut.mutate(agentId)}
                  disabled={cancelMut.isPending}
                  className="inline-flex h-8 items-center gap-1.5 rounded-md bg-zinc-900 px-3 text-xs font-medium text-white transition-colors hover:bg-zinc-800 disabled:opacity-50"
                  title="Stop active run"
                >
                  <Square className="size-2.5 fill-current" />
                  <span>Stop</span>
                </button>
              )}
              {(!isStreaming || chatInput.trim() || attachments.length > 0) && (
                <PromptInputSubmit
                  aria-label={`${isStreaming ? "Queue for" : "Send to"} ${activeAgent.name}`}
                  status={isStreaming ? "ready" : chatStatus}
                  disabled={
                    uploadingCount > 0 ||
                    (!chatInput.trim() && attachments.length === 0)
                  }
                />
              )}
            </div>
          </PromptInputFooter>
        </PromptInput>
      </div>
    </div>
  );
}
