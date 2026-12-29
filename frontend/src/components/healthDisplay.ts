import type { HealthOverview } from "@/lib/api";

export type HealthStatus = "observed" | "failed" | "unknown";

export interface HealthStepView {
  id: string;
  label: string;
  status: HealthStatus;
  evidence: string;
  observedAt: string;
  command: string;
  nextAction: string;
}

export function healthSteps(overview: HealthOverview): HealthStepView[] {
  return overview.steps.map(step => ({
    id: step.id,
    label: step.label,
    status: step.status === "observed" || step.status === "failed" ? step.status : "unknown",
    evidence: step.evidence ?? "",
    observedAt: step.observed_at ?? "",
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
  const { status, operations } = overview.outcomes;
  if (status !== "ok") return status === "unavailable" ? "Evidence unavailable" : "Unknown";
  if (operations === 0) return "No recorded traffic";
  const answered = Math.round((overview.outcomes.answered / operations) * 100);
  return `${answered}% answered`;
}

export function filterHealthModels(
  overview: HealthOverview,
  query: string,
  provider: string,
  connectedOnly: boolean,
): HealthOverview["catalog"]["models"] {
  const needle = query.trim().toLowerCase();
  const connected = new Set(overview.catalog.connected_providers);
  return overview.catalog.models.filter(model => {
    if (provider && !model.providers.includes(provider)) return false;
    if (connectedOnly && !model.providers.some(p => connected.has(p))) return false;
    if (!needle) return true;
    return (
      model.model.toLowerCase().includes(needle) ||
      model.bindings.some(b => b.upstream_id.toLowerCase().includes(needle))
    );
  });
}

export function healthProviders(overview: HealthOverview): string[] {
  return [...overview.catalog.catalog_providers].sort();
}

export function formatUtc(iso: string): string {
  return `${iso.slice(0, 16).replace("T", " ")} UTC`;
}
