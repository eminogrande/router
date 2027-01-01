import type { HealthOutcomeBreakdown, HealthOverview } from "@/lib/api";

export type HealthStatus = "observed" | "failed" | "unknown";

export interface HealthStepView {
  id: string;
  label: string;
  status: HealthStatus;
  /** The checklist report's exact word; empty without a report. */
  state: string;
  /** The current blocker the report names for this step. */
  reason: string;
  ageHours: number | null;
  nextAction: string;
  /** Relative in-repo runbook path for this step; empty when absent. */
  runbookUrl: string;
}

const CHECKLIST_STATES = ["pass", "review", "failed", "missing", "stale"];

function list<T>(value: T[] | null | undefined): T[] {
  return Array.isArray(value) ? value : [];
}

export function releaseLabel(overview: HealthOverview): string {
  const display = overview.release?.display?.trim();
  if (!display || display.toLowerCase() === "unknown") return "Unknown";
  return display;
}

function trustedStatus(status: string | undefined): HealthStatus {
  return status === "observed" || status === "failed" ? status : "unknown";
}

function statusForState(state: string): HealthStatus {
  if (state === "pass") return "observed";
  if (state === "failed") return "failed";
  return "unknown";
}

export function healthSteps(overview: HealthOverview): HealthStepView[] {
  return list(overview.steps).map(step => {
    const reported = typeof step.state === "string" ? step.state : "";
    const known = CHECKLIST_STATES.includes(reported);
    const state = known ? reported : "";
    // A state word this build does not know is never trusted, even when the
    // response also says observed. Only a response without any state (an older
    // build) falls back to its own status.
    const status =
      reported !== "" ? (known ? statusForState(state) : "unknown") : trustedStatus(step.status);
    return {
      id: step.id,
      label: step.label,
      status,
      state,
      reason: step.reason ?? "",
      ageHours: typeof step.age_hours === "number" ? step.age_hours : null,
      nextAction: step.next_action ?? "",
      runbookUrl: step.runbook_url ?? "",
    };
  });
}

export function refreshChecklistLabel(overview: HealthOverview): string {
  const checklist = overview.refresh_checklist;
  if (!checklist || checklist.status === "unknown") return "No checklist report read";
  if (checklist.status !== "ok") return "Checklist report unreadable";
  const overall = CHECKLIST_STATES.includes(checklist.overall ?? "")
    ? (checklist.overall as string)
    : "unknown";
  return `Checklist report of ${checklist.as_of || "unknown time"}: overall ${overall}`;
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
  plan = "",
): HealthOverview["catalog"]["models"] {
  const needle = query.trim().toLowerCase();
  return list(overview.catalog?.models).filter(model => {
    const matchesModel = model.model.toLowerCase().includes(needle);
    if (!provider && !connectedOnly && !plan && matchesModel) return true;
    return list(model.bindings).some(
      binding =>
        (!connectedOnly || binding.configured) &&
        (!provider || binding.provider === provider) &&
        (!plan || binding.plan === plan) &&
        (matchesModel || binding.upstream_id.toLowerCase().includes(needle)),
    );
  });
}

/** Readable endpoint-plan label; absent or unrecognized evidence reads unknown. */
export function endpointPlanLabel(plan: string | undefined): string {
  if (plan === "included_subscription") return "included";
  if (plan === "metered") return "metered";
  return "plan unknown";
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

export interface ServedProviderRow {
  provider: string;
  requests: number;
  /** Share of attributed served requests, never of configured providers. */
  share: number | null;
}

export interface ServedByProviderView {
  /** `unknown` when no attribution was read; `empty` when none was served. */
  status: "ok" | "empty" | "unknown";
  sampleSize: number | null;
  /** Answered user requests the read did not attribute to a provider. */
  unattributed: number | null;
  providers: ServedProviderRow[];
  windowLabel: string;
  /** Configured providers with no served request recorded in this window. */
  configuredWithoutServed: string[];
}

/**
 * The provider served summary keeps the serving provider (the attempt that
 * actually served) apart from the configured provider set. Missing
 * attribution is `unknown`, never a zero; zero served requests is `empty`.
 */
export function servedByProvider(overview: HealthOverview): ServedByProviderView {
  const outcomes = overview.outcomes;
  const from = outcomes?.from ? formatUtc(outcomes.from) : "unknown";
  const to = outcomes?.to ? formatUtc(outcomes.to) : "unknown";
  const windowLabel = `${from} to ${to}`;
  const configured = list(overview.catalog?.configured_providers);
  const unknown: ServedByProviderView = {
    status: "unknown",
    sampleSize: null,
    unattributed: null,
    providers: [],
    windowLabel,
    configuredWithoutServed: [],
  };
  if (outcomes?.status !== "ok") return unknown;
  const served = outcomes.served_by_provider;
  if (!served || typeof served.sample_size !== "number") return unknown;
  if (!Number.isFinite(served.sample_size) || served.sample_size < 0) return unknown;
  const entries = list(served.providers).filter(entry => entry.requests > 0);
  const sampleSize = served.sample_size;
  const entryTotal = entries.reduce((sum, entry) => sum + entry.requests, 0);
  const servedNames = new Set(entries.map(entry => entry.provider));
  const configuredWithoutServed = configured.filter(provider => !servedNames.has(provider)).sort();
  if (sampleSize === 0) {
    return {
      status: "empty",
      sampleSize: 0,
      unattributed: 0,
      providers: [],
      windowLabel,
      configuredWithoutServed: configured.slice().sort(),
    };
  }
  // A non-zero sample whose rows do not add up is not a partial success: the
  // attribution is unknown rather than a share that silently omits requests.
  if (entries.length === 0 || entryTotal !== sampleSize) return unknown;
  const answered = outcomes.user_requests?.answered;
  const unattributed = typeof answered === "number" ? Math.max(0, answered - sampleSize) : null;
  const providers = entries
    .map(entry => ({
      provider: entry.provider,
      requests: entry.requests,
      share: entry.requests / sampleSize,
    }))
    .sort((a, b) => b.requests - a.requests || a.provider.localeCompare(b.provider));
  return {
    status: "ok",
    sampleSize,
    unattributed,
    providers,
    windowLabel,
    configuredWithoutServed: configuredWithoutServed.filter(provider => provider.length > 0),
  };
}

export function servedProviderShareLabel(row: ServedProviderRow): string {
  if (row.share == null) return "Unknown";
  return `${Math.round(row.share * 100)}%`;
}
