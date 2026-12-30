import assert from "node:assert/strict";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import test from "node:test";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { DEFAULT_READONLY_TOOLS } from "../src/config.js";
import { registerDispatch, resolveSubagentTools } from "../src/dispatch.js";

test("dispatch defaults to read-only tools, even when write access is requested", () => {
	assert.deepEqual(resolveSubagentTools(undefined, true, false, false), DEFAULT_READONLY_TOOLS);
	assert.deepEqual(resolveSubagentTools(undefined, false, false, false), DEFAULT_READONLY_TOOLS);
	assert.deepEqual(resolveSubagentTools(["read", "write"], false, false, false), ["read"]);
});

test("dangerous tool names are trimmed and filtered case-insensitively", () => {
	assert.deepEqual(
		resolveSubagentTools([" bash ", "WRITE", "grep", "", "edit"], true, false, true),
		["grep", "lsp"],
	);
	assert.deepEqual(resolveSubagentTools(["bash", "write"], true, false, false), DEFAULT_READONLY_TOOLS);
});

test("explicit opt-in permits write and exec tools without adding grandchildren", () => {
	assert.equal(resolveSubagentTools(undefined, false, true, false), undefined);
	assert.deepEqual(resolveSubagentTools(["read", "bash", "write"], false, true, false), ["read", "bash", "write"]);
});

test("a warm LSP broker is added once without weakening the tool gate", () => {
	assert.deepEqual(resolveSubagentTools(["read", "lsp"], true, false, true), ["read", "lsp"]);
	assert.deepEqual(resolveSubagentTools(["read"], true, false, true), ["read", "lsp"]);
});

test("dispatch reports missing authentication without exposing key material", async (t) => {
	const dir = fs.mkdtempSync(path.join(os.tmpdir(), "x402-dispatch-test-"));
	const names = ["X402_ROUTER_KEY", "X402_ROUTER_KEY_FILE", "PI_CODING_AGENT_DIR"] as const;
	const saved = new Map<string, string | undefined>(names.map((name) => [name, process.env[name]]));
	t.after(() => {
		for (const name of names) {
			const value = saved.get(name);
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
		fs.rmSync(dir, { recursive: true, force: true });
	});
	delete process.env.X402_ROUTER_KEY;
	process.env.X402_ROUTER_KEY_FILE = path.join(dir, "missing");
	// Keep the child process off the machine's real models.json too.
	process.env.PI_CODING_AGENT_DIR = dir;

	let tool: { execute: Function } | undefined;
	const pi = {
		registerTool(definition: { name: string; execute: Function }) {
			if (definition.name === "dispatch") tool = definition;
		},
	} as unknown as ExtensionAPI;
	registerDispatch(pi, path.join(dir, "index.ts"));
	assert.ok(tool);
	const result = (await tool.execute("call-1", { tasks: [{ prompt: "inspect" }] }, undefined, undefined, { cwd: dir })) as {
		isError?: boolean;
		content: Array<{ text: string }>;
	};
	assert.equal(result.isError, true);
	assert.match(result.content[0]!.text, /no key/);
	assert.doesNotMatch(result.content[0]!.text, /nuri_sk_[a-z0-9]/i);
});
