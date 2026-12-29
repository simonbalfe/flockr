import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { basename, extname, join } from "node:path";
import { createInterface } from "node:readline";

type IncomingToolCall = {
	id?: string;
	type?: string;
	function?: {
		name?: string;
		arguments?: string;
	};
};

type IncomingMessage = {
	role: string;
	content?: string;
	name?: string;
	tool_calls?: IncomingToolCall[];
	tool_call_id?: string;
};

type IncomingTool = {
	type?: string;
	function?: {
		name: string;
		description?: string;
		parameters?: Record<string, unknown>;
	};
	name?: string;
	description?: string;
	parameters?: Record<string, unknown>;
};

type InferRequest = {
	id: string;
	model?: string;
	systemPrompt?: string;
	messages?: IncomingMessage[];
	tools?: IncomingTool[];
};

function resolveGlobalModule(pkg: string): string {
	const candidates: string[] = [];
	if (process.env.NODE_PATH) {
		for (const p of process.env.NODE_PATH.split(":")) {
			if (p.trim()) candidates.push(p.trim());
		}
	}
	candidates.push(
		join(homedir(), ".bun/install/global/node_modules"),
		"/root/.bun/install/global/node_modules",
		"/usr/local/lib/node_modules",
	);
	for (const base of candidates) {
		const entry = join(base, pkg, "dist/index.js");
		if (existsSync(entry)) {
			return entry;
		}
	}
	return pkg;
}

function writeLine(payload: Record<string, unknown>): void {
	process.stdout.write(JSON.stringify(payload) + "\n");
}

function parseArgsObject(raw: unknown): Record<string, unknown> {
	if (raw && typeof raw === "object" && !Array.isArray(raw)) {
		return raw as Record<string, unknown>;
	}
	if (typeof raw === "string") {
		const trimmed = raw.trim();
		if (!trimmed) return {};
		try {
			const parsed = JSON.parse(trimmed);
			if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
				return parsed as Record<string, unknown>;
			}
		} catch {
			return {};
		}
	}
	return {};
}

function convertTools(incoming?: IncomingTool[]): Array<Record<string, unknown>> | undefined {
	if (!incoming || incoming.length === 0) return undefined;
	const out: Array<Record<string, unknown>> = [];
	for (const t of incoming) {
		const name = (t.function?.name ?? t.name ?? "").trim();
		if (!name) continue;
		const description = t.function?.description ?? t.description ?? "";
		const rawParams = t.function?.parameters ?? t.parameters;
		const parameters =
			rawParams && typeof rawParams === "object"
				? rawParams
				: { type: "object", properties: {} };
		out.push({ name, description, parameters });
	}
	return out.length > 0 ? out : undefined;
}

function resolveUploadPath(id: string): string | null {
	const safe = basename(id);
	if (!safe || safe.includes("..")) return null;
	const candidates = [
		process.env.FLOCKR_UPLOAD_DIR?.trim(),
		"/app/data/uploads",
		join(process.cwd(), "data", "uploads"),
	].filter(Boolean) as string[];
	for (const dir of candidates) {
		const full = join(dir, safe);
		if (existsSync(full)) return full;
	}
	return null;
}

function imageMimeFromPath(filePath: string): string | null {
	switch (extname(filePath).toLowerCase()) {
		case ".png":
			return "image/png";
		case ".jpg":
		case ".jpeg":
			return "image/jpeg";
		case ".webp":
			return "image/webp";
		case ".gif":
			return "image/gif";
		default:
			return null;
	}
}

const maxInlineImageBytes = 25 << 20;

function buildUserContent(raw: string): string | Array<Record<string, unknown>> {
	const re = /!\[[^\]]*\]\(\/api\/v1\/uploads\/([^)\s]+)\)/g;
	const images: Array<Record<string, unknown>> = [];
	const remaining = raw.replace(re, (ref: string, id: string) => {
		const full = resolveUploadPath(id);
		if (!full) return ref;
		const mimeType = imageMimeFromPath(full);
		if (!mimeType) return ref;
		try {
			if (statSync(full).size > maxInlineImageBytes) return ref;
			const data = readFileSync(full).toString("base64");
			images.push({ type: "image", data, mimeType });
			return "";
		} catch {
			return ref;
		}
	});
	if (images.length === 0) return raw;
	const text = remaining.replace(/\(Uploaded image path: `[^`]+`\)/g, "").trim();
	const parts: Array<Record<string, unknown>> = [];
	if (text) parts.push({ type: "text", text });
	else parts.push({ type: "text", text: "Please inspect the attached image(s)." });
	parts.push(...images);
	return parts;
}

function convertContext(
	req: InferRequest,
	modelObj: { api: string; provider: string; id: string },
): { systemPrompt?: string; messages: Array<Record<string, unknown>>; tools?: Array<Record<string, unknown>> } {
	const sysParts: string[] = [];
	if (req.systemPrompt && req.systemPrompt.trim()) {
		sysParts.push(req.systemPrompt.trim());
	}

	const messages: Array<Record<string, unknown>> = [];
	const toolNameById = new Map<string, string>();
	const now = Date.now();

	for (const m of req.messages ?? []) {
		if (m.role === "system") {
			if (m.content && m.content.trim()) {
				sysParts.push(m.content.trim());
			}
			continue;
		}
		if (m.role === "user") {
			messages.push({
				role: "user",
				content: buildUserContent(m.content ?? ""),
				timestamp: now,
			});
			continue;
		}
		if (m.role === "assistant") {
			const content: Array<Record<string, unknown>> = [];
			if (m.content && m.content.length > 0) {
				content.push({ type: "text", text: m.content });
			}
			let hasToolCalls = false;
			if (Array.isArray(m.tool_calls)) {
				for (let i = 0; i < m.tool_calls.length; i++) {
					const tc = m.tool_calls[i];
					const name = (tc.function?.name ?? "").trim();
					if (!name) continue;
					const id = (tc.id ?? "").trim() || `tc-${i + 1}`;
					toolNameById.set(id, name);
					hasToolCalls = true;
					content.push({
						type: "toolCall",
						id,
						name,
						arguments: parseArgsObject(tc.function?.arguments),
					});
				}
			}
			if (content.length > 0) {
				messages.push({
					role: "assistant",
					content,
					api: modelObj.api,
					provider: modelObj.provider,
					model: modelObj.id,
					usage: {
						input: 0,
						output: 0,
						cacheRead: 0,
						cacheWrite: 0,
						totalTokens: 0,
						cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
					},
					stopReason: hasToolCalls ? "toolUse" : "stop",
					timestamp: now,
				});
			}
			continue;
		}
		if (m.role === "tool") {
			const callId = (m.tool_call_id ?? "").trim();
			const toolName = (m.name ?? "").trim() || toolNameById.get(callId) || "tool";
			messages.push({
				role: "toolResult",
				toolCallId: callId,
				toolName,
				content: [{ type: "text", text: m.content ?? "" }],
				isError: false,
				timestamp: now,
			});
		}
	}

	if (messages.length === 0) {
		messages.push({
			role: "user",
			content: "Hello",
			timestamp: now,
		});
	}

	const systemPrompt = sysParts.length > 0 ? sysParts.join("\n\n") : undefined;
	const tools = convertTools(req.tools);
	return { systemPrompt, messages, tools };
}

function resolveModel(runtime: any, spec: string): any {
	const trimmed = spec.trim() || "google-ai-ultra/gemini-4-neon";
	const slash = trimmed.indexOf("/");
	if (slash > 0) {
		const providerId = trimmed.slice(0, slash);
		const modelId = trimmed.slice(slash + 1);
		return runtime.getModel(providerId, modelId);
	}
	const models = runtime.getModels();
	return models.find((m: any) => m.id === trimmed);
}

async function main(): Promise<void> {
	const bridgeDir = process.env.FLOCKR_CLAUDE_BRIDGE_DIR?.trim();
	const piCodingAgentMod = await import(
		bridgeDir
			? join(bridgeDir, "node_modules/@earendil-works/pi-coding-agent/dist/index.js")
			: resolveGlobalModule("@earendil-works/pi-coding-agent")
	);
	const { ModelRuntime } = piCodingAgentMod;

	const runtime = await ModelRuntime.create({
		allowModelNetwork: false,
		refreshOnCreate: false,
	});

	const sessionId = randomUUID();
	const shutdownHandlers: Array<(event: unknown, ctx: unknown) => unknown> = [];
	if (bridgeDir) {
		const bridge = await import(join(bridgeDir, "node_modules/pi-claude-bridge/src/index.ts"));
		await bridge.default({
			registerProvider: (name: string, config: unknown) => runtime.registerProvider(name, config),
			on: (event: string, handler: (event: unknown, ctx: unknown) => unknown) => {
				if (event === "session_shutdown") shutdownHandlers.push(handler);
			},
			getAllTools: () => [],
		});
	}

	let shuttingDown = false;
	const shutdown = async () => {
		if (shuttingDown) return;
		shuttingDown = true;
		try {
			for (const handler of shutdownHandlers) {
				await handler({}, { sessionManager: { getSessionId: () => sessionId } });
			}
			await runtime.settleCredentialWrites();
		} catch {
		}
		process.exit(0);
	};

	process.on("SIGTERM", () => {
		void shutdown();
	});
	process.on("SIGINT", () => {
		void shutdown();
	});

	const rl = createInterface({
		input: process.stdin,
		crlfDelay: Infinity,
	});

	for await (const rawLine of rl) {
		const line = rawLine.trim();
		if (!line) continue;

		let req: InferRequest;
		try {
			req = JSON.parse(line) as InferRequest;
		} catch (err) {
			writeLine({
				id: "",
				type: "error",
				error: err instanceof Error ? err.message : "invalid request json",
			});
			continue;
		}

		const id = req.id ?? "";
		const modelSpec = (req.model ?? "").trim() || "google-ai-ultra/gemini-4-neon";
		const modelObj = resolveModel(runtime, modelSpec);
		if (!modelObj) {
			writeLine({
				id,
				type: "error",
				error: `model not found: ${modelSpec}`,
			});
			continue;
		}

		const startedAt = performance.now();
		try {
			const context = convertContext(req, modelObj);
			const streamOptions: Record<string, unknown> = { sessionId };
			if (modelObj.reasoning) {
				streamOptions.reasoning = "medium";
			}

			const stream = runtime.streamSimple(modelObj, context, streamOptions);
			let textOutput = "";
			const toolCalls: Array<{
				id: string;
				type: "function";
				function: { name: string; arguments: string };
			}> = [];
			let finalMessage: any = null;
			let finalReason: string | null = null;
			let finalError = "";

			for await (const event of stream) {
				if (event.type === "text_delta" && event.delta) {
					textOutput += event.delta;
					writeLine({
						id,
						type: "text_delta",
						delta: event.delta,
					});
				} else if (event.type === "toolcall_end" && event.toolCall) {
					toolCalls.push({
						id: event.toolCall.id,
						type: "function",
						function: {
							name: event.toolCall.name,
							arguments: JSON.stringify(event.toolCall.arguments ?? {}),
						},
					});
				} else if (event.type === "done") {
					finalReason = event.reason;
					finalMessage = event.message;
				} else if (event.type === "error") {
					finalReason = event.reason;
					finalMessage = event.error;
					finalError = event.error?.errorMessage || `stream ended with reason ${event.reason}`;
				}
			}

			if (finalError || finalReason === "error" || finalReason === "aborted") {
				writeLine({
					id,
					type: "error",
					error: finalError || `stop reason: ${finalReason}`,
				});
				continue;
			}

			if (Array.isArray(finalMessage?.content)) {
				if (toolCalls.length === 0) {
					for (const block of finalMessage.content) {
						if (block.type === "toolCall") {
							toolCalls.push({
								id: block.id,
								type: "function",
								function: {
									name: block.name,
									arguments: JSON.stringify(block.arguments ?? {}),
								},
							});
						}
					}
				}
				if (!textOutput) {
					const texts: string[] = [];
					for (const block of finalMessage.content) {
						if (block.type === "text" && block.text) {
							texts.push(block.text);
						}
					}
					textOutput = texts.join("\n");
				}
			}

			const usage = finalMessage?.usage;
			const inputTokens = Number(usage?.input ?? 0);
			const outputTokens = Number(usage?.output ?? 0);
			const totalTokens = Number(usage?.totalTokens ?? inputTokens + outputTokens);
			const durationMs = Math.round(
				typeof finalMessage?.durationMs === "number"
					? finalMessage.durationMs
					: performance.now() - startedAt,
			);

			writeLine({
				id,
				type: "done",
				content: textOutput.trim(),
				tool_calls: toolCalls,
				input_tokens: inputTokens,
				output_tokens: outputTokens,
				total_tokens: totalTokens,
				duration_ms: durationMs,
			});
		} catch (err) {
			writeLine({
				id,
				type: "error",
				error: err instanceof Error ? err.message : String(err),
			});
		}
	}

	await shutdown();
}

void main().catch((err) => {
	process.stderr.write((err instanceof Error ? err.message : String(err)) + "\n");
	process.exit(1);
});
