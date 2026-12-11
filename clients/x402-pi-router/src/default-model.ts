// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for X402 Router.
/** Select x402-router/auto for new sessions unless the launch was explicit. */

import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { AUTO_MODEL_ID, isSubagent, PROVIDER_NAME } from "./config.js";

const LAUNCH_MODEL_FLAGS = new Set(["--model", "--provider", "--models"]);

export function registerDefaultModel(pi: ExtensionAPI, argv: readonly string[] = process.argv): void {
	if (isSubagent()) return;
	pi.on("session_start", async (_event, ctx: ExtensionContext) => {
		if (ctx.model?.provider === PROVIDER_NAME || argv.some((arg) => LAUNCH_MODEL_FLAGS.has(arg))) return;
		// Resuming another provider's conversation is an explicit navigation choice.
		if (ctx.sessionManager.getBranch().some((entry) => entry.type === "message")) return;
		const auto = ctx.modelRegistry.find(PROVIDER_NAME, AUTO_MODEL_ID);
		if (auto) await pi.setModel(auto);
	});
}
