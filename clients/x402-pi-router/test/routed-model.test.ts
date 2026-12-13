import assert from "node:assert/strict";
import test from "node:test";
import type { ExtensionAPI, ExtensionContext, SessionEntry } from "@earendil-works/pi-coding-agent";
import { AUTO_MODEL_ID, PROVIDER_NAME } from "../src/config.js";
import { registerRoutedModel, ROUTE_ENTRY_TYPE } from "../src/routed-model.js";
import { formatRouterStatus } from "../src/ui.js";

type Handler = (event: any, ctx: ExtensionContext) => unknown;
interface Registration {
	models?: Array<{ id: string; contextWindow: number }>;
}

function harness() {
	const handlers = new Map<string, Handler[]>();
	const registrations: Registration[] = [];
	const appended: Array<{ customType: string; data: unknown }> = [];
	let active: ReturnType<typeof context> | undefined;
	const pi = {
		on(event: string, handler: Handler) {
			handlers.set(event, [...(handlers.get(event) ?? []), handler]);
		},
		registerProvider(_name: string, config: Registration) {
			registrations.push(config);
		},
		appendEntry(customType: string, data: unknown) {
			appended.push({ customType, data });
			active?.branch.push({ type: "custom", customType, data } as SessionEntry);
		},
	} as unknown as ExtensionAPI;
	registerRoutedModel(pi);
	return {
		registrations,
		appended,
		emit(event: string, payload: unknown, ctx: ReturnType<typeof context>) {
			active = ctx;
			for (const handler of handlers.get(event) ?? []) handler(payload, ctx.ctx);
		},
	};
}

function context(provider = PROVIDER_NAME) {
	const branch: SessionEntry[] = [];
	const statuses: Array<string | undefined> = [];
	const notifications: string[] = [];
	const ctx = {
		hasUI: true,
		model: { provider, id: AUTO_MODEL_ID },
		sessionManager: { getBranch: () => branch, getSessionId: () => "route-session" },
		ui: {
			setStatus(_key: string, value: string | undefined) {
				statuses.push(value);
			},
			notify(message: string) {
				notifications.push(message);
			},
		},
	} as unknown as ExtensionContext;
	return { ctx, branch, statuses, notifications };
}

function withRouterKey<T>(callback: () => T): T {
	const previousKey = process.env.X402_ROUTER_KEY;
	const previousFile = process.env.X402_ROUTER_KEY_FILE;
	process.env.X402_ROUTER_KEY = "rk_route_test";
	delete process.env.X402_ROUTER_KEY_FILE;
	try {
		return callback();
	} finally {
		if (previousKey === undefined) delete process.env.X402_ROUTER_KEY;
		else process.env.X402_ROUTER_KEY = previousKey;
		if (previousFile === undefined) delete process.env.X402_ROUTER_KEY_FILE;
		else process.env.X402_ROUTER_KEY_FILE = previousFile;
	}
}

test("formats persistent X402 route status with provider and decision", () => {
	assert.equal(formatRouterStatus(), "🧭 402 Router · auto");
	assert.equal(
		formatRouterStatus({ model: "minimax/minimax-m4", provider: "minimax", decision: "auto" }),
		"🧭 402 Router · minimax/minimax-m4 · minimax · auto",
	);
});

test("reads all route headers, updates status, and persists branch attribution", () => {
	withRouterKey(() => {
		const extension = harness();
		const ctx = context();
		extension.emit("session_start", {}, ctx);
		assert.equal(ctx.statuses.at(-1), "🧭 402 Router · auto");
		extension.emit(
			"after_provider_response",
			{
				status: 200,
				headers: {
					"x-router-model": "qwen/qwen4-35b-a3b",
					"x-router-provider": "openrouter",
					"x-router-decision": "auto",
					"x-router-context-window": "262144",
				},
			},
			ctx,
		);
		assert.equal(ctx.statuses.at(-1), "🧭 402 Router · qwen/qwen4-35b-a3b · openrouter · auto");
		assert.deepEqual(ctx.notifications, ["402 Router routed to qwen/qwen4-35b-a3b"]);
		assert.equal(extension.registrations[0]?.models?.find((model) => model.id === AUTO_MODEL_ID)?.contextWindow, 262_144);

		extension.emit("turn_end", { message: { role: "assistant" } }, ctx);
		assert.deepEqual(extension.appended, [
			{
				customType: ROUTE_ENTRY_TYPE,
				data: { model: "qwen/qwen4-35b-a3b", provider: "openrouter", decision: "auto" },
			},
		]);

		const restored = harness();
		restored.emit("session_start", {}, ctx);
		assert.equal(ctx.statuses.at(-1), "🧭 402 Router · qwen/qwen4-35b-a3b · openrouter · auto");
	});
});

test("ignores failed responses, other providers, and malformed route headers", () => {
	const extension = harness();
	const ctx = context();
	extension.emit("session_start", {}, ctx);
	const statusCount = ctx.statuses.length;
	for (const event of [
		{ status: 503, headers: { "x-router-model": "wrong" } },
		{ status: 200, headers: { "x-router-model": "bad\nmodel" } },
		{ status: 200, headers: { "x-router-context-window": "200000" } },
	]) {
		extension.emit("after_provider_response", event, ctx);
	}
	extension.emit(
		"after_provider_response",
		{ status: 200, headers: { "x-router-model": "wrong", "x-router-context-window": "200000" } },
		context("anthropic"),
	);
	assert.equal(ctx.statuses.length, statusCount);
	assert.deepEqual(extension.registrations, []);
});

test("model changes reset stale attribution and the served context override", () => {
	withRouterKey(() => {
		const extension = harness();
		const ctx = context();
		extension.emit(
			"after_provider_response",
			{ status: 200, headers: { "x-router-model": "served/model", "x-router-context-window": "300000" } },
			ctx,
		);
		extension.emit("model_select", { model: { provider: PROVIDER_NAME, id: AUTO_MODEL_ID } }, ctx);
		assert.equal(ctx.statuses.at(-1), "🧭 402 Router · auto");
		assert.equal(extension.registrations[1]?.models?.find((model) => model.id === AUTO_MODEL_ID)?.contextWindow, 1_000_000);
		extension.emit("session_shutdown", {}, ctx);
		assert.equal(ctx.statuses.at(-1), undefined);
	});
});
