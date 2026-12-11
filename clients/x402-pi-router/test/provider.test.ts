import assert from "node:assert/strict";
import * as os from "node:os";
import * as path from "node:path";
import test from "node:test";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { AUTO_MODEL_ID, PROVIDER_NAME, X402_MODELS } from "../src/config.js";
import { registerX402 } from "../src/provider.js";

interface Registration {
	name: string;
	config: {
		name: string;
		baseUrl: string;
		apiKey: string;
		api: string;
		authHeader: boolean;
		headers: Record<string, string>;
		models: Array<{ id: string; contextWindow: number }>;
	};
}

function harness() {
	const registrations: Registration[] = [];
	const pi = {
		registerProvider(name: string, config: Registration["config"]) {
			registrations.push({ name, config });
		},
	} as unknown as ExtensionAPI;
	return { pi, registrations };
}

function preserveEnv() {
	const names = ["X402_ROUTER_KEY", "X402_ROUTER_KEY_FILE", "X402_ROUTER_URL", "X402_PI_SUBAGENT"] as const;
	const saved = new Map<string, string | undefined>(names.map((name) => [name, process.env[name]]));
	return () => {
		for (const name of names) {
			const value = saved.get(name);
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
	};
}

test("registers bearer auth and the X402 model catalog without logging keys", () => {
	const restore = preserveEnv();
	try {
		process.env.X402_ROUTER_KEY = "nuri_sk_provider_test";
		delete process.env.X402_PI_SUBAGENT;
		const { pi, registrations } = harness();
		assert.equal(registerX402(pi), true);
		assert.equal(registrations.length, 1);
		const registration = registrations[0]!;
		assert.equal(registration.name, PROVIDER_NAME);
		assert.equal(registration.config.name, "X402 Router");
		assert.equal(registration.config.baseUrl, "https://auto.paymentrequired.com");
		assert.equal(registration.config.apiKey, "nuri_sk_provider_test");
		assert.equal(registration.config.api, "anthropic-messages");
		assert.equal(registration.config.authHeader, true);
		assert.equal(registration.config.headers["X-App"], "pi");
		assert.equal(registration.config.models.some((model) => model.id === AUTO_MODEL_ID), true);
	} finally {
		restore();
	}
});

test("passes an rk key through unchanged and honors a URL override", () => {
	const restore = preserveEnv();
	try {
		process.env.X402_ROUTER_KEY = "rk_provider_test";
		process.env.X402_ROUTER_URL = "https://router.example.test/v1";
		const { pi, registrations } = harness();
		registerX402(pi);
		assert.equal(registrations[0]?.config.apiKey, "rk_provider_test");
		assert.equal(registrations[0]?.config.baseUrl, "https://router.example.test");
	} finally {
		restore();
	}
});

test("does not register an unauthenticated main provider", () => {
	const restore = preserveEnv();
	try {
		delete process.env.X402_ROUTER_KEY;
		delete process.env.X402_PI_SUBAGENT;
		process.env.X402_ROUTER_KEY_FILE = path.join(os.tmpdir(), "x402-definitely-missing-key");
		const { pi, registrations } = harness();
		assert.equal(registerX402(pi), false);
		assert.deepEqual(registrations, []);
	} finally {
		restore();
	}
});

test("fails closed for a dispatched child without a key", () => {
	const restore = preserveEnv();
	try {
		delete process.env.X402_ROUTER_KEY;
		process.env.X402_ROUTER_KEY_FILE = path.join(os.tmpdir(), "x402-definitely-missing-key");
		process.env.X402_PI_SUBAGENT = "1";
		const { pi } = harness();
		assert.throws(() => registerX402(pi), /X402 Router: no key found/);
	} finally {
		restore();
	}
});

test("applies a served context window without mutating the base catalog", () => {
	const restore = preserveEnv();
	try {
		process.env.X402_ROUTER_KEY = "rk_context_test";
		const { pi, registrations } = harness();
		registerX402(pi, { modelId: AUTO_MODEL_ID, contextWindow: 222_000 });
		assert.equal(registrations[0]?.config.models.find((model) => model.id === AUTO_MODEL_ID)?.contextWindow, 222_000);
		const baseAuto = X402_MODELS.find((model) => model.id === AUTO_MODEL_ID) as { contextWindow: number } | undefined;
		assert.equal(baseAuto?.contextWindow, 1_000_000);
	} finally {
		restore();
	}
});
