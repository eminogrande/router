import assert from "node:assert/strict";
import * as fs from "node:fs";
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
	const names = ["X402_ROUTER_KEY", "X402_ROUTER_KEY_FILE", "X402_ROUTER_URL", "X402_PI_SUBAGENT", "PI_CODING_AGENT_DIR"] as const;
	const saved = new Map<string, string | undefined>(names.map((name) => [name, process.env[name]]));
	return () => {
		for (const name of names) {
			const value = saved.get(name);
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
	};
}

/** Scratch agent dir so the machine's real models.json never leaks into tests. */
function isolatedAgentDir(t: { after: (fn: () => void) => void }): string {
	const dir = fs.mkdtempSync(path.join(os.tmpdir(), "x402-provider-test-"));
	t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
	process.env.PI_CODING_AGENT_DIR = dir;
	return dir;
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
		assert.equal(registration.config.name, "402 Router");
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

test("the resolved key overrides a stale router-key header from models.json", (t) => {
	const restore = preserveEnv();
	try {
		const dir = isolatedAgentDir(t);
		fs.writeFileSync(
			path.join(dir, "models.json"),
			JSON.stringify({
				providers: { [PROVIDER_NAME]: { headers: { "X-Weave-Router-Key": "nuri_sk_stale_block_key" } } },
			}),
		);
		process.env.X402_ROUTER_KEY = "rk_env_wins_test";
		delete process.env.X402_PI_SUBAGENT;
		const { pi, registrations } = harness();
		assert.equal(registerX402(pi), true);
		const config = registrations[0]!.config;
		// One consistent credential: the router-key header matches the bearer key.
		assert.equal(config.apiKey, "rk_env_wins_test");
		assert.equal(config.headers["X-Weave-Router-Key"], "rk_env_wins_test");
	} finally {
		restore();
	}
});

test("a block-sourced key is echoed in the router-key header to match the bearer key", (t) => {
	const restore = preserveEnv();
	try {
		const dir = isolatedAgentDir(t);
		fs.writeFileSync(
			path.join(dir, "models.json"),
			JSON.stringify({ providers: { [PROVIDER_NAME]: { apiKey: "nuri_sk_block_only_test" } } }),
		);
		delete process.env.X402_ROUTER_KEY;
		delete process.env.X402_PI_SUBAGENT;
		process.env.X402_ROUTER_KEY_FILE = path.join(os.tmpdir(), "x402-definitely-missing-key");
		const { pi, registrations } = harness();
		assert.equal(registerX402(pi), true);
		const config = registrations[0]!.config;
		assert.equal(config.apiKey, "nuri_sk_block_only_test");
		assert.equal(config.headers["X-Weave-Router-Key"], "nuri_sk_block_only_test");
	} finally {
		restore();
	}
});

test("does not register an unauthenticated main provider", (t) => {
	const restore = preserveEnv();
	try {
		isolatedAgentDir(t);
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

test("fails closed for a dispatched child without a key", (t) => {
	const restore = preserveEnv();
	try {
		isolatedAgentDir(t);
		delete process.env.X402_ROUTER_KEY;
		process.env.X402_ROUTER_KEY_FILE = path.join(os.tmpdir(), "x402-definitely-missing-key");
		process.env.X402_PI_SUBAGENT = "1";
		const { pi } = harness();
		assert.throws(() => registerX402(pi), /402 Router: no key found/);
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
