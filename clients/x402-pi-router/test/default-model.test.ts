import assert from "node:assert/strict";
import test from "node:test";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { AUTO_MODEL_ID, PROVIDER_NAME } from "../src/config.js";
import { registerDefaultModel } from "../src/default-model.js";

type Handler = (event: unknown, ctx: ExtensionContext) => unknown;

async function selectForSession(options: { argv?: string[]; provider?: string; messages?: boolean; hasAuto?: boolean } = {}) {
	let handler: Handler | undefined;
	const selected: unknown[] = [];
	const auto = { provider: PROVIDER_NAME, id: AUTO_MODEL_ID };
	const pi = {
		on(event: string, captured: Handler) {
			if (event === "session_start") handler = captured;
		},
		async setModel(model: unknown) {
			selected.push(model);
			return true;
		},
	} as unknown as ExtensionAPI;
	registerDefaultModel(pi, options.argv ?? ["pi"]);
	const ctx = {
		model: { provider: options.provider ?? "anthropic", id: "existing" },
		modelRegistry: { find: () => (options.hasAuto === false ? undefined : auto) },
		sessionManager: { getBranch: () => (options.messages ? [{ type: "message" }] : []) },
	} as unknown as ExtensionContext;
	assert.ok(handler);
	await handler({}, ctx);
	return { selected, auto };
}

test("new sessions select x402-router/auto", async () => {
	const { selected, auto } = await selectForSession();
	assert.deepEqual(selected, [auto]);
});

test("explicit launch model options remain authoritative", async () => {
	for (const flag of ["--model", "--provider", "--models"]) {
		const { selected } = await selectForSession({ argv: ["pi", flag, "anthropic/claude"] });
		assert.deepEqual(selected, [], flag);
	}
});

test("existing X402 selection and resumed conversations are left alone", async () => {
	assert.deepEqual((await selectForSession({ provider: PROVIDER_NAME })).selected, []);
	assert.deepEqual((await selectForSession({ messages: true })).selected, []);
});

test("a missing provider registration does not throw or select a model", async () => {
	assert.deepEqual((await selectForSession({ hasAuto: false })).selected, []);
});
