// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for 402 Router.
/** 402 Router: routed models, sticky sessions, subagents, LSP, and compaction. */

import { fileURLToPath } from "node:url";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { registerCapacityWait } from "./capacity-wait.js";
import { registerCompaction } from "./compaction.js";
import { isSubagent } from "./config.js";
import { registerDefaultModel } from "./default-model.js";
import { registerDispatch } from "./dispatch.js";
import { registerLsp } from "./lsp.js";
import { registerMetadata } from "./metadata.js";
import { registerX402 } from "./provider.js";
import { registerRoutedModel } from "./routed-model.js";
import { registerSafety } from "./safety.js";

const SELF_PATH = fileURLToPath(import.meta.url);

export default function (pi: ExtensionAPI): void {
	registerX402(pi);
	pi.on("session_start", () => {
		registerX402(pi);
	});
	registerDefaultModel(pi);
	registerMetadata(pi);
	registerRoutedModel(pi);
	registerCompaction(pi);
	registerCapacityWait(pi);
	if (process.env.X402_NO_SAFETY !== "1") registerSafety(pi);

	const lspBroker = process.env.X402_PI_NO_LSP === "1" ? undefined : registerLsp(pi);
	// Dispatched children load this file too, but cannot spawn grandchildren.
	if (!isSubagent()) registerDispatch(pi, SELF_PATH, lspBroker);
}
