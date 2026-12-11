// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for X402 Router.
/** Authoritative route attribution from X-Router-* response headers. */

import type { ExtensionAPI, ExtensionContext, SessionEntry } from "@earendil-works/pi-coding-agent";
import {
	isSubagent,
	PROVIDER_NAME,
	ROUTED_CONTEXT_WINDOW_HEADER,
	ROUTED_MODEL_HEADER,
	ROUTED_MODEL_STDERR_PREFIX,
	ROUTED_PROVIDER_HEADER,
	ROUTER_DECISION_HEADER,
} from "./config.js";
import { parseRoutedContextWindow } from "./context-window.js";
import { registerX402 } from "./provider.js";
import { clearRouterStatus, updateRouterStatus, type RouteAttribution } from "./ui.js";

export const ROUTE_ENTRY_TYPE = "x402-router-route";

function headerValue(value: string | undefined, maxLength: number): string | undefined {
	const clean = value?.trim();
	if (!clean || /[\x00-\x1f\x7f]/.test(clean)) return undefined;
	return clean.slice(0, maxLength);
}

export function isRouteAttribution(value: unknown): value is RouteAttribution {
	if (!value || typeof value !== "object" || Array.isArray(value)) return false;
	const route = value as Record<string, unknown>;
	return typeof route.model === "string" && route.model.length > 0 &&
		(route.provider === undefined || typeof route.provider === "string") &&
		(route.decision === undefined || typeof route.decision === "string");
}

function restoredRoute(entries: readonly SessionEntry[]): RouteAttribution | undefined {
	for (let index = entries.length - 1; index >= 0; index--) {
		const entry = entries[index];
		if (entry?.type === "custom" && entry.customType === ROUTE_ENTRY_TYPE && isRouteAttribution(entry.data)) {
			return { model: entry.data.model, ...(entry.data.provider ? { provider: entry.data.provider } : {}), ...(entry.data.decision ? { decision: entry.data.decision } : {}) };
		}
	}
	return undefined;
}

export function registerRoutedModel(pi: ExtensionAPI): void {
	let route: RouteAttribution | undefined;
	let pendingRoutes: RouteAttribution[] = [];
	let lastNotifiedModel: string | undefined;

	const refresh = (ctx: ExtensionContext) => {
		if (!isSubagent()) updateRouterStatus(ctx, route);
	};
	const restore = (ctx: ExtensionContext) => {
		route = restoredRoute(ctx.sessionManager.getBranch());
		pendingRoutes = [];
		lastNotifiedModel = undefined;
	};

	pi.on("session_start", (_event, ctx: ExtensionContext) => {
		restore(ctx);
		refresh(ctx);
	});

	pi.on("model_select", (_event, ctx: ExtensionContext) => {
		registerX402(pi);
		route = undefined;
		pendingRoutes = [];
		refresh(ctx);
	});

	pi.on("after_provider_response", (event, ctx: ExtensionContext) => {
		if (event.status < 200 || event.status >= 300 || ctx.model?.provider !== PROVIDER_NAME) return;
		const model = headerValue(event.headers?.[ROUTED_MODEL_HEADER], 160);
		if (!model) return;

		const contextWindow = parseRoutedContextWindow(event.headers?.[ROUTED_CONTEXT_WINDOW_HEADER]);
		if (contextWindow) registerX402(pi, { modelId: ctx.model.id, contextWindow });

		const next: RouteAttribution = {
			model,
			...(headerValue(event.headers?.[ROUTED_PROVIDER_HEADER], 80) ? { provider: headerValue(event.headers[ROUTED_PROVIDER_HEADER], 80) } : {}),
			...(headerValue(event.headers?.[ROUTER_DECISION_HEADER], 120) ? { decision: headerValue(event.headers[ROUTER_DECISION_HEADER], 120) } : {}),
		};

		if (isSubagent()) {
			if (next.model !== lastNotifiedModel) {
				process.stderr.write(`${ROUTED_MODEL_STDERR_PREFIX} ${next.model}\n`);
				lastNotifiedModel = next.model;
			}
			return;
		}

		pendingRoutes.push(next);
		route = next;
		refresh(ctx);
		if (next.model !== lastNotifiedModel) {
			ctx.ui.notify(`X402 Router routed to ${next.model}`, "info");
			lastNotifiedModel = next.model;
		}
	});

	pi.on("turn_end", (event, ctx: ExtensionContext) => {
		if (isSubagent() || event.message.role !== "assistant") return;
		const pending = pendingRoutes.shift();
		if (pending && ctx.sessionManager.getSessionId()) pi.appendEntry(ROUTE_ENTRY_TYPE, pending);
	});

	pi.on("session_tree", (_event, ctx: ExtensionContext) => {
		registerX402(pi);
		restore(ctx);
		refresh(ctx);
	});

	pi.on("session_shutdown", (_event, ctx: ExtensionContext) => {
		pendingRoutes = [];
		if (!isSubagent()) clearRouterStatus(ctx);
	});
}
