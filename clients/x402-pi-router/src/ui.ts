// Adapted from Workweave Inc.'s Apache-2.0 pi-router; modified for 402 Router.
import type { ExtensionContext } from "@earendil-works/pi-coding-agent";
import { AUTO_MODEL_ID, DISPLAY_NAME } from "./config.js";

const STATUS_KEY = "x402-router";

export interface RouteAttribution {
	model: string;
	provider?: string;
	decision?: string;
}

export function formatRouterStatus(route?: RouteAttribution, fallbackModel = AUTO_MODEL_ID): string {
	const details = [route?.provider, route?.decision].filter((value): value is string => Boolean(value));
	return `🧭 ${DISPLAY_NAME} · ${route?.model ?? fallbackModel}${details.length ? ` · ${details.join(" · ")}` : ""}`;
}

export function updateRouterStatus(ctx: ExtensionContext, route?: RouteAttribution): void {
	if (!ctx.hasUI) return;
	ctx.ui.setStatus(STATUS_KEY, formatRouterStatus(route, ctx.model?.id ?? AUTO_MODEL_ID));
}

export function clearRouterStatus(ctx: ExtensionContext): void {
	if (ctx.hasUI) ctx.ui.setStatus(STATUS_KEY, undefined);
}
