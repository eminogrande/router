import type { HealthOutcomeBreakdown, HealthOverview } from "@/lib/api";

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

function userRequests(outcomes: HealthOverview["outcomes"]): HealthOutcomeBreakdown | null {
  return outcomes.user_requests ?? null;
}

function ancillaryOperations(outcomes: HealthOverview["outcomes"]): HealthOutcomeBreakdown | null {
  return outcomes.ancillary_operations ?? null;
}

export function outcomesEvidenceLabel(status: string): string {
  return status === "unavailable" ? "Evidence unavailable" : "Unknown";
}

export function outcomesLabel(overview: HealthOverview): string {
  const { status, recorded_operations } = overview.outcomes;
  if (status !== "ok") return outcomesEvidenceLabel(status);
  const requests = userRequests(overview.outcomes);
  if (requests !== null) {
    if (requests.recorded === 0) return "No recorded user requests";
    const answered = Math.round((requests.answered / requests.recorded) * 100);
    return `${answered}% answered`;
  }
  if (recorded_operations === 0) return "No recorded operations";
  const answered = Math.round((overview.outcomes.answered / recorded_operations) * 100);
  return `${answered}% answered`;
}

export function recordedOperationsSummary(overview: HealthOverview): string {
  const outcomes = overview.outcomes;
  if (outcomes.status !== "ok") return outcomesEvidenceLabel(outcomes.status);
  if (outcomes.recorded_operations === 0) return "No recorded operations";
  return `${outcomes.answered}/${outcomes.recorded_operations} answered, ${outcomes.rescued} rescued, ${outcomes.unanswered} unanswered`;
}

export function userRequestSummary(overview: HealthOverview): string {
  const outcomes = overview.outcomes;
  if (outcomes.status !== "ok") return outcomesEvidenceLabel(outcomes.status);
  const requests = userRequests(outcomes);
  if (!requests || requests.recorded === 0) return "";
  const parts = [`${requests.answered}/${requests.recorded} answered`];
  if (requests.rescued > 0) parts.push(`${requests.rescued} rescued`);
  if (requests.confirmed_exhausted > 0)
    parts.push(`${requests.confirmed_exhausted} confirmed unanswered`);
  if (requests.cancelled > 0) parts.push(`${requests.cancelled} cancelled`);
  if (requests.predispatch_failed > 0) parts.push(`${requests.predispatch_failed} pre-dispatch`);
  if (requests.incomplete > 0) parts.push(`${requests.incomplete} incomplete`);
  return parts.join(", ");
}

export function ancillaryOperationsSummary(overview: HealthOverview): string {
  const outcomes = overview.outcomes;
  if (outcomes.status !== "ok") return outcomesEvidenceLabel(outcomes.status);
  const ancillary = ancillaryOperations(outcomes);
  if (!ancillary || ancillary.recorded === 0) return "";
  const parts = [`${ancillary.answered}/${ancillary.recorded} answered`];
  if (ancillary.answered < ancillary.recorded)
    parts.push(`${ancillary.recorded - ancillary.answered} without a served attempt`);
  return parts.join(", ");
}

export function endpointsLabel(overview: HealthOverview): string {
  if (overview.endpoints?.status !== "ok") return "Unknown";
  return `${overview.endpoints.configured} configured`;
}

export function providerCoverage(overview: HealthOverview): string {
  const configured = overview.catalog.configured_providers ?? [];
  if (overview.endpoints.status !== "ok") {
    return configured.length
      ? `Configured in the environment: ${configured.join(", ")}. Saved endpoint lookup unavailable. The remaining providers are unconfirmed.`
      : "Provider configuration is unknown. Saved endpoint lookup unavailable.";
  }
  if (!configured.length) return "No provider is configured.";
  const remaining = overview.catalog.unconfigured_providers ?? [];
  const summary = remaining.length
    ? `Not configured: ${remaining.join(", ")}.`
    : "Every catalog provider is configured.";
  return `Providers configured (environment or saved endpoints): ${configured.join(", ")}. ${summary}`;
}

export function filterHealthModels(
  overview: HealthOverview,
  query: string,
  provider: string,
  connectedOnly: boolean,
): HealthOverview["catalog"]["models"] {
  const needle = query.trim().toLowerCase();
  return list(overview.catalog?.models).filter(model => {
    const matchesModel = model.model.toLowerCase().includes(needle);
    if (!provider && !connectedOnly && matchesModel) return true;
    return list(model.bindings).some(
      binding =>
        (!connectedOnly || binding.configured) &&
        (!provider || binding.provider === provider) &&
        (matchesModel || binding.upstream_id.toLowerCase().includes(needle)),
    );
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
