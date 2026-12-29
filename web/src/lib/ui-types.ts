export type ChatStatus = "submitted" | "streaming" | "ready" | "error";

export type UIMessage = {
  id: string;
  role: "system" | "user" | "assistant";
  parts: { type: "text"; text: string }[];
};

type ToolState =
  | "input-streaming"
  | "input-available"
  | "approval-requested"
  | "approval-responded"
  | "output-available"
  | "output-error"
  | "output-denied";

export type ToolUIPart = {
  type: `tool-${string}`;
  state: ToolState;
  input?: unknown;
  output?: unknown;
  errorText?: string;
};

export type DynamicToolUIPart = {
  type: "dynamic-tool";
  toolName: string;
  state: ToolState;
  input?: unknown;
  output?: unknown;
  errorText?: string;
};
