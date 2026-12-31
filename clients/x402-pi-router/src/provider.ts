// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for 402 Router.
/** Provider registration and bearer authentication for 402 Router. */

import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import {
	DISPLAY_NAME,
	getRole,
	getRouterBaseUrl,
	isSubagent,
	PROVIDER_NAME,
	providerHeaders,
	resolveRouterKey,
	X402_MODELS,
} from "./config.js";

export interface ContextWindowOverride {
	modelId: string;
	contextWindow: number;
}

function modelsForContextWindow(override?: ContextWindowOverride) {
	if (!override) return X402_MODELS;
	return X402_MODELS.map((model) =>
		model.id === override.modelId ? { ...model, contextWindow: override.contextWindow } : model,
	);
}

export function registerX402(pi: ExtensionAPI, contextWindowOverride?: ContextWindowOverride): boolean {
	const key = resolveRouterKey();
	if (!key) {
		if (isSubagent()) {
			throw new Error("402 Router: no key found (set X402_ROUTER_KEY or use ~/.pi/agent/.auto_router_key).");
		}
		return false;
	}

	pi.registerProvider(PROVIDER_NAME, {
		name: DISPLAY_NAME,
		baseUrl: getRouterBaseUrl(),
		apiKey: key,
		api: "anthropic-messages",
		// Pi turns the resolved key into Authorization: Bearer <key>. Both
		// nuri_sk_* and rk_* values pass through without inspection or logging.
		authHeader: true,
		headers: providerHeaders(getRole(), key),
		models: modelsForContextWindow(contextWindowOverride),
	});
	return true;
}
