import assert from "node:assert/strict";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import test from "node:test";
import {
	AUTO_MODEL_ID,
	DEFAULT_ROUTER_BASE_URL,
	DISPLAY_NAME,
	getKeyFilePath,
	getRouterBaseUrl,
	PROVIDER_NAME,
	providerHeaders,
	resolveRouterKey,
	X402_MODELS,
} from "../src/config.js";

const ENV_NAMES = ["X402_ROUTER_URL", "X402_ROUTER_KEY", "X402_ROUTER_KEY_FILE", "PI_CODING_AGENT_DIR"] as const;

/** Values as the process started; the last test checks every test restored them. */
const ORIGINAL_ENV = new Map<string, string | undefined>(ENV_NAMES.map((name) => [name, process.env[name]]));

function preserveEnv() {
	const saved = new Map<string, string | undefined>(ENV_NAMES.map((name) => [name, process.env[name]]));
	for (const name of ENV_NAMES) delete process.env[name];
	return () => {
		for (const name of ENV_NAMES) {
			const value = saved.get(name);
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
	};
}

/** Scratch agent dir so the machine's real models.json never leaks into tests. */
function isolatedAgentDir(t: { after: (fn: () => void) => void }): string {
	const dir = fs.mkdtempSync(path.join(os.tmpdir(), "x402-config-test-"));
	t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
	process.env.PI_CODING_AGENT_DIR = dir;
	return dir;
}

/** Isolated env + scratch agent dir, restored when the test ends. */
function isolatedEnv(t: { after: (fn: () => void) => void }): string {
	const restore = preserveEnv();
	t.after(restore);
	return isolatedAgentDir(t);
}

test("uses the hosted X402 endpoint and normalizes URL overrides", (t) => {
	const restore = preserveEnv();
	try {
		isolatedAgentDir(t);
		assert.equal(PROVIDER_NAME, "402-router");
		assert.equal(DISPLAY_NAME, "402 Router");
		assert.equal(getRouterBaseUrl(), DEFAULT_ROUTER_BASE_URL);
		process.env.X402_ROUTER_URL = " https://router.example.test/v1/ ";
		assert.equal(getRouterBaseUrl(), "https://router.example.test");
		process.env.X402_ROUTER_URL = "https://router.example.test/root///";
		assert.equal(getRouterBaseUrl(), "https://router.example.test/root");
	} finally {
		restore();
	}
});

test("loads either supported key prefix from the environment", (t) => {
	const restore = preserveEnv();
	try {
		isolatedAgentDir(t);
		for (const key of ["nuri_sk_unit_test", "rk_unit_test"]) {
			process.env.X402_ROUTER_KEY = `  ${key}\n`;
			assert.equal(resolveRouterKey(), key);
		}
	} finally {
		restore();
	}
});

test("prefers the environment and tightens a fallback key file to 0600", (t) => {
	const dir = isolatedEnv(t);
	const keyFile = path.join(dir, ".auto_router_key");
	fs.writeFileSync(keyFile, "nuri_sk_file_test\n", { mode: 0o644 });
	process.env.X402_ROUTER_KEY_FILE = keyFile;
	process.env.X402_ROUTER_KEY = "rk_environment_test";
	assert.equal(resolveRouterKey(), "rk_environment_test");

	delete process.env.X402_ROUTER_KEY;
	assert.equal(resolveRouterKey(), "nuri_sk_file_test");
	if (process.platform !== "win32") assert.equal(fs.statSync(keyFile).mode & 0o777, 0o600);
});

test("rejects malformed or missing keys without creating a key file", (t) => {
	const dir = isolatedEnv(t);
	const keyFile = path.join(dir, "missing-key");
	process.env.X402_ROUTER_KEY_FILE = keyFile;
	assert.equal(resolveRouterKey(), undefined);
	process.env.X402_ROUTER_KEY = "not a valid single token";
	assert.equal(resolveRouterKey(), undefined);
	assert.equal(fs.existsSync(keyFile), false);
});

test("falls back to the 402-router provider block in models.json", (t) => {
	const dir = isolatedEnv(t);
	fs.writeFileSync(
		path.join(dir, "models.json"),
		JSON.stringify({
			providers: {
				"402-router": {
					baseUrl: "https://router.example.test/v1",
					apiKey: "nuri_sk_block_test",
					headers: { "X-Weave-Router-Key": "nuri_sk_block_test" },
				},
			},
		}),
	);
	assert.equal(resolveRouterKey(), "nuri_sk_block_test");
	assert.equal(getRouterBaseUrl(), "https://router.example.test");
});

test("uses the provider block header key when it has no apiKey", (t) => {
	const dir = isolatedEnv(t);
	fs.writeFileSync(
		path.join(dir, "models.json"),
		JSON.stringify({ providers: { "402-router": { headers: { "X-Weave-Router-Key": "rk_block_header_test" } } } }),
	);
	assert.equal(resolveRouterKey(), "rk_block_header_test");
});

function writeBlock(dir: string, block: Record<string, unknown>): void {
	fs.writeFileSync(path.join(dir, "models.json"), JSON.stringify({ providers: { [PROVIDER_NAME]: block } }));
}

test("matches the router-key header case-insensitively when the block has no apiKey", (t) => {
	const dir = isolatedEnv(t);
	writeBlock(dir, { headers: { "x-weave-router-key": "rk_lowercase_header_test" } });
	assert.equal(resolveRouterKey(), "rk_lowercase_header_test");
});

test("ignores non-string keys and headers in the provider block instead of throwing", (t) => {
	const dir = isolatedEnv(t);
	writeBlock(dir, {
		baseUrl: 42,
		apiKey: 123,
		headers: { "X-Weave-Router-Key": { nested: true }, "X-App": ["pi"] },
	});
	assert.doesNotThrow(() => resolveRouterKey());
	assert.equal(resolveRouterKey(), undefined);
	assert.equal(getRouterBaseUrl(), DEFAULT_ROUTER_BASE_URL);
});

test("a string header key still resolves when the other block values are not strings", (t) => {
	const dir = isolatedEnv(t);
	writeBlock(dir, { baseUrl: "  ", apiKey: null, headers: { "X-Weave-Router-Key": "rk_string_among_non_strings" } });
	assert.equal(resolveRouterKey(), "rk_string_among_non_strings");
});

test("static provider headers contain no credential material without a key", () => {
	for (const role of ["main", "subagent"] as const) {
		const headers = providerHeaders(role);
		assert.equal(Object.keys(headers).includes("X-Weave-Router-Key"), false, role);
		assert.equal(Object.keys(headers).some((name) => name.toLowerCase() === "authorization"), false);
		assert.equal(JSON.stringify(headers).includes("nuri_sk_"), false);
	}
	const headers = providerHeaders("main");
	assert.equal(headers["X-App"], "pi");
	assert.equal(providerHeaders("subagent")["X-App"], "pi-subagent");
});

test("a resolved key is pinned in the router-key header so one credential is sent", () => {
	const headers = providerHeaders("main", "rk_resolved_test");
	assert.equal(headers["X-Weave-Router-Key"], "rk_resolved_test");
	assert.equal(headers["X-App"], "pi");
	assert.equal(Object.keys(headers).some((name) => name.toLowerCase() === "authorization"), false);
	assert.equal(providerHeaders("main", undefined)["X-Weave-Router-Key"], undefined);
	assert.equal(providerHeaders("main", "   ")["X-Weave-Router-Key"], undefined);
});

test("honors the agent directory and an explicit key-file override", () => {
	const restore = preserveEnv();
	try {
		process.env.PI_CODING_AGENT_DIR = "/tmp/x402-agent";
		assert.equal(getKeyFilePath(), "/tmp/x402-agent/.auto_router_key");
		process.env.X402_ROUTER_KEY_FILE = "/tmp/custom-router-key";
		assert.equal(getKeyFilePath(), "/tmp/custom-router-key");
	} finally {
		restore();
	}
});

test("keeps Auto first and lists ordinary open and metered models", () => {
	assert.equal(X402_MODELS[0]?.id, AUTO_MODEL_ID);
	assert.equal(X402_MODELS[0]?.name, DISPLAY_NAME);
	assert.equal(X402_MODELS[0]?.headers?.["X-Weave-Model-Passthrough"], undefined);
	for (const model of X402_MODELS.slice(1)) {
		assert.equal(model.headers?.["X-Weave-Model-Passthrough"], "strict", model.id);
		assert.equal(model.headers?.["X-Weave-Force-Model"], undefined);
	}
	assert.deepEqual(
		X402_MODELS.slice(1).map((model) => model.id),
		[
			"minimax/minimax-m4",
			"moonshotai/kimi-k3.1",
			"deepseek/deepseek-v4.1-flash",
			"thinkingmachines/inkling-2-small",
			"amazon/ergo-1.0",
			"z-ai/glm-5.4",
			"tencent/hy4",
			"qwen/qwen4-35b-a3b",
			"gpt-6.3-astra",
			"claude-fable-5-2",
		],
	);
});

// pi strips every image block unless the advertised entry lists "image" in
// `input`, so a text-only Auto means the router never sees a media turn and the
// has_images path cannot pick an image-capable model. Only Auto is pinned here:
// a caller who explicitly picks a text-only model keeps the placeholder. (#640)
test("Auto advertises image input so pi sends the image instead of a placeholder", () => {
	const auto = X402_MODELS.find((model) => model.id === AUTO_MODEL_ID);
	assert.ok(auto, "the 402-router provider must still offer Auto");
	assert.ok(auto.input.includes("image"), "Auto must accept images");
	assert.ok(auto.input.includes("text"), "Auto must still accept text");
});

test("restores the process environment after every test", () => {
	for (const name of ENV_NAMES) {
		assert.equal(process.env[name], ORIGINAL_ENV.get(name), name);
	}
});
