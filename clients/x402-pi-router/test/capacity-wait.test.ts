import assert from "node:assert/strict";
import test from "node:test";
import type { ExtensionAPI, ExtensionContext, SessionEntry } from "@earendil-works/pi-coding-agent";
import {
	CAPACITY_STATUS_KEY,
	CAPACITY_WAIT_ENTRY_TYPE,
	CAPACITY_WAIT_TOOL_NAME,
	capacityWaitDelayMs,
	capacityWaitConfig,
	classifyCapacityErrorText,
	classifyCapacityHeaders,
	isCapacityWaitEntry,
	latestCapacityWaitEntry,
	pruneCapacityWaitMessages,
	registerCapacityWait,
	repairDanglingWaitCalls,
	type CapacityWaitEntry,
	type CapacityWaitDeps,
} from "../src/capacity-wait.js";
import { PROVIDER_NAME } from "../src/config.js";

type Handler = (event: any, ctx: ExtensionContext) => unknown;

interface ToolCall {
	toolCallId: string;
	params: Record<string, unknown>;
	signal: AbortSignal | undefined;
	onUpdate: ((partial: { content: unknown[]; details: unknown }) => void) | undefined;
}

function harness(deps: CapacityWaitDeps = {}) {
	const handlers = new Map<string, Handler[]>();
	const appended: Array<{ customType: string; data: unknown }> = [];
	const sent: Array<{ message: Record<string, unknown>; options?: Record<string, unknown> }> = [];
	const tools = new Map<string, any>();
	const branch: SessionEntry[] = [];
	const context = contextFactory(branch);
	let activeContext = context.ctx;

	const pi = {
		on(event: string, handler: Handler) {
			handlers.set(event, [...(handlers.get(event) ?? []), handler]);
		},
		registerTool(definition: any) {
			tools.set(definition.name, definition);
		},
		appendEntry(customType: string, data: unknown) {
			appended.push({ customType, data });
			branch.push({ type: "custom", customType, data } as SessionEntry);
		},
		getAllTools() {
			return [...tools.keys()].map((name) => ({ name }));
		},
		getActiveTools() {
			return [...tools.keys()];
		},
		sendMessage(message: Record<string, unknown>, options?: Record<string, unknown>) {
			sent.push({ message, options });
		},
	} as unknown as ExtensionAPI;

	registerCapacityWait(pi, { env: { X402_CAPACITY_WAIT: "1" }, ...deps });

	return {
		appended,
		sent,
		branch,
		tools,
		context,
		get entries(): CapacityWaitEntry[] {
			return appended.filter((entry) => entry.customType === CAPACITY_WAIT_ENTRY_TYPE).map((entry) => entry.data as CapacityWaitEntry);
		},
		emit(event: string, payload: unknown, ctx: ExtensionContext = activeContext) {
			activeContext = ctx;
			let result: unknown;
			for (const handler of handlers.get(event) ?? []) result = handler(payload, ctx);
			return result;
		},
		hasHandler(event: string) {
			return (handlers.get(event) ?? []).length > 0;
		},
		runTool(params: Record<string, unknown>, signal?: AbortSignal) {
			const definition = tools.get(CAPACITY_WAIT_TOOL_NAME);
			assert.ok(definition, "the wait tool must be registered");
			const updates: Array<{ content: unknown[]; details: unknown }> = [];
			const promise = definition.execute(
				"tool-call",
				params,
				signal,
				(partial: { content: unknown[]; details: unknown }) => updates.push(partial),
				activeContext,
			) as Promise<{ content: Array<{ text?: string }>; details: unknown; isError?: boolean; terminate?: boolean }>;
			return { promise, updates };
		},
	};
}

function contextFactory(branch: SessionEntry[], options: { provider?: string; mode?: string; hasUI?: boolean } = {}) {
	const statuses: Array<string | undefined> = [];
	const notifications: string[] = [];
	const ctx = {
		hasUI: options.hasUI ?? true,
		mode: options.mode ?? "tui",
		model: { provider: options.provider ?? PROVIDER_NAME, id: "auto" },
		sessionManager: { getBranch: () => branch, getSessionId: () => "capacity-session" },
		ui: {
			setStatus(_key: string, value: string | undefined) {
				statuses.push(value);
			},
			notify(message: string) {
				notifications.push(message);
			},
		},
	} as unknown as ExtensionContext;
	return { ctx, statuses, notifications };
}

function errorMessage(status = 503) {
	return `${status} {"type":"error","error":{"type":"api_error","code":"capacity_exhausted","message":"All models are busy right now — please retry in a moment."}}`;
}

function assistantError(text = errorMessage(), provider: string = PROVIDER_NAME) {
	return { role: "assistant", content: [], stopReason: "error", errorMessage: text, provider, model: "auto", usage: {}, timestamp: 1 };
}

function assistantDone() {
	return { role: "assistant", content: [{ type: "text", text: "done" }], stopReason: "stop", provider: PROVIDER_NAME, model: "auto", usage: {}, timestamp: 2 };
}

function toolCallMessage(id: string, attempt: number) {
	return {
		role: "assistant",
		content: [{ type: "toolCall", id, name: CAPACITY_WAIT_TOOL_NAME, arguments: { attempt } }],
		stopReason: "toolUse",
	};
}

function toolResultMessage(id: string, text = "ok") {
	return { role: "toolResult", toolCallId: id, toolName: CAPACITY_WAIT_TOOL_NAME, content: [{ type: "text", text }], isError: false, timestamp: 1 };
}

test("reads only the wait hint and no-retry flag from headers", () => {
	const now = 1_000;
	assert.deepEqual(classifyCapacityHeaders(503, { "retry-after": "10", "x-request-id": "req-1" }, now), {
		status503: true,
		shouldNotRetry: false,
		retryAfterSeconds: 10,
		requestId: "req-1",
	});
	assert.deepEqual(classifyCapacityHeaders(503, { "Retry-After": "1", "X-Request-Id": "req-2" }, now), {
		status503: true,
		shouldNotRetry: false,
		retryAfterSeconds: 1,
		requestId: "req-2",
	});
	assert.deepEqual(classifyCapacityHeaders(503, { "x-should-retry": "false" }, now), {
		status503: true,
		shouldNotRetry: true,
	});
	assert.deepEqual(classifyCapacityHeaders(503, { "retry-after": "10", "x-should-retry": "false" }, now), {
		status503: true,
		shouldNotRetry: true,
		retryAfterSeconds: 10,
	});
	assert.deepEqual(classifyCapacityHeaders(503, {}, now), { status503: true, shouldNotRetry: false });
	assert.deepEqual(classifyCapacityHeaders(200, {}, now), { status503: false, shouldNotRetry: false });
	assert.deepEqual(classifyCapacityHeaders(429, { "retry-after": "5" }, now), { status503: false, shouldNotRetry: false });
	assert.deepEqual(classifyCapacityHeaders(503, { "retry-after": "not-a-date" }, now), { status503: true, shouldNotRetry: false });
});

test("reads an HTTP-date Retry-After and clamps the hint", () => {
	const now = Date.parse("2027-01-01T00:00:00Z");
	const dated = classifyCapacityHeaders(503, { "retry-after": "Fri, 01 Jan 2027 00:00:30 GMT" }, now);
	assert.equal(dated.retryAfterSeconds, 30);
	assert.equal(classifyCapacityHeaders(503, { "retry-after": "0" }, now).retryAfterSeconds, 1);
	assert.equal(classifyCapacityHeaders(503, { "retry-after": "99999999" }, now).retryAfterSeconds, 86_400);
});

test("classifies a primed stream from the in-band error code", () => {
	assert.deepEqual(classifyCapacityErrorText(errorMessage()), {
		kind: "capacity",
		retryAfterSeconds: 10,
		source: "body",
	});
	assert.deepEqual(classifyCapacityErrorText('data: {"type":"error","error":{"code":"capacity_exhausted","retry_after":25}}'), {
		kind: "capacity",
		retryAfterSeconds: 25,
		source: "body",
	});
	assert.deepEqual(classifyCapacityErrorText('{"code":"upstream_outcome_unknown"}'), { kind: "ambiguous", source: "body" });
	assert.deepEqual(classifyCapacityErrorText("connection reset"), { kind: "none" });
	assert.deepEqual(classifyCapacityErrorText(undefined), { kind: "none" });
});

test("backs off exponentially with jitter and never faster than the hint", () => {
	const config = capacityWaitConfig({ X402_CAPACITY_WAIT: "1" });
	const floor = config.minDelayMs;
	for (let attempt = 1; attempt <= 12; attempt++) {
		for (const random of [0, 0.5, 0.999999]) {
			const delay = capacityWaitDelayMs(attempt, 10, config, () => random);
			assert.ok(delay >= floor, `attempt ${attempt} polled faster than the hint: ${delay}`);
			assert.ok(delay <= config.maxDelayMs, `attempt ${attempt} exceeded the ceiling: ${delay}`);
		}
	}
	assert.equal(capacityWaitDelayMs(1, 10, config, () => 1), 10_000);
	assert.equal(capacityWaitDelayMs(3, 10, config, () => 1), 40_000);
	assert.equal(capacityWaitDelayMs(40, 10, config, () => 1), config.maxDelayMs);
	assert.equal(capacityWaitDelayMs(1, 30, config, () => 1), 30_000, "a longer server hint raises the floor");
	assert.equal(capacityWaitDelayMs(1, 5, config, () => 0), floor, "a shorter server hint cannot go below the minimum");
});

test("is opt-in and disabled for dispatched children", () => {
	assert.equal(capacityWaitConfig({}).enabled, false);
	assert.equal(capacityWaitConfig({ X402_CAPACITY_WAIT: "0" }).enabled, false);
	assert.equal(capacityWaitConfig({ X402_CAPACITY_WAIT: "1" }).enabled, true);

	const off = harness({ env: {} });
	assert.equal(off.hasHandler("message_end"), false);
	assert.equal(off.tools.size, 0);

	const previous = process.env.X402_PI_SUBAGENT;
	process.env.X402_PI_SUBAGENT = "1";
	try {
		const child = harness({ env: { X402_CAPACITY_WAIT: "1" } });
		assert.equal(child.hasHandler("message_end"), false);
		assert.equal(child.tools.size, 0);
	} finally {
		if (previous === undefined) delete process.env.X402_PI_SUBAGENT;
		else process.env.X402_PI_SUBAGENT = previous;
	}
});

test("holds a safe capacity refusal in the same turn instead of failing it", () => {
	let clock = 1_000;
	const waits: number[] = [];
	const h = harness({
		now: () => clock,
		random: () => 1,
		sleep: async (ms) => {
			waits.push(ms);
			clock += ms;
			return true;
		},
	});

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10", "x-request-id": "req-1" } });
	const rewritten = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };

	assert.equal(rewritten.message.stopReason, "toolUse");
	assert.equal(rewritten.message.errorMessage, undefined);
	assert.equal(rewritten.message.content.length, 1);
	const [call] = rewritten.message.content;
	assert.equal(call.type, "toolCall");
	assert.equal(call.name, CAPACITY_WAIT_TOOL_NAME);
	assert.equal(call.arguments.attempt, 1);
	assert.equal(call.arguments.retryAfterSeconds, 10);
	assert.equal(call.arguments.requestId, "req-1");

	const { promise, updates } = h.runTool(call.arguments);
	return promise.then((result) => {
		assert.deepEqual(waits, [10_000]);
		assert.equal(result.isError, undefined);
		assert.match(result.content[0]?.text ?? "", /did not run/);
		assert.equal(updates.length, 1);
		assert.match(h.context.statuses.at(-1) ?? "", /retrying now · attempt 1/);
		assert.ok(h.context.notifications.some((message) => message.includes("next retry")));

		const states = h.entries.map((entry) => entry.state);
		assert.deepEqual(states, ["waiting", "retrying"]);
		assert.equal(h.entries[0]?.waitId, call.arguments.waitId);
		assert.equal(h.entries[0]?.requestId, "req-1");
		assert.equal(h.entries[0]?.nextAttemptAt, 1_000 + 10_000);

		// A capacity answer after the wait ends the wait and reports the resume.
		h.emit("message_end", { type: "message_end", message: assistantDone() });
		assert.equal(h.entries.at(-1)?.state, "resolved");
		assert.equal(h.context.statuses.at(-1), undefined);
	});
});

test("uses Retry-After as the wait hint for a capacity body code", () => {
	const h = harness({ now: () => 0 });
	h.emit("after_provider_response", {
		type: "after_provider_response",
		status: 503,
		headers: { "retry-after": "25", "x-request-id": "req-hint" },
	});
	const rewritten = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	assert.equal(rewritten.message.content[0].arguments.retryAfterSeconds, 25);
	assert.equal(rewritten.message.content[0].arguments.requestId, "req-hint");
});

test("does not wait on a 503 with Retry-After but no capacity_exhausted code", () => {
	const h = harness({ now: () => 1_000 });

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "1" } });
	const rewritten = h.emit("message_end", {
		type: "message_end",
		message: assistantError('503 {"type":"error","error":{"type":"api_error","message":"Router unavailable: no routing policy could serve this request."}}'),
	}) as { message: any };
	assert.equal(rewritten.message.stopReason, "error");
	assert.match(rewritten.message.errorMessage, /waiting cannot help/);
	assert.equal(rewritten.message.content.length, 0);
	assert.equal(h.entries.length, 0, "a non-capacity 503 must not start a capacity wait");
});

test("never repeats an ambiguous outcome and never waits on a permanent refusal", () => {
	const h = harness({ now: () => 1_000 });

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "x-should-retry": "false" } });
	const ambiguous = h.emit("message_end", { type: "message_end", message: assistantError("503 {\"code\":\"upstream_outcome_unknown\"}") }) as { message: any };
	assert.equal(ambiguous.message.stopReason, "error");
	assert.match(ambiguous.message.errorMessage, /outcome is unknown/);
	assert.equal(ambiguous.message.content.length, 0);

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: {} });
	const permanent = h.emit("message_end", { type: "message_end", message: assistantError("503 {\"message\":\"refused\"}") }) as { message: any };
	assert.equal(permanent.message.stopReason, "error");
	assert.match(permanent.message.errorMessage, /waiting cannot help/);

	assert.equal(h.entries.length, 0, "neither outcome starts a capacity wait");
});

test("a retried refusal grows the wait and keeps one stable wait id", async () => {
	let clock = 0;
	const waits: number[] = [];
	const h = harness({
		now: () => clock,
		random: () => 1,
		sleep: async (ms) => {
			waits.push(ms);
			clock += ms;
			return true;
		},
	});

	for (const expected of [1, 2]) {
		h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10", "x-request-id": `req-${expected}` } });
		const rewritten = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
		const [call] = rewritten.message.content;
		assert.equal(call.arguments.attempt, expected);
		await h.runTool(call.arguments).promise;
	}

	assert.deepEqual(waits, [10_000, 20_000]);
	const ids = new Set(h.entries.map((entry) => entry.waitId));
	assert.equal(ids.size, 1, "one pending turn keeps one wait id");
	assert.deepEqual(h.entries.filter((entry) => entry.state === "waiting").map((entry) => entry.requestId), ["req-1", "req-2"]);
});

test("an aborted wait stops immediately and never retries", async () => {
	const h = harness({
		now: () => 0,
		random: () => 1,
		sleep: (_ms, signal) =>
			new Promise((resolve) => {
				if (signal?.aborted) resolve(false);
				else signal?.addEventListener("abort", () => resolve(false), { once: true });
			}),
	});
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const rewritten = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	const controller = new AbortController();
	const { promise } = h.runTool(rewritten.message.content[0].arguments, controller.signal);
	controller.abort();
	const result = await promise;
	assert.equal(result.isError, true);
	assert.equal(result.terminate, true);
	assert.match(result.content[0]?.text ?? "", /cancelled/);
	assert.equal(h.entries.at(-1)?.state, "cancelled");
	assert.equal(h.context.statuses.at(-1), undefined);
});

test("a wait past its retention limit ends the turn instead of retrying", async () => {
	let clock = 0;
	const h = harness({
		env: { X402_CAPACITY_WAIT: "1", X402_CAPACITY_WAIT_RETENTION_MS: "15000" },
		now: () => clock,
		random: () => 1,
		sleep: async (ms) => {
			clock += ms;
			return true;
		},
	});

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const first = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	await h.runTool(first.message.content[0].arguments).promise;

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const second = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	const result = await h.runTool(second.message.content[0].arguments).promise;
	assert.equal(result.terminate, true);
	assert.match(result.content[0]?.text ?? "", /retention limit/);
	assert.equal(h.entries.at(-1)?.state, "expired");

	// A further refusal after the limit is a plain, non-retryable error.
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const third = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	assert.equal(third.message.stopReason, "error");
	assert.match(third.message.errorMessage, /capacity-wait limit/);
});

test("ignores refusals from other providers and settled turns", () => {
	const h = harness({ now: () => 0 });
	const other = contextFactory(h.branch, { provider: "anthropic" });
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } }, other.ctx);
	const result = h.emit("message_end", { type: "message_end", message: assistantError(errorMessage(), "anthropic") }, other.ctx);
	assert.equal(result, undefined);
	assert.equal(h.entries.length, 0);
});

test("does not start a wait when the wait tool cannot run", () => {
	const h = harness({ now: () => 0 });
	// Simulate a session whose tool allowlist dropped the internal tool.
	(h.tools as Map<string, unknown>).clear();
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const rewritten = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	assert.equal(rewritten.message.stopReason, "error");
	assert.match(rewritten.message.errorMessage, /capacity wait is not available/);
});

test("keeps only the newest wait attempt in model context", () => {
	const messages = [
		{ role: "user", content: [{ type: "text", text: "hi" }] },
		toolCallMessage("call-1", 1),
		toolResultMessage("call-1"),
		toolCallMessage("call-2", 2),
		toolResultMessage("call-2"),
	];
	const pruned = pruneCapacityWaitMessages(messages) as Array<{ role: string; toolCallId?: string }>;
	assert.deepEqual(pruned.map((message) => message.toolCallId ?? message.role), ["user", "assistant", "call-2"]);
	assert.equal(pruned.length, 3, "the older attempt and its result leave the model context");
	assert.equal(pruneCapacityWaitMessages([{ role: "user", content: [] }]).length, 1);
});

test("answers an interrupted wait call so a resumed session can continue", () => {
	const messages = [{ role: "user", content: [] }, toolCallMessage("call-1", 1)];
	const repaired = repairDanglingWaitCalls(messages, 42) as Array<{ role: string; toolCallId?: string; isError?: boolean }>;
	assert.equal(repaired.length, 3);
	assert.equal(repaired[2]?.role, "toolResult");
	assert.equal(repaired[2]?.toolCallId, "call-1");
	assert.equal(repaired[2]?.isError, true);
	// An answered call is left alone.
	const answered = [toolCallMessage("call-1", 1), toolResultMessage("call-1")];
	assert.equal(repairDanglingWaitCalls(answered, 42), answered);
});

test("reads the latest wait entry from a branch and rejects foreign data", () => {
	const entries = [
		{ type: "custom", customType: CAPACITY_WAIT_ENTRY_TYPE, data: { version: 1, waitId: "a", state: "waiting", attempt: 1, startedAt: 0, updatedAt: 0, expiresAt: 10 } },
		{ type: "custom", customType: CAPACITY_WAIT_ENTRY_TYPE, data: { version: 1, waitId: "a", state: "resolved", attempt: 1, startedAt: 0, updatedAt: 1, expiresAt: 10 } },
		{ type: "message", message: { role: "user", content: [] } },
	] as unknown as SessionEntry[];
	assert.equal(latestCapacityWaitEntry(entries)?.state, "resolved");
	assert.equal(latestCapacityWaitEntry([]), undefined);
	assert.equal(isCapacityWaitEntry({ version: 1, waitId: "a", state: "nope", attempt: 1, startedAt: 0, updatedAt: 0, expiresAt: 1 }), false);
	assert.equal(isCapacityWaitEntry("x"), false);
});

test("resumes an interrupted wait when a standalone session reopens", async () => {
	const branch: SessionEntry[] = [
		{ type: "message", message: { role: "user", content: [] } },
		{
			type: "custom",
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "waiting", attempt: 2, startedAt: 0, updatedAt: 0, expiresAt: 10_000, nextAttemptAt: 500 },
		},
	] as unknown as SessionEntry[];
	const context = contextFactory(branch, { mode: "tui" });
	const h = harness({ now: () => 1_000 });
	// Register a second instance against the same branch and context.
	h.emit("session_start", { type: "session_start", reason: "resume" }, context.ctx);
	assert.match(context.statuses.at(-1) ?? "", /waiting for capacity · attempt 2/);
	await new Promise((resolve) => setTimeout(resolve, 5));
	assert.equal(h.sent.length, 1);
	assert.equal(h.sent[0]?.message.customType, "x402-router-capacity-continuation");
	assert.equal(h.sent[0]?.options?.triggerTurn, true);
});

test("leaves an interrupted wait to the host in RPC mode", async () => {
	const branch: SessionEntry[] = [
		{
			type: "custom",
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "waiting", attempt: 1, startedAt: 0, updatedAt: 0, expiresAt: 10_000 },
		},
	] as unknown as SessionEntry[];
	const context = contextFactory(branch, { mode: "rpc" });
	const h = harness({ now: () => 1_000 });
	h.emit("session_start", { type: "session_start", reason: "resume" }, context.ctx);
	await new Promise((resolve) => setTimeout(resolve, 5));
	assert.equal(h.sent.length, 0);
	assert.match(context.statuses.at(-1) ?? "", /waiting for capacity/);
});

test("expires an interrupted wait that outlived its retention limit", () => {
	const branch: SessionEntry[] = [
		{
			type: "custom",
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "waiting", attempt: 1, startedAt: 0, updatedAt: 0, expiresAt: 500 },
		},
	] as unknown as SessionEntry[];
	const context = contextFactory(branch);
	const h = harness({ now: () => 1_000 });
	h.emit("session_start", { type: "session_start", reason: "resume" }, context.ctx);
	assert.equal(h.entries.at(-1)?.state, "expired");
	assert.equal(h.sent.length, 0);
	assert.equal(CAPACITY_STATUS_KEY, "x402-capacity-wait");
});

test("a new turn replaces an ended wait, our own continuation resumes it", () => {
	const h = harness({ now: () => 0 });
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	h.emit("message_end", { type: "message_end", message: assistantError() });

	// The continuation that resumes an interrupted wait keeps the pending wait id.
	h.emit("before_agent_start", {
		type: "before_agent_start",
		messageType: "custom",
		message: { customType: "x402-router-capacity-continuation", content: "continue", display: false },
	});
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const resumed = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	assert.equal(resumed.message.content[0].arguments.attempt, 2, "the resumed wait keeps counting attempts");

	// A fresh user prompt is a new pending turn.
	h.emit("before_agent_start", { type: "before_agent_start", messageType: "user", prompt: "again", images: [] });
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const fresh = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	assert.equal(fresh.message.content[0].arguments.attempt, 1);
	assert.notEqual(fresh.message.content[0].arguments.waitId, resumed.message.content[0].arguments.waitId);
});

test("a capacity refusal that already carried output is never repeated", () => {
	const h = harness({ now: () => 0 });
	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const partial = { ...assistantError(), content: [{ type: "text", text: "partial answer" }] };
	const rewritten = h.emit("message_end", { type: "message_end", message: partial }) as { message: any };
	assert.equal(rewritten.message.stopReason, "error");
	assert.match(rewritten.message.errorMessage, /outcome is unknown/);
	assert.deepEqual(rewritten.message.content, [{ type: "text", text: "partial answer" }], "partial output stays visible");
	assert.equal(h.entries.length, 0);
});

test("a timer that wakes after the retention limit ends the wait instead of retrying", async () => {
	let clock = 0;
	const h = harness({
		env: { X402_CAPACITY_WAIT: "1", X402_CAPACITY_WAIT_RETENTION_MS: "15000" },
		now: () => clock,
		random: () => 1,
		// The machine suspends: a 10 s timer wakes 20 s later, past expiresAt.
		sleep: async () => {
			clock += 20_000;
			return true;
		},
	});

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const rewritten = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	const result = await h.runTool(rewritten.message.content[0].arguments).promise;
	assert.equal(result.isError, true);
	assert.equal(result.terminate, true);
	assert.match(result.content[0]?.text ?? "", /retention limit/);
	assert.equal(h.entries.at(-1)?.state, "expired");
	assert.ok(!h.entries.some((entry) => entry.state === "retrying"), "no retry may be recorded after expiry");
});

test("aborting the retry after a wait cancels it instead of reporting capacity back", async () => {
	let clock = 0;
	const h = harness({
		now: () => clock,
		random: () => 1,
		sleep: async (ms) => {
			clock += ms;
			return true;
		},
	});

	h.emit("after_provider_response", { type: "after_provider_response", status: 503, headers: { "retry-after": "10" } });
	const rewritten = h.emit("message_end", { type: "message_end", message: assistantError() }) as { message: any };
	await h.runTool(rewritten.message.content[0].arguments).promise;

	// The user stops the retry request: Pi ends the assistant message as aborted.
	h.emit("message_end", { type: "message_end", message: { ...assistantDone(), content: [], stopReason: "aborted" } });
	assert.equal(h.entries.at(-1)?.state, "cancelled");
	assert.ok(!h.context.notifications.some((message) => message.includes("capacity is back")));
});

test("restoring a wait interrupted mid-retry never replays the possibly-accepted request", async () => {
	const branch: SessionEntry[] = [
		{
			type: "custom",
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "retrying", attempt: 1, startedAt: 0, updatedAt: 0, expiresAt: 10_000 },
		},
	] as unknown as SessionEntry[];
	const context = contextFactory(branch, { mode: "tui" });
	const h = harness({ now: () => 1_000 });
	h.emit("session_start", { type: "session_start", reason: "resume" }, context.ctx);
	await new Promise((resolve) => setTimeout(resolve, 10));
	assert.equal(h.sent.length, 0, "a retry that may have been accepted must not be replayed");
	assert.equal(h.entries.at(-1)?.state, "interrupted");
	assert.ok(context.notifications.some((message) => message.includes("outcome is unknown")));
	assert.equal(context.statuses.at(-1), undefined);
});

test("a restored wait resumes at its saved retry deadline, not immediately", async () => {
	const now = Date.now();
	const branch: SessionEntry[] = [
		{
			type: "custom",
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "waiting", attempt: 1, startedAt: now, updatedAt: now, expiresAt: now + 60_000, nextAttemptAt: now + 80 },
		},
	] as unknown as SessionEntry[];
	const context = contextFactory(branch, { mode: "tui" });
	const h = harness({ now: () => Date.now() });
	h.emit("session_start", { type: "session_start", reason: "resume" }, context.ctx);
	assert.equal(h.sent.length, 0, "the saved retry floor must not be bypassed");
	await new Promise((resolve) => setTimeout(resolve, 20));
	assert.equal(h.sent.length, 0);
	await new Promise((resolve) => setTimeout(resolve, 120));
	assert.equal(h.sent.length, 1);
	assert.equal(h.sent[0]?.options?.triggerTurn, true);
});

test("a new turn before the saved deadline cancels the restored continuation", async () => {
	const now = Date.now();
	const branch: SessionEntry[] = [
		{
			type: "custom",
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "waiting", attempt: 1, startedAt: now, updatedAt: now, expiresAt: now + 60_000, nextAttemptAt: now + 60 },
		},
	] as unknown as SessionEntry[];
	const context = contextFactory(branch, { mode: "tui" });
	const h = harness({ now: () => Date.now() });
	h.emit("session_start", { type: "session_start", reason: "resume" }, context.ctx);
	h.emit("before_agent_start", { type: "before_agent_start", messageType: "user", prompt: "something else", images: [] });
	await new Promise((resolve) => setTimeout(resolve, 120));
	assert.equal(h.sent.length, 0, "a replaced wait must not start an unasked turn");
});

test("session shutdown cancels a pending restored continuation", async () => {
	const now = Date.now();
	const branch: SessionEntry[] = [
		{
			type: "custom",
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "waiting", attempt: 1, startedAt: now, updatedAt: now, expiresAt: now + 60_000, nextAttemptAt: now + 60 },
		},
	] as unknown as SessionEntry[];
	const context = contextFactory(branch, { mode: "tui" });
	const h = harness({ now: () => Date.now() });
	h.emit("session_start", { type: "session_start", reason: "resume" }, context.ctx);
	h.emit("session_shutdown", { type: "session_shutdown", reason: "new" }, context.ctx);
	await new Promise((resolve) => setTimeout(resolve, 140));
	assert.equal(h.sent.length, 0, "a pending continuation must not fire into a replaced session");
});
