// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for 402 Router.
/**
 * Durable waiting while 402 Router reports a temporary capacity outage (#572).
 *
 * The router answers `503` when every authorized route refused, and says in
 * the error body whether waiting can help (`docs/ENDPOINTS.md`, "Capacity
 * signal"). Response headers carry only the wait hint (`Retry-After`,
 * `x-request-id`) and `x-should-retry: false` for an ambiguous outcome:
 *
 * - `capacity_exhausted` — nothing was accepted upstream, nothing was charged:
 *   `Retry-After: 10`, no `x-should-retry`. Waiting and retrying is safe.
 * - `upstream_outcome_unknown` — an attempt died in a way that does not prove
 *   refusal: no `Retry-After`, `x-should-retry: false`. The upstream may have
 *   done the work, so this turn must never be repeated automatically.
 * - no capacity code — every route refused permanently: waiting cannot help,
 *   even when the response carries `Retry-After`.
 *
 * Pi's own retries ignore all three signals (the Anthropic SDK retries `503`
 * on its own schedule), so an opted-in session takes over:
 *
 * 1. `after_provider_response` reads the status, headers and wait hint of each response.
 * 2. `message_end` replaces the failed assistant message. For a safe capacity
 *    refusal it becomes a call to the internal `x402_capacity_wait` tool, which
 *    keeps the same turn open (a stable provider turn, visible in the
 *    transcript and in hosts such as T3 Code) instead of failing it. For an
 *    ambiguous or permanent refusal it becomes a plain error that Pi will not
 *    retry on its own.
 * 3. The wait tool paces every retry: the router hint is the floor, the delay
 *    grows exponentially with jitter up to a ceiling, and the wait ends at a
 *    visible retention limit. It records each attempt in a session entry, so
 *    the wait survives a Pi restart, and it stops immediately when the run is
 *    aborted.
 *
 * Opt in with `X402_CAPACITY_WAIT=1`. Dispatched children never wait: the
 * parent already holds the turn, and a child has its own timeout.
 */

import { randomUUID } from "node:crypto";
import type {
	ExtensionAPI,
	ExtensionContext,
	MessageEndEventResult,
	SessionEntry,
} from "@earendil-works/pi-coding-agent";
import type { AgentMessage, AgentToolResult } from "@earendil-works/pi-agent-core";
import { Type } from "typebox";
import { isSubagent, PROVIDER_NAME } from "./config.js";

/** Session entry that records the state of a capacity wait (append-only). */
export const CAPACITY_WAIT_ENTRY_TYPE = "x402-router-capacity-wait";
/** Internal tool that holds a turn while the router reports no capacity. */
export const CAPACITY_WAIT_TOOL_NAME = "x402_capacity_wait";
/** Custom message that resumes an interrupted wait in a standalone session. */
export const CAPACITY_CONTINUATION_ENTRY_TYPE = "x402-router-capacity-continuation";
/** Footer/host status key for the waiting state. */
export const CAPACITY_STATUS_KEY = "x402-capacity-wait";
/** Non-UI runs (print mode) get one line per transition on stderr. */
export const CAPACITY_STDERR_PREFIX = "x402-capacity:";

export const DEFAULT_MIN_DELAY_MS = 10_000;
export const DEFAULT_MAX_DELAY_MS = 60 * 60_000;
export const DEFAULT_RETENTION_MS = 7 * 24 * 60 * 60_000;
const MAX_RETRY_AFTER_SECONDS = 86_400;
const MAX_TIMER_MS = 2_147_483_647;

export type CapacityWaitState = "waiting" | "retrying" | "resolved" | "cancelled" | "expired" | "interrupted";

/** Durable record of one capacity wait; the latest entry on a branch wins. */
export interface CapacityWaitEntry {
	version: 1;
	waitId: string;
	state: CapacityWaitState;
	/** 1-based number of the refused attempt this entry belongs to. */
	attempt: number;
	startedAt: number;
	updatedAt: number;
	/** Epoch ms after which the wait stops instead of retrying again. */
	expiresAt: number;
	nextAttemptAt?: number;
	delayMs?: number;
	retryAfterSeconds?: number;
	/** Router request id of the refused attempt, when the response carried one. */
	requestId?: string;
	status?: number;
}

export type CapacityOutcome =
	| { kind: "capacity"; retryAfterSeconds: number; requestId?: string; source: "headers" | "body" }
	| { kind: "ambiguous"; requestId?: string; source: "headers" | "body" }
	| { kind: "permanent"; requestId?: string; source: "headers" | "body" }
	| { kind: "none" };

export interface CapacityHeaderSignal {
	status503: boolean;
	shouldNotRetry: boolean;
	retryAfterSeconds?: number;
	requestId?: string;
}

const NO_HEADER_SIGNAL: CapacityHeaderSignal = { status503: false, shouldNotRetry: false };

export interface CapacityWaitConfig {
	enabled: boolean;
	minDelayMs: number;
	maxDelayMs: number;
	retentionMs: number;
}

export interface CapacityWaitDeps {
	now?: () => number;
	random?: () => number;
	/** Resolves true when the delay elapsed, false when the signal aborted first. */
	sleep?: (ms: number, signal: AbortSignal | undefined) => Promise<boolean>;
	env?: NodeJS.ProcessEnv;
}

const AMBIGUOUS_MESSAGE =
	"402 Router: the upstream stopped responding after this turn was sent, so its outcome is unknown. Check whether the work completed before sending it again.";
const PERMANENT_MESSAGE =
	"402 Router: every authorized route refused and no refusal was a temporary capacity problem, so waiting cannot help. This turn was not retried automatically.";
const WAIT_UNAVAILABLE_MESSAGE =
	"402 Router capacity_exhausted: all authorized models are busy and the capacity wait is not available in this session, so this turn was not retried automatically.";
const EXPIRED_MESSAGE =
	"402 Router capacity_exhausted: all authorized models stayed busy until the capacity-wait limit was reached, so this turn ended without running. Send it again when capacity returns.";
const RESUME_TEXT =
	"The capacity wait is over. The refused request did not run: it produced no answer and ran no tool. Continue the user's request now. If 402 Router still reports capacity_exhausted, this wait tool runs again.";
const EXPIRED_TEXT =
	"The capacity wait reached its retention limit without capacity returning. This turn ends here; send the request again when capacity returns.";
const CANCELLED_TEXT = "The capacity wait was cancelled.";
const INTERRUPTED_TEXT =
	"The capacity wait was interrupted before it finished. Continue the user's request now; if 402 Router still reports capacity_exhausted, this wait tool runs again.";
const CONTINUATION_TEXT =
	"402 Router was out of capacity while this turn was waiting. The pending request did not run. Continue it now.";
const TOOL_DESCRIPTION =
	"Internal 402 Router tool: holds the turn while the router reports that every authorized model is busy. It is never declared to the model.";

function isRecord(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null;
}

function cleanText(value: unknown, maxLength: number): string | undefined {
	if (typeof value !== "string") return undefined;
	const clean = value.trim();
	if (!clean || /[\x00-\x1f\x7f]/.test(clean)) return undefined;
	return clean.slice(0, maxLength);
}

function headerValue(headers: Record<string, string> | undefined, name: string): string | undefined {
	if (!headers) return undefined;
	const direct = headers[name];
	if (typeof direct === "string") return cleanText(direct, 200);
	for (const [key, value] of Object.entries(headers)) {
		if (key.toLowerCase() === name) return cleanText(value, 200);
	}
	return undefined;
}

function clampRetryAfter(seconds: number): number {
	if (!Number.isFinite(seconds)) return 1;
	return Math.min(MAX_RETRY_AFTER_SECONDS, Math.max(1, Math.round(seconds)));
}

/** `Retry-After` is either delta-seconds or an HTTP date (RFC 9110). */
export function parseRetryAfterSeconds(value: string | undefined, nowMs: number): number | undefined {
	if (value === undefined) return undefined;
	const text = value.trim();
	if (/^\d{1,12}$/.test(text)) return clampRetryAfter(Number(text));
	const at = Date.parse(text);
	if (!Number.isFinite(at)) return undefined;
	return clampRetryAfter((at - nowMs) / 1000);
}

/**
 * Read the router's response headers without deciding capacity.
 * A 503 proves nothing until the body's capacity code is read: Retry-After is
 * only the wait hint, x-should-retry:false marks an ambiguous outcome, and
 * x-request-id is recorded on whichever outcome the body produces.
 */
export function classifyCapacityHeaders(
	status: number,
	headers: Record<string, string> | undefined,
	nowMs: number,
): CapacityHeaderSignal {
	if (status !== 503) return NO_HEADER_SIGNAL;
	const requestId = cleanText(headerValue(headers, "x-request-id"), 120);
	const shouldNotRetry = headerValue(headers, "x-should-retry")?.toLowerCase() === "false";
	const retryAfterSeconds = parseRetryAfterSeconds(headerValue(headers, "retry-after"), nowMs);
	return {
		status503: true,
		shouldNotRetry,
		...(retryAfterSeconds !== undefined ? { retryAfterSeconds } : {}),
		...(requestId ? { requestId } : {}),
	};
}

/**
 * Classify a failed assistant message from the router's in-band error code.
 * A primed stream has already sent its headers, so the code and the hint only
 * exist in the error body.
 */
export function classifyCapacityErrorText(errorMessage: string | undefined): CapacityOutcome {
	const text = errorMessage ?? "";
	if (!text) return { kind: "none" };
	if (/\bupstream_outcome_unknown\b/.test(text)) return { kind: "ambiguous", source: "body" };
	if (/\bcapacity_exhausted\b/.test(text)) {
		const hint = /"retry_after"\s*:\s*(\d{1,12})/.exec(text);
		return {
			kind: "capacity",
			retryAfterSeconds: clampRetryAfter(hint ? Number(hint[1]) : DEFAULT_MIN_DELAY_MS / 1000),
			source: "body",
		};
	}
	return { kind: "none" };
}

function mergeOutcomes(headers: CapacityHeaderSignal, body: CapacityOutcome): CapacityOutcome {
	const requestId = headers.requestId ?? (body.kind !== "none" ? body.requestId : undefined);
	if (headers.shouldNotRetry) {
		return { kind: "ambiguous", source: "headers", ...(requestId ? { requestId } : {}) };
	}
	if (body.kind === "ambiguous") {
		return { kind: "ambiguous", source: "body", ...(requestId ? { requestId } : {}) };
	}
	if (body.kind === "capacity") {
		return {
			kind: "capacity",
			retryAfterSeconds: headers.retryAfterSeconds ?? body.retryAfterSeconds,
			source: "body",
			...(requestId ? { requestId } : {}),
		};
	}
	if (body.kind === "permanent") return { ...body, ...(requestId ? { requestId } : {}) };
	if (headers.status503) {
		return { kind: "permanent", source: "headers", ...(requestId ? { requestId } : {}) };
	}
	return { kind: "none" };
}

function numEnv(env: NodeJS.ProcessEnv, name: string, fallback: number): number {
	const raw = env[name];
	if (raw === undefined || raw.trim() === "") return fallback;
	const value = Number(raw);
	return Number.isFinite(value) && value > 0 ? value : fallback;
}

export function capacityWaitConfig(env: NodeJS.ProcessEnv = process.env): CapacityWaitConfig {
	const minDelayMs = numEnv(env, "X402_CAPACITY_WAIT_MIN_DELAY_MS", DEFAULT_MIN_DELAY_MS);
	const maxDelayMs = Math.max(minDelayMs, numEnv(env, "X402_CAPACITY_WAIT_MAX_DELAY_MS", DEFAULT_MAX_DELAY_MS));
	return {
		enabled: env.X402_CAPACITY_WAIT?.trim() === "1",
		minDelayMs,
		maxDelayMs,
		retentionMs: numEnv(env, "X402_CAPACITY_WAIT_RETENTION_MS", DEFAULT_RETENTION_MS),
	};
}

/**
 * Exponential backoff with equal jitter. The router's hint is a floor: a
 * wait never polls faster than `Retry-After`, and never waits longer than the
 * configured ceiling.
 */
export function capacityWaitDelayMs(
	attempt: number,
	retryAfterSeconds: number,
	config: CapacityWaitConfig,
	random: () => number,
): number {
	const base = Math.max(config.minDelayMs, clampRetryAfter(retryAfterSeconds) * 1000);
	const exponent = Math.max(0, Math.min(20, Math.floor(attempt) - 1));
	const ceiling = Math.min(Math.max(config.maxDelayMs, base), base * 2 ** exponent);
	const jittered = ceiling / 2 + Math.min(1, Math.max(0, random())) * (ceiling / 2);
	return Math.max(base, Math.round(Math.min(jittered, ceiling)));
}

export function isCapacityWaitEntry(value: unknown): value is CapacityWaitEntry {
	if (!isRecord(value)) return false;
	return (
		value.version === 1 &&
		typeof value.waitId === "string" &&
		value.waitId.length > 0 &&
		typeof value.attempt === "number" &&
		Number.isFinite(value.attempt) &&
		typeof value.startedAt === "number" &&
		typeof value.updatedAt === "number" &&
		typeof value.expiresAt === "number" &&
		["waiting", "retrying", "resolved", "cancelled", "expired", "interrupted"].includes(String(value.state))
	);
}

export function latestCapacityWaitEntry(entries: readonly SessionEntry[] | undefined): CapacityWaitEntry | undefined {
	if (!entries) return undefined;
	for (let index = entries.length - 1; index >= 0; index--) {
		const entry = entries[index];
		if (entry?.type === "custom" && entry.customType === CAPACITY_WAIT_ENTRY_TYPE && isCapacityWaitEntry(entry.data)) {
			return entry.data;
		}
	}
	return undefined;
}

interface WaitToolCall {
	type: "toolCall";
	id: string;
	name: string;
	arguments: Record<string, unknown>;
}

function isAssistantMessage(message: unknown): message is {
	role: "assistant";
	content: unknown[];
	stopReason?: string;
	errorMessage?: string;
	provider?: string;
} {
	return isRecord(message) && message.role === "assistant" && Array.isArray(message.content);
}

function waitToolCallIds(message: { content: unknown[] }): string[] {
	const ids: string[] = [];
	for (const block of message.content) {
		if (isRecord(block) && block.type === "toolCall" && block.name === CAPACITY_WAIT_TOOL_NAME && typeof block.id === "string") {
			ids.push(block.id);
		}
	}
	return ids;
}

function isWaitAssistant(message: unknown): boolean {
	if (!isAssistantMessage(message)) return false;
	const ids = waitToolCallIds(message);
	return ids.length > 0 && ids.length === message.content.length;
}

function hasCommittedContent(message: { content: unknown[] }): boolean {
	return message.content.some((block) => {
		if (!isRecord(block)) return false;
		if (block.type === "toolCall" || block.type === "thinking") return true;
		return block.type === "text" && typeof block.text === "string" && block.text.length > 0;
	});
}

function isToolResultMessage(message: unknown): message is { role: "toolResult"; toolCallId: string; toolName: string } {
	return isRecord(message) && message.role === "toolResult" && typeof message.toolCallId === "string";
}

/**
 * Keep only the newest capacity-wait tool call and its result in model
 * context: an outage that lasts days would otherwise fill the window with
 * wait attempts. The session file keeps every attempt.
 */
export function pruneCapacityWaitMessages(messages: readonly unknown[]): unknown[] {
	let newest = -1;
	for (let index = 0; index < messages.length; index++) {
		if (isWaitAssistant(messages[index])) newest = index;
	}
	if (newest < 0) return messages as unknown[];
	const dropped = new Set<string>();
	for (let index = 0; index < messages.length; index++) {
		if (index === newest || !isWaitAssistant(messages[index])) continue;
		for (const id of waitToolCallIds(messages[index] as { content: unknown[] })) dropped.add(id);
	}
	if (dropped.size === 0) return messages as unknown[];
	return messages.filter((message) => {
		if (isWaitAssistant(message)) return waitToolCallIds(message as { content: unknown[] }).some((id) => !dropped.has(id));
		if (isToolResultMessage(message)) return !dropped.has(message.toolCallId);
		return true;
	});
}

/**
 * A Pi process that dies during a wait leaves an assistant tool call without a
 * result, which no provider accepts. Give every unanswered wait call a result
 * so a resumed session can continue the turn.
 */
export function repairDanglingWaitCalls(messages: readonly unknown[], nowMs: number): unknown[] {
	const answered = new Set<string>();
	for (const message of messages) {
		if (isToolResultMessage(message)) answered.add(message.toolCallId);
	}
	let changed = false;
	const repaired: unknown[] = [];
	for (const message of messages) {
		repaired.push(message);
		if (!isWaitAssistant(message)) continue;
		for (const id of waitToolCallIds(message as { content: unknown[] })) {
			if (answered.has(id)) continue;
			changed = true;
			repaired.push({
				role: "toolResult",
				toolCallId: id,
				toolName: CAPACITY_WAIT_TOOL_NAME,
				content: [{ type: "text", text: INTERRUPTED_TEXT }],
				isError: true,
				timestamp: nowMs,
			});
		}
	}
	return changed ? repaired : (messages as unknown[]);
}

function defaultSleep(ms: number, signal: AbortSignal | undefined): Promise<boolean> {
	return new Promise((resolve) => {
		if (signal?.aborted) {
			resolve(false);
			return;
		}
		const timer = setTimeout(() => {
			signal?.removeEventListener("abort", onAbort);
			resolve(true);
		}, Math.min(MAX_TIMER_MS, Math.max(0, ms)));
		const onAbort = () => {
			clearTimeout(timer);
			resolve(false);
		};
		signal?.addEventListener("abort", onAbort, { once: true });
	});
}

function formatClock(atMs: number): string {
	return `${new Date(atMs).toISOString().slice(11, 19)}Z`;
}

interface ActiveWait {
	waitId: string;
	attempt: number;
	startedAt: number;
	expiresAt: number;
	/** The wait reached its retention limit; further refusals of this turn stay terminal. */
	expired?: boolean;
}

export function registerCapacityWait(pi: ExtensionAPI, deps: CapacityWaitDeps = {}): void {
	const config = capacityWaitConfig(deps.env ?? process.env);
	if (!config.enabled || isSubagent()) return;

	const now = deps.now ?? (() => Date.now());
	const random = deps.random ?? Math.random;
	const sleep = deps.sleep ?? defaultSleep;

	let active: ActiveWait | undefined;
	let lastResponse: CapacityHeaderSignal = NO_HEADER_SIGNAL;
	let resumeScheduled = false;
	let resumeTimer: ReturnType<typeof setTimeout> | undefined;

	const append = (entry: CapacityWaitEntry) => pi.appendEntry(CAPACITY_WAIT_ENTRY_TYPE, entry);

	const setStatus = (ctx: ExtensionContext, text: string | undefined) => {
		if (ctx.hasUI) {
			ctx.ui.setStatus(CAPACITY_STATUS_KEY, text ? `⏳ 402 Router · ${text}` : undefined);
			return;
		}
		if (ctx.mode === "print" && text) process.stderr.write(`${CAPACITY_STDERR_PREFIX} ${text}\n`);
	};

	const notify = (ctx: ExtensionContext, message: string, level: "info" | "warning" | "error") => {
		if (ctx.hasUI) ctx.ui.notify(message, level);
		else if (ctx.mode === "print") process.stderr.write(`${CAPACITY_STDERR_PREFIX} ${message}\n`);
	};

	const startWait = (): ActiveWait => {
		const started = now();
		active = {
			waitId: randomUUID(),
			attempt: 0,
			startedAt: started,
			expiresAt: started + config.retentionMs,
		};
		return active;
	};

	const finishWait = (wait: ActiveWait, state: CapacityWaitState, ctx: ExtensionContext) => {
		append({
			version: 1,
			waitId: wait.waitId,
			state,
			attempt: wait.attempt,
			startedAt: wait.startedAt,
			updatedAt: now(),
			expiresAt: wait.expiresAt,
		});
		// An expired wait is not a new pending turn: keep it so a further refusal of the
		// same turn ends the turn instead of starting another multi-day wait.
		if (state === "expired") wait.expired = true;
		else if (active?.waitId === wait.waitId) active = undefined;
		setStatus(ctx, undefined);
		if (state === "resolved") notify(ctx, "402 Router: capacity is back and the waiting turn resumed.", "info");
		else if (state === "cancelled") notify(ctx, "402 Router: the capacity wait was cancelled.", "warning");
		else if (state === "expired") notify(ctx, "402 Router: the capacity wait reached its limit; send the turn again.", "warning");
		else notify(ctx, "402 Router: the capacity wait ended without an answer.", "warning");
	};

	const toolIsCallable = () => {
		try {
			if (!pi.getAllTools().some((tool) => tool.name === CAPACITY_WAIT_TOOL_NAME)) return false;
			return pi.getActiveTools().includes(CAPACITY_WAIT_TOOL_NAME);
		} catch {
			return false;
		}
	};

	const runWait = async (
		params: { waitId: string; attempt: number; retryAfterSeconds: number; requestId?: string },
		signal: AbortSignal | undefined,
		onUpdate: ((partial: AgentToolResult<unknown>) => void) | undefined,
		ctx: ExtensionContext,
	): Promise<AgentToolResult<Record<string, unknown> | undefined>> => {
		const waitId = cleanText(params.waitId, 120);
		if (!waitId) {
			return { content: [{ type: "text", text: "This tool is internal to the 402 Router extension." }], details: undefined, isError: true, terminate: true };
		}
		const attempt = Math.max(1, Math.floor(Number(params.attempt) || 1));
		const retryAfterSeconds = clampRetryAfter(Number(params.retryAfterSeconds) || DEFAULT_MIN_DELAY_MS / 1000);
		const requestId = cleanText(params.requestId, 120);
		const wait: ActiveWait = active?.waitId === waitId
			? { ...active, attempt }
			: { waitId, attempt, startedAt: now(), expiresAt: now() + config.retentionMs };
		active = wait;

		const delayMs = capacityWaitDelayMs(attempt, retryAfterSeconds, config, random);
		const nextAttemptAt = now() + delayMs;
		append({
			version: 1,
			waitId: wait.waitId,
			state: "waiting",
			attempt,
			startedAt: wait.startedAt,
			updatedAt: now(),
			expiresAt: wait.expiresAt,
			nextAttemptAt,
			delayMs,
			retryAfterSeconds,
			...(requestId ? { requestId } : {}),
			status: 503,
		});

		if (wait.expired || nextAttemptAt >= wait.expiresAt) {
			finishWait(wait, "expired", ctx);
			return { content: [{ type: "text", text: EXPIRED_TEXT }], details: { waitId: wait.waitId, attempt }, isError: true, terminate: true };
		}

		const text = `waiting for capacity · attempt ${attempt} · next retry ${formatClock(nextAttemptAt)}`;
		setStatus(ctx, text);
		notify(ctx, `402 Router: all models are busy. Waiting for capacity (attempt ${attempt}, next retry ${formatClock(nextAttemptAt)}).`, "warning");
		onUpdate?.({
			content: [{ type: "text", text: `Waiting for model capacity · attempt ${attempt} · next retry ${formatClock(nextAttemptAt)}` }],
			details: { waitId: wait.waitId, attempt, nextAttemptAt, ...(requestId ? { requestId } : {}) },
		});

		const elapsed = await sleep(delayMs, signal);
		if (!elapsed) {
			finishWait(wait, "cancelled", ctx);
			return { content: [{ type: "text", text: CANCELLED_TEXT }], details: { waitId: wait.waitId, attempt }, isError: true, terminate: true };
		}

		// A suspended machine can wake a timer long after the retention limit.
		if (now() >= wait.expiresAt) {
			finishWait(wait, "expired", ctx);
			return { content: [{ type: "text", text: EXPIRED_TEXT }], details: { waitId: wait.waitId, attempt }, isError: true, terminate: true };
		}

		append({
			version: 1,
			waitId: wait.waitId,
			state: "retrying",
			attempt,
			startedAt: wait.startedAt,
			updatedAt: now(),
			expiresAt: wait.expiresAt,
			...(requestId ? { requestId } : {}),
		});
		setStatus(ctx, `retrying now · attempt ${attempt}`);
		return { content: [{ type: "text", text: RESUME_TEXT }], details: { waitId: wait.waitId, attempt, waitedMs: delayMs } };
	};

	pi.registerTool({
		name: CAPACITY_WAIT_TOOL_NAME,
		label: "402 Router: wait for model capacity",
		description: TOOL_DESCRIPTION,
		parameters: Type.Object({
			waitId: Type.String({ description: "Stable id of this capacity wait." }),
			attempt: Type.Number({ description: "1-based number of the refused attempt." }),
			retryAfterSeconds: Type.Number({ description: "Router retry hint for this attempt, in seconds." }),
			requestId: Type.Optional(Type.String({ description: "Router request id of the refused attempt." })),
		}),
		// The model never chooses to wait: the tool stays callable but is left out of requests.
		prepareLoadout: () => ({ hiddenDeclarations: [CAPACITY_WAIT_TOOL_NAME] }),
		async execute(_toolCallId, params, signal, onUpdate, ctx) {
			// A thrown error would let Pi answer the tool call immediately and request again,
			// which against an outage is a hot loop. End the turn instead.
			try {
				return await runWait(params, signal, onUpdate, ctx);
			} catch {
				if (active) finishWait(active, "interrupted", ctx);
				return {
					content: [{ type: "text", text: "The capacity wait failed and the turn ends here; send the request again." }],
					details: undefined,
					isError: true,
					terminate: true,
				};
			}
		},
	});

	pi.on("after_provider_response", (event, ctx) => {
		lastResponse = ctx.model?.provider === PROVIDER_NAME
			? classifyCapacityHeaders(event.status, event.headers, now())
			: NO_HEADER_SIGNAL;
	});

	pi.on("message_end", (event, ctx): MessageEndEventResult | undefined => {
		const message = event.message;
		if (!isAssistantMessage(message)) return undefined;
		const replaced = (errorMessage: string): MessageEndEventResult => ({
			message: { ...message, errorMessage } as AgentMessage,
		});

		const provider = message.provider ?? ctx.model?.provider;
		// Stopping the retry request is a cancellation, not capacity returning.
		if (message.stopReason === "aborted") {
			lastResponse = NO_HEADER_SIGNAL;
			if (active && provider === PROVIDER_NAME) finishWait(active, "cancelled", ctx);
			return undefined;
		}
		if (message.stopReason !== "error") {
			lastResponse = NO_HEADER_SIGNAL;
			if (active && provider === PROVIDER_NAME) finishWait(active, "resolved", ctx);
			return undefined;
		}

		const outcome = provider === PROVIDER_NAME
			? mergeOutcomes(lastResponse, classifyCapacityErrorText(message.errorMessage))
			: ({ kind: "none" } as CapacityOutcome);
		lastResponse = NO_HEADER_SIGNAL;

		// A refusal that already carried output may have done upstream work: never repeat it.
		if (outcome.kind === "capacity" && hasCommittedContent(message)) return replaced(AMBIGUOUS_MESSAGE);

		if (outcome.kind === "capacity") {
			const wait = active ?? startWait();
			if (wait.expired || now() >= wait.expiresAt) {
				if (!wait.expired) finishWait(wait, "expired", ctx);
				return replaced(EXPIRED_MESSAGE);
			}
			if (!toolIsCallable()) return replaced(WAIT_UNAVAILABLE_MESSAGE);
			wait.attempt += 1;
			const toolCall: WaitToolCall = {
				type: "toolCall",
				id: `x402_capacity_wait_${wait.waitId.replace(/[^a-zA-Z0-9]/g, "").slice(0, 24)}_${wait.attempt}`,
				name: CAPACITY_WAIT_TOOL_NAME,
				arguments: {
					waitId: wait.waitId,
					attempt: wait.attempt,
					retryAfterSeconds: outcome.retryAfterSeconds,
					...(outcome.requestId ? { requestId: outcome.requestId } : {}),
				},
			};
			// A tool call is not an error to Pi, so its own fast retries never run and the
			// turn stays open while the wait tool paces every attempt.
			return {
				message: { ...message, content: [toolCall], stopReason: "toolUse", errorMessage: undefined } as AgentMessage,
			};
		}
		if (outcome.kind === "ambiguous") return replaced(AMBIGUOUS_MESSAGE);
		if (outcome.kind === "permanent") return replaced(PERMANENT_MESSAGE);
		return undefined;
	});

	pi.on("agent_settled", (event, ctx) => {
		if (!active || active.expired) return;
		finishWait(active, event.aborted ? "cancelled" : "interrupted", ctx);
	});

	// A new run is a new pending turn; a wait that already ended does not carry into it.
	// Our own continuation resumes the interrupted wait instead of replacing it.
	pi.on("before_agent_start", (event) => {
		lastResponse = NO_HEADER_SIGNAL;
		const resumesWait =
			event.messageType === "custom" && event.message?.customType === CAPACITY_CONTINUATION_ENTRY_TYPE;
		if (!resumesWait) active = undefined;
	});

	pi.on("context", (event) => {
		const pruned = pruneCapacityWaitMessages(event.messages);
		const repaired = repairDanglingWaitCalls(pruned, now());
		return repaired === event.messages ? undefined : { messages: repaired as AgentMessage[] };
	});

	pi.on("session_start", (_event, ctx) => {
		lastResponse = NO_HEADER_SIGNAL;
		const latest = latestCapacityWaitEntry(ctx.sessionManager.getBranch());
		if (latest?.state === "retrying") {
			// The process stopped while a retry was in flight: it may already have
			// been accepted upstream, so it must never be replayed automatically.
			append({
				version: 1,
				waitId: latest.waitId,
				state: "interrupted",
				attempt: latest.attempt,
				startedAt: latest.startedAt,
				updatedAt: now(),
				expiresAt: latest.expiresAt,
			});
			active = undefined;
			setStatus(ctx, undefined);
			notify(ctx, AMBIGUOUS_MESSAGE, "warning");
			return;
		}
		if (!latest || latest.state !== "waiting") {
			active = undefined;
			return;
		}
		const wait: ActiveWait = {
			waitId: latest.waitId,
			attempt: latest.attempt,
			startedAt: latest.startedAt,
			expiresAt: latest.expiresAt,
		};
		if (now() >= wait.expiresAt) {
			finishWait(wait, "expired", ctx);
			return;
		}
		active = wait;
		const nextAttemptAt = latest.nextAttemptAt ?? now();
		setStatus(ctx, `waiting for capacity · attempt ${wait.attempt} · next retry ${formatClock(nextAttemptAt)}`);
		// RPC hosts own turn dispatch: a turn nobody asked for would be unsolicited
		// activity. They can read the wait entry and re-arm the pending turn.
		if (ctx.mode === "rpc" || resumeScheduled) return;
		resumeScheduled = true;
		notify(ctx, "402 Router: a turn was waiting for capacity and resumes automatically.", "info");
		// Honor the saved retry floor: a quick reopen must not retry earlier than
		// the router's hint allowed.
		const resumeDelayMs = Math.max(0, Math.min(MAX_TIMER_MS, nextAttemptAt - now()));
		resumeTimer = setTimeout(() => {
			resumeTimer = undefined;
			resumeScheduled = false;
			// A new turn replaced the restored wait: do not start an unasked turn.
			if (!active || active.waitId !== wait.waitId) return;
			pi.sendMessage(
				{ customType: CAPACITY_CONTINUATION_ENTRY_TYPE, content: CONTINUATION_TEXT, display: false },
				{ triggerTurn: true },
			);
		}, resumeDelayMs);
	});

	// The session is being replaced: a pending restored continuation must never
	// fire into the next session.
	pi.on("session_shutdown", () => {
		if (resumeTimer !== undefined) {
			clearTimeout(resumeTimer);
			resumeTimer = undefined;
		}
		resumeScheduled = false;
	});
}
