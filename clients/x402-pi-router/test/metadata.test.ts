import assert from "node:assert/strict";
import test from "node:test";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { registerMetadata } from "../src/metadata.js";

type Handler = (event: { payload: unknown }, ctx: ExtensionContext) => unknown;

function harness(register: (pi: ExtensionAPI) => void = registerMetadata) {
	let handler: Handler | undefined;
	const pi = {
		on(event: string, captured: Handler) {
			if (event === "before_provider_request") handler = captured;
		},
	} as unknown as ExtensionAPI;
	register(pi);
	assert.ok(handler);
	return (payload: unknown, sessionId = "synthetic-session") =>
		handler!({ payload }, { sessionManager: { getSessionId: () => sessionId } } as unknown as ExtensionContext);
}

function withSubagentEnv<T>(callback: () => T): T {
	const names = ["X402_PI_SUBAGENT", "X402_PI_SUBAGENT_ID"] as const;
	const saved = new Map<string, string | undefined>(names.map((name) => [name, process.env[name]]));
	try {
		return callback();
	} finally {
		for (const name of names) {
			const value = saved.get(name);
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
	}
}

test("pins main requests to pi:<sessionId> and preserves other metadata", () => {
	withSubagentEnv(() => {
		delete process.env.X402_PI_SUBAGENT;
		const emit = harness();
		const body = { model: "auto", messages: [], metadata: { request_tag: "keep" } };
		const result = emit(body, "session-123") as typeof body & { metadata: { user_id: string } };
		assert.equal(result, body);
		assert.deepEqual(result.metadata, { request_tag: "keep", user_id: "pi:session-123" });
		assert.equal(emit(body, "session-123"), undefined);
	});
});

test("uses an independent sticky identity for every dispatched child", async () => {
	const previousId = process.env.X402_PI_SUBAGENT_ID;
	process.env.X402_PI_SUBAGENT_ID = "child-abc";
	try {
		const { registerMetadata: registerChildMetadata } = await import(`../src/metadata.js?child=${Date.now()}`);
		withSubagentEnv(() => {
			process.env.X402_PI_SUBAGENT = "1";
			const emit = harness(registerChildMetadata);
			const first = emit({ messages: [] }) as { metadata: { user_id: string } };
			const second = emit({ messages: [] }) as { metadata: { user_id: string } };
			assert.equal(first.metadata.user_id, "subagent:child-abc");
			assert.equal(second.metadata.user_id, first.metadata.user_id);
		});
	} finally {
		if (previousId === undefined) delete process.env.X402_PI_SUBAGENT_ID;
		else process.env.X402_PI_SUBAGENT_ID = previousId;
	}
});

test("leaves Codex Responses payloads untouched", () => {
	withSubagentEnv(() => {
		delete process.env.X402_PI_SUBAGENT;
		const emit = harness();
		const body = {
			model: "gpt-6.3-astra",
			store: false,
			stream: true,
			input: [{ role: "user", content: [{ type: "input_text", text: "hi" }] }],
		};
		assert.equal(emit(body), undefined);
		assert.equal("metadata" in body, false);
	});
});

test("ignores missing and primitive provider payloads", () => {
	withSubagentEnv(() => {
		delete process.env.X402_PI_SUBAGENT;
		const emit = harness();
		assert.equal(emit(undefined), undefined);
		assert.equal(emit(null), undefined);
		assert.equal(emit("payload"), undefined);
	});
});
