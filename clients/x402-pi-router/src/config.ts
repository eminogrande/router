// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for 402 Router.
/** Shared 402 Router configuration. Secret values are never logged. */

import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import type { ProviderModelConfig } from "@earendil-works/pi-coding-agent";

export const PROVIDER_NAME = "402-router";
export const DISPLAY_NAME = "402 Router";
export const DEFAULT_ROUTER_BASE_URL = "https://auto.paymentrequired.com";
export const AUTO_MODEL_ID = "auto";

export type Role = "main" | "subagent";

export function isSubagent(): boolean {
	return process.env.X402_PI_SUBAGENT === "1";
}

export function getRole(): Role {
	return isSubagent() ? "subagent" : "main";
}

function numEnv(name: string, fallback: number): number {
	const raw = process.env[name];
	if (raw === undefined || raw.trim() === "") return fallback;
	const value = Number(raw);
	return Number.isFinite(value) ? value : fallback;
}

/**
 * Anthropic's SDK appends /v1/messages, so the configured URL stays at the root.
 * The pi-written 402-router provider block is the next source of truth, then the
 * hosted default.
 */
export function getRouterBaseUrl(): string {
	const block = readProviderBlock();
	return (
		process.env.X402_ROUTER_URL?.trim() ||
		cleanUrl(block.baseUrl) ||
		DEFAULT_ROUTER_BASE_URL
	)
		.replace(/\/v1\/?$/, "")
		.replace(/\/+$/, "");
}

interface ProviderBlock {
	baseUrl?: string;
	apiKey?: string;
	headers?: Record<string, string>;
}

let cachedProviderBlock: { path: string; block: ProviderBlock } | undefined;

/**
 * Read the pi-written `402-router` provider block from models.json (cached per
 * path). The extension binds to that provider, so the block is the install-time
 * source of truth for the router URL and key; env vars still win, and a later
 * install is picked up because an empty read is not cached.
 */
function readProviderBlock(): ProviderBlock {
	const file = path.join(getAgentDir(), "models.json");
	if (cachedProviderBlock?.path === file) return cachedProviderBlock.block;
	let result: ProviderBlock = {};
	try {
		const raw = fs.readFileSync(file, "utf-8");
		const parsed = JSON.parse(raw) as { providers?: Record<string, ProviderBlock> };
		result = parsed.providers?.[PROVIDER_NAME] ?? {};
	} catch {
		/* no models.json — fall through to env/defaults */
	}
	if (result.baseUrl || result.apiKey || result.headers) cachedProviderBlock = { path: file, block: result };
	return result;
}

function cleanUrl(value: unknown): string | undefined {
	if (typeof value !== "string") return undefined;
	const url = value.trim();
	return url ? url : undefined;
}

export function getAgentDir(): string {
	const env = process.env.PI_CODING_AGENT_DIR?.trim();
	if (env) return env.startsWith("~/") ? path.join(os.homedir(), env.slice(2)) : env;
	return path.join(os.homedir(), ".pi", "agent");
}

export function getKeyFilePath(): string {
	return process.env.X402_ROUTER_KEY_FILE?.trim() || path.join(getAgentDir(), ".auto_router_key");
}

export function getLspPrefsPath(): string {
	return path.join(getAgentDir(), ".x402_lsp.json");
}

function cleanKey(value: unknown): string | undefined {
	if (typeof value !== "string") return undefined;
	const key = value.trim();
	return key && !/\s/.test(key) ? key : undefined;
}

/**
 * Resolve X402_ROUTER_KEY, then the owner-only .auto_router_key file, then the
 * key already in the pi-written 402-router provider block. The block carries
 * the key both as apiKey and as X-Weave-Router-Key; either is a valid Nuri
 * credential, and reusing it avoids a second copy of the secret on disk.
 * Header names are matched case-insensitively, as HTTP header names are.
 */
export function resolveRouterKey(): string | undefined {
	const envKey = cleanKey(process.env.X402_ROUTER_KEY);
	if (envKey) return envKey;
	const keyFile = getKeyFilePath();
	try {
		// The extension only reads this file; tightening its mode protects the key
		// without creating directories or writing secret material.
		fs.chmodSync(keyFile, 0o600);
		const fileKey = cleanKey(fs.readFileSync(keyFile, "utf8"));
		if (fileKey) return fileKey;
	} catch {
		/* no key file — fall through to the models.json provider block */
	}
	const block = readProviderBlock();
	const blockHeaderKey = Object.entries(block.headers ?? {}).find(([name]) => name.toLowerCase() === "x-weave-router-key")?.[1];
	return cleanKey(block.apiKey) ?? cleanKey(blockHeaderKey);
}

/** Static headers plus the resolved router key. Pi adds Authorization: Bearer from apiKey. */
export function providerHeaders(role: Role, key?: string): Record<string, string> {
	const headers: Record<string, string> = {
		"X-App": role === "subagent" ? "pi-subagent" : "pi",
		// Inherited router wire protocol: the persistent X402 status replaces the badge.
		"X-Weave-Routing-Marker": "off",
	};
	// Pin the resolved key so it overrides any stale X-Weave-Router-Key in the
	// models.json provider block: Pi merges extension headers over that block, so
	// the router-key header and the bearer credential stay one consistent key.
	// Without a resolved key, emit no router-key header rather than an empty one.
	const resolved = cleanKey(key);
	if (resolved) headers["X-Weave-Router-Key"] = resolved;
	return headers;
}

interface ModelSpec {
	id: string;
	name: string;
	contextWindow: number;
	maxTokens?: number;
	reasoning?: boolean;
	inputCost: number;
	outputCost: number;
}

// Keep these IDs synchronized with config/nuri-models.yaml. Optional pool
// members are included for explicit selection; auto uses the server's enabled set.
const MODEL_SPECS: ModelSpec[] = [
	{ id: "minimax/minimax-m4", name: "MiniMax M4", contextWindow: 1_000_000, maxTokens: 131_072, inputCost: 0.05, outputCost: 0.05 },
	{ id: "moonshotai/kimi-k3.1", name: "Kimi K3.1 Pro", contextWindow: 1_048_576, inputCost: 0.1, outputCost: 0.1 },
	{ id: "deepseek/deepseek-v4.1-flash", name: "DeepSeek V4.1 Flash", contextWindow: 1_048_576, inputCost: 0.01, outputCost: 0.01 },
	{ id: "thinkingmachines/inkling-2-small", name: "Inkling 2 Small", contextWindow: 262_144, inputCost: 0.3, outputCost: 0.9 },
	{ id: "amazon/ergo-1.0", name: "Ergo 1.0", contextWindow: 1_048_576, inputCost: 0.5, outputCost: 1.5 },
	{ id: "z-ai/glm-5.4", name: "GLM-5.4", contextWindow: 1_048_576, inputCost: 1, outputCost: 3.2 },
	{ id: "tencent/hy4", name: "HY4", contextWindow: 1_048_576, inputCost: 0.4, outputCost: 1.2 },
	{ id: "qwen/qwen4-35b-a3b", name: "Qwen4 35B-A3B", contextWindow: 262_144, inputCost: 0.15, outputCost: 0.6 },
	{ id: "gpt-6.3-astra", name: "GPT-6.3 Astra (Codex)", contextWindow: 1_050_000, reasoning: true, inputCost: 8, outputCost: 40 },
	{ id: "claude-fable-5-2", name: "Claude Fable 5.2", contextWindow: 1_000_000, reasoning: true, inputCost: 0.524139, outputCost: 0.524139 },
];

function providerModel(spec: ModelSpec): ProviderModelConfig {
	return {
		id: spec.id,
		name: spec.name,
		headers: { "X-Weave-Model-Passthrough": "strict" },
		reasoning: spec.reasoning ?? false,
		input: ["text"],
		cost: { input: spec.inputCost, output: spec.outputCost, cacheRead: 0, cacheWrite: 0 },
		contextWindow: spec.contextWindow,
		maxTokens: spec.maxTokens ?? 64_000,
	};
}

export const X402_MODELS: ProviderModelConfig[] = [
	{
		id: AUTO_MODEL_ID,
		name: DISPLAY_NAME,
		reasoning: true,
		input: ["text", "image"],
		cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
		contextWindow: 1_000_000,
		maxTokens: 64_000,
	},
	...MODEL_SPECS.map(providerModel),
];

export const ROUTED_MODEL_HEADER = "x-router-model";
export const ROUTED_PROVIDER_HEADER = "x-router-provider";
export const ROUTER_DECISION_HEADER = "x-router-decision";
export const ROUTED_CONTEXT_WINDOW_HEADER = "x-router-context-window";
export const ROUTED_MODEL_STDERR_PREFIX = "x402-routed-model:";

export const DISPATCH_CONCURRENCY = Math.max(1, numEnv("X402_PI_DISPATCH_CONCURRENCY", 4));
export const MAX_SUBAGENTS = 8;
export const SUBAGENT_TIMEOUT_MS = Math.max(1000, numEnv("X402_PI_SUBAGENT_TIMEOUT_MS", 600_000));
export const DEFAULT_READONLY_TOOLS = ["read", "grep", "find", "ls"];
export const DANGEROUS_SUBAGENT_TOOLS = new Set(["bash", "edit", "write", "patch", "multiedit", "apply_patch"]);

export const LSP_IDLE_MS = Math.max(10_000, numEnv("X402_PI_LSP_IDLE_MS", 300_000));
export const LSP_REQUEST_TIMEOUT_MS = Math.max(1000, numEnv("X402_PI_LSP_REQUEST_TIMEOUT_MS", 15_000));
export const LSP_WARMUP_TIMEOUT_MS = Math.max(5000, numEnv("X402_PI_LSP_WARMUP_TIMEOUT_MS", 60_000));
export const LSP_DIAGNOSTICS_WAIT_MS = Math.max(500, numEnv("X402_PI_LSP_DIAGNOSTICS_WAIT_MS", 3000));
export const LSP_MAX_SERVERS = Math.max(1, numEnv("X402_PI_LSP_MAX_SERVERS", 4));
export const LSP_MAX_REFERENCES = Math.max(1, numEnv("X402_PI_LSP_MAX_REFERENCES", 100));
export const LSP_BROKER_ENV = "X402_PI_LSP_BROKER";
export const LSP_BROKER_TOKEN_ENV = "X402_PI_LSP_BROKER_TOKEN";
