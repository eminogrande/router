/**
 * Capacity waiting against the real Pi agent loop.
 *
 * The loopback fixture answers like 402 Router does when every authorized route
 * refused (docs/ENDPOINTS.md, "Capacity signal"), so these tests pin what the
 * extension does inside a live turn: Pi's own fast retries never run, the turn
 * stays open while the wait tool paces attempts, the wait tool is never
 * declared to the model, and an abort stops the wait without another request.
 * No paid inference: every response is a local fixture.
 */

import assert from "node:assert/strict";
import * as fs from "node:fs";
import * as http from "node:http";
import * as os from "node:os";
import * as path from "node:path";
import test from "node:test";
import {
	createAgentSession,
	DefaultResourceLoader,
	ModelRuntime,
	SessionManager,
	SettingsManager,
} from "@earendil-works/pi-coding-agent";
import {
	CAPACITY_WAIT_ENTRY_TYPE,
	CAPACITY_WAIT_TOOL_NAME,
	registerCapacityWait,
} from "../src/capacity-wait.js";

interface FixtureResponse {
	status: number;
	headers?: Record<string, string>;
	body?: string;
}

interface Attempt {
	roles: string[];
	tools: string[];
	raw: string;
}

function sseAnswer(text: string): string {
	const events: Array<[string, unknown]> = [
		[
			"message_start",
			{
				type: "message_start",
				message: {
					id: "msg_fixture",
					type: "message",
					role: "assistant",
					model: "auto",
					content: [],
					stop_reason: null,
					stop_sequence: null,
					usage: { input_tokens: 10, output_tokens: 1 },
				},
			},
		],
		["content_block_start", { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } }],
		["content_block_delta", { type: "content_block_delta", index: 0, delta: { type: "text_delta", text } }],
		["content_block_stop", { type: "content_block_stop", index: 0 }],
		[
			"message_delta",
			{ type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 5 } },
		],
		["message_stop", { type: "message_stop" }],
	];
	return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join("");
}

const CAPACITY_BODY = JSON.stringify({
	type: "error",
	error: { type: "api_error", code: "capacity_exhausted", message: "All models are busy right now — please retry in a moment." },
});
const AMBIGUOUS_BODY = JSON.stringify({
	type: "error",
	error: {
		type: "api_error",
		code: "upstream_outcome_unknown",
		message: "An upstream stopped responding after this turn was sent, so its outcome is unknown.",
	},
});
const PERMANENT_BODY = JSON.stringify({ type: "error", error: { type: "api_error", message: "refused" } });

interface RouterOptions {
	/** "instant" releases each wait at once; "until-abort" holds the wait until the run stops. */
	sleep?: "instant" | "until-abort";
}

async function withRouter(
	responses: FixtureResponse[],
	run: (session: Awaited<ReturnType<typeof createSession>>["session"], attempts: Attempt[], waits: number[]) => Promise<void>,
	options: RouterOptions & { entries?: Parameters<typeof SessionManager.inMemory>[2] } = {},
): Promise<void> {
	const attempts: Attempt[] = [];
	const server = http.createServer((req, res) => {
		let raw = "";
		req.on("data", (chunk) => {
			raw += chunk;
		});
		req.on("end", () => {
			const parsed = JSON.parse(raw) as { messages?: Array<{ role: string }>; tools?: Array<{ name: string }> };
			attempts.push({
				roles: (parsed.messages ?? []).map((message) => message.role),
				tools: (parsed.tools ?? []).map((tool) => tool.name),
				raw,
			});
			const next = responses[Math.min(attempts.length - 1, responses.length - 1)]!;
			res.writeHead(next.status, {
				"content-type": next.status === 200 ? "text/event-stream" : "application/json",
				"x-request-id": `req-${attempts.length}`,
				...(next.headers ?? {}),
			});
			res.end(next.body ?? sseAnswer("done"));
		});
	});
	await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
	const dir = fs.mkdtempSync(path.join(os.tmpdir(), "x402-capacity-"));
	const modelsPath = path.join(dir, "models.json");
	const port = (server.address() as { port: number }).port;
	fs.writeFileSync(
		modelsPath,
		JSON.stringify({
			providers: {
				"402-router": {
					baseUrl: `http://127.0.0.1:${port}`,
					api: "anthropic-messages",
					apiKey: "fixture-key",
					models: [{ id: "auto", name: "Auto", contextWindow: 200_000, maxTokens: 8192, reasoning: false, input: ["text"] }],
				},
			},
		}),
	);

	const waits: number[] = [];
	const resourceLoader = new DefaultResourceLoader({
		cwd: dir,
		agentDir: path.join(dir, "agent"),
		extensionFactories: [
			(pi) =>
				registerCapacityWait(pi, {
					env: { X402_CAPACITY_WAIT: "1", X402_CAPACITY_WAIT_RETENTION_MS: String(7 * 24 * 60 * 60 * 1000) },
					random: () => 1,
					sleep: (ms, signal) =>
						new Promise((resolve) => {
							waits.push(ms);
							if (signal?.aborted) {
								resolve(false);
								return;
							}
							signal?.addEventListener("abort", () => resolve(false), { once: true });
							if (options.sleep !== "until-abort") setTimeout(() => resolve(true), 0);
						}),
				}),
		],
		noExtensions: true,
		noSkills: true,
		noPromptTemplates: true,
		noThemes: true,
	});
	await resourceLoader.reload();
	const modelRuntime = await ModelRuntime.create({ modelsPath });
	const model = modelRuntime.getModel("402-router", "auto");
	assert.ok(model, "the fixture model must resolve");

	const { session } = await createSession(dir, model, modelRuntime, resourceLoader, options.entries);
	// SDK sessions bind extensions explicitly; the CLI and RPC hosts emit session_start themselves.
	await session.bindExtensions({});
	try {
		await run(session, attempts, waits);
	} finally {
		session.dispose();
		server.closeAllConnections();
		server.close();
		fs.rmSync(dir, { recursive: true, force: true });
	}
}

async function createSession(
	dir: string,
	model: NonNullable<ReturnType<ModelRuntime["getModel"]>>,
	modelRuntime: ModelRuntime,
	resourceLoader: DefaultResourceLoader,
	entries?: Parameters<typeof SessionManager.inMemory>[2],
) {
	return createAgentSession({
		cwd: dir,
		agentDir: path.join(dir, "agent"),
		model,
		thinkingLevel: "off",
		modelRuntime,
		resourceLoader,
		sessionManager: SessionManager.inMemory(dir, undefined, entries),
		// Pi's own retries stay on: the extension, not a disabled setting, must own the pacing.
		settingsManager: SettingsManager.inMemory({ compaction: { enabled: false }, retry: { enabled: true, maxRetries: 3 } }),
		noTools: "builtin",
	});
}

function lastAssistant(session: { messages: unknown[] }): { stopReason?: string; errorMessage?: string } {
	const assistants = (session.messages as Array<{ role: string; stopReason?: string; errorMessage?: string }>).filter(
		(message) => message.role === "assistant",
	);
	return assistants[assistants.length - 1] ?? {};
}

function waitEntries(session: { sessionManager: { getBranch: () => unknown[] } }): Array<Record<string, unknown>> {
	return (session.sessionManager.getBranch() as Array<{ type: string; customType?: string; data?: unknown }>)
		.filter((entry) => entry.type === "custom" && entry.customType === CAPACITY_WAIT_ENTRY_TYPE)
		.map((entry) => entry.data as Record<string, unknown>);
}

test("a capacity outage keeps the turn open and resumes it without Pi's fast retries", async () => {
	await withRouter(
		[
			{ status: 503, headers: { "retry-after": "10" }, body: CAPACITY_BODY },
			{ status: 503, headers: { "retry-after": "10" }, body: CAPACITY_BODY },
			{ status: 200 },
		],
		async (session, attempts, waits) => {
			await session.prompt("Say hello");

			assert.equal(attempts.length, 3, "one request per attempt: Pi's own retries must not run");
			assert.deepEqual(waits, [10_000, 20_000], "each wait honours the router hint and backs off");
			assert.equal(lastAssistant(session).stopReason, "stop");

			// The internal tool runs without ever being offered to the model.
			for (const attempt of attempts) {
				assert.equal(attempt.tools.includes(CAPACITY_WAIT_TOOL_NAME), false, "the wait tool must stay undeclared");
			}

			// Only the newest wait attempt stays in the model context.
			const last = JSON.parse(attempts[2]!.raw) as { messages: Array<{ content: Array<{ name?: string }> }> };
			const waitCalls = last.messages.flatMap((message) => message.content).filter((block) => block.name === CAPACITY_WAIT_TOOL_NAME);
			assert.equal(waitCalls.length, 1, "older wait attempts must leave the model context");

			const entries = waitEntries(session);
			assert.deepEqual(
				entries.map((entry) => entry.state),
				["waiting", "retrying", "waiting", "retrying", "resolved"],
			);
			assert.equal(new Set(entries.map((entry) => entry.waitId)).size, 1, "one pending turn keeps one wait id");
			assert.deepEqual(
				entries.filter((entry) => entry.state === "waiting").map((entry) => entry.requestId),
				["req-1", "req-2"],
				"each attempt records its own router request id",
			);
		},
	);
});

test("an ambiguous outcome is never retried", async () => {
	await withRouter([{ status: 503, headers: { "x-should-retry": "false" }, body: AMBIGUOUS_BODY }], async (session, attempts) => {
		await session.prompt("Say hello");
		assert.equal(attempts.length, 1, "an unknown upstream outcome must not be repeated");
		assert.equal(lastAssistant(session).stopReason, "error");
		assert.match(lastAssistant(session).errorMessage ?? "", /outcome is unknown/);
		assert.equal(waitEntries(session).length, 0);
	});
});

test("a permanent refusal is not waited on", async () => {
	await withRouter([{ status: 503, body: PERMANENT_BODY }], async (session, attempts, waits) => {
		await session.prompt("Say hello");
		assert.equal(attempts.length, 1);
		assert.deepEqual(waits, []);
		assert.match(lastAssistant(session).errorMessage ?? "", /waiting cannot help/);
	});
});

test("a 503 with Retry-After but no capacity code is not waited on", async () => {
	await withRouter(
		[
			{ status: 503, headers: { "retry-after": "1" }, body: PERMANENT_BODY },
			{ status: 200 },
		],
		async (session, attempts, waits) => {
			await session.prompt("Say hello");
			assert.equal(attempts.length, 1, "a non-capacity 503 must not be retried");
			assert.deepEqual(waits, []);
			assert.equal(lastAssistant(session).stopReason, "error");
			assert.match(lastAssistant(session).errorMessage ?? "", /waiting cannot help/);
			assert.equal(waitEntries(session).length, 0);
		},
	);
});

test("stopping the turn cancels the wait immediately", async () => {
	await withRouter(
		[{ status: 503, headers: { "retry-after": "10" }, body: CAPACITY_BODY }],
		async (session, attempts) => {
			const run = session.prompt("Say hello");
			// Let the first refusal reach the wait tool, then stop the turn.
			await new Promise((resolve) => setTimeout(resolve, 50));
			await session.abort();
			await run;

			assert.equal(attempts.length, 1, "a cancelled wait must not retry");
			assert.equal(waitEntries(session).at(-1)?.state, "cancelled");
		},
		{ sleep: "until-abort" },
	);
});

/** A session file as Pi leaves it when the process dies in the middle of a capacity wait. */
function interruptedSessionEntries(): Parameters<typeof SessionManager.inMemory>[2] {
	const timestamp = new Date(0).toISOString();
	return [
		{ type: "session", id: "capacity-resume", timestamp, cwd: "/tmp" },
		{
			type: "message",
			id: "e1",
			parentId: null,
			timestamp,
			message: { role: "user", content: [{ type: "text", text: "Say hello" }], timestamp: 0 },
		},
		{
			type: "message",
			id: "e2",
			parentId: "e1",
			timestamp,
			message: {
				role: "assistant",
				api: "anthropic-messages",
				provider: "402-router",
				model: "auto",
				content: [
					{ type: "toolCall", id: "call-1", name: CAPACITY_WAIT_TOOL_NAME, arguments: { waitId: "wait-1", attempt: 1, retryAfterSeconds: 10 } },
				],
				usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
				stopReason: "toolUse",
				timestamp: 0,
			},
		},
		{
			type: "custom",
			id: "e3",
			parentId: "e2",
			timestamp,
			customType: CAPACITY_WAIT_ENTRY_TYPE,
			data: { version: 1, waitId: "wait-1", state: "waiting", attempt: 1, startedAt: 0, updatedAt: 0, expiresAt: Date.now() + 3_600_000, nextAttemptAt: Date.now() },
		},
	] as unknown as Parameters<typeof SessionManager.inMemory>[2];
}

test("a session interrupted mid-wait resumes the pending turn and repairs its tool call", async () => {
	await withRouter(
		[{ status: 200 }],
		async (session, attempts) => {
			// The extension resumes the turn by itself; no prompt is needed.
			await new Promise((resolve) => setTimeout(resolve, 400));
			assert.equal(attempts.length, 1, "the interrupted turn must be retried automatically");
			const body = JSON.parse(attempts[0]!.raw) as {
				messages: Array<{ role: string; content: Array<{ type: string; tool_use_id?: string; is_error?: boolean }> }>;
			};
			const results = body.messages.flatMap((message) => message.content).filter((block) => block.type === "tool_result");
			assert.equal(results.length, 1, "the dangling wait call must be answered before the request");
			assert.equal(results[0]?.tool_use_id, "call-1");
			assert.equal(results[0]?.is_error, true);
			assert.equal(lastAssistant(session).stopReason, "stop");
			assert.equal(waitEntries(session).at(-1)?.state, "resolved");
		},
		{ entries: interruptedSessionEntries() },
	);
});
