import type { HealthOverview } from "@/lib/api";

export type HealthStatus = "observed" | "failed" | "unknown";

export interface HealthStepView {
  id: string;
  label: string;
  status: HealthStatus;
  command: string;
  nextAction: string;
}

function list<T>(value: T[] | null | undefined): T[] {
  return Array.isArray(value) ? value : [];
}

export function releaseLabel(overview: HealthOverview): string {
  const display = overview.release?.display?.trim();
  if (!display || display.toLowerCase() === "unknown") return "Unknown";
  return display;
}

export function healthSteps(overview: HealthOverview): HealthStepView[] {
  return list(overview.steps).map(step => ({
    id: step.id,
    label: step.label,
    status: step.status === "observed" || step.status === "failed" ? step.status : "unknown",
    command: step.command ?? "",
    nextAction: step.next_action ?? "",
  }));
}

export function readinessLabel(status: string): string {
  if (status === "ready") return "Ready";
  if (status === "not_ready") return "Not ready";
  return "Unknown";
}

export function outcomesLabel(overview: HealthOverview): string {
  const { status, recorded_operations } = overview.outcomes;
  if (status !== "ok") return status === "unavailable" ? "Evidence unavailable" : "Unknown";
  if (recorded_operations === 0) return "No recorded operations";
  const answered = Math.round((overview.outcomes.answered / recorded_operations) * 100);
  return `${answered}% answered`;
}

export function endpointsLabel(overview: HealthOverview): string {
  if (overview.endpoints?.status !== "ok") return "Unknown";
  return `${overview.endpoints.configured} configured`;
}

// Connected-only keeps a model only when one configured binding matches both the
// selected provider and the searched model or wire id.
export function filterHealthModels(
  overview: HealthOverview,
  query: string,
  provider: string,
  connectedOnly: boolean,
): HealthOverview["catalog"]["models"] {
  const needle = query.trim().toLowerCase();
  const searched = (model: HealthOverview["catalog"]["models"][number], wireID: string) =>
    !needle || model.model.toLowerCase().includes(needle) || wireID.toLowerCase().includes(needle);
  return list(overview.catalog?.models).filter(model => {
    const bindings = list(model.bindings);
    if (connectedOnly) {
      return bindings.some(
        binding =>
          binding.configured &&
          (!provider || binding.provider === provider) &&
          searched(model, binding.upstream_id),
      );
    }
    if (provider && !list(model.providers).includes(provider)) return false;
    return searched(model, "") || bindings.some(b => searched(model, b.upstream_id));
  });
}

export function healthProviders(overview: HealthOverview): string[] {
  return [
    ...new Set([
      ...list(overview.catalog?.catalog_providers),
      ...list(overview.catalog?.configured_providers),
    ]),
  ].sort();
}

export function formatUtc(iso: string): string {
  return `${iso.slice(0, 16).replace("T", " ")} UTC`;
}
