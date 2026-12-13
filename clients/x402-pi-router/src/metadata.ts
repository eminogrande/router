// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for 402 Router.
/** Sticky Pi and subagent identities keep provider prompt caches warm. */

import { randomUUID } from "node:crypto";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { isSubagent } from "./config.js";

const SUBAGENT_USER_ID = `subagent:${process.env.X402_PI_SUBAGENT_ID?.trim() || randomUUID()}`;

export function registerMetadata(pi: ExtensionAPI): void {
	pi.on("before_provider_request", (event, ctx: ExtensionContext) => {
		const body = event.payload as { messages?: unknown; metadata?: { user_id?: string } } | undefined;
		if (!body || typeof body !== "object" || !Array.isArray(body.messages)) return undefined;

		const userId = isSubagent() ? SUBAGENT_USER_ID : `pi:${ctx.sessionManager.getSessionId()}`;
		if (body.metadata?.user_id === userId) return undefined;
		body.metadata = { ...(body.metadata ?? {}), user_id: userId };
		return body;
	});
}
