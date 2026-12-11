import assert from "node:assert/strict";
import test from "node:test";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { registerSafety } from "../src/safety.js";

function callBash(command: string) {
	let handler: ((event: unknown, ctx: ExtensionContext) => unknown) | undefined;
	const pi = {
		on(event: string, captured: typeof handler) {
			if (event === "tool_call") handler = captured;
		},
	} as unknown as ExtensionAPI;
	registerSafety(pi);
	assert.ok(handler);
	return handler({ toolName: "bash", input: { command } }, {} as ExtensionContext) as
		| { block?: boolean; reason?: string }
		| undefined;
}

test("blocks catastrophic shell commands with an X402-specific reason", () => {
	for (const command of [
		"rm -rf /",
		"rm -rf ~",
		"mkfs.ext4 /dev/sda",
		"dd if=/dev/zero of=/dev/sda",
		"git push --force origin main",
	]) {
		const result = callBash(command);
		assert.equal(result?.block, true, command);
		assert.match(result?.reason ?? "", /^X402 safety:/, command);
	}
});

test("allows routine commands and force-with-lease", () => {
	for (const command of [
		"rm -rf ./tmp",
		"npm test",
		"git push --force-with-lease origin main",
		"printf '/dev/sda'",
	]) {
		assert.equal(callBash(command), undefined, command);
	}
});
