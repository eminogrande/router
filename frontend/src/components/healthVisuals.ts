import type {
  HealthOutcomeBreakdown,
  HealthOverview,
  RoutingDistributionResponse,
} from "@/lib/api";

import { formatUtc } from "./healthDisplay";

/**
 * One tone for every status surface on the Health page. `unknown` is a first
 * class state: missing or stale evidence never renders as healthy.
 */
export type HealthTone = "ok" | "warn" | "danger" | "unknown";

/** A policy refresh older than this is reported as stale, never as healthy. */
export const POLICY_REFRESH_STALE_HOURS = 24;

export interface StatusCard {
  detail: string;
  id: "reliability" | "unserved" | "rescues" | "refresh";
  label: string;
  tone: HealthTone;
  value: string;
}

export interface CatalogFoldingRow {
  detail: string;
  id: string;
  label: string;
  tone: HealthTone;
  value: number;
}

export interface DistributionShare {
  model: string;
  share: number;
}

export interface DistributionSegment {
  /** The quality-bias dial position the run of identical projections starts at. */
  fromBias: number;
  /** The largest single-model share projected anywhere in the run. */
  maxShare: number;
  shares: DistributionShare[];
  /** The quality-bias dial position the run ends at. */
  toBias: number;
}

export interface CollapseGauge {
  detail: string;
  headline: string;
  /** The model with the largest projected share, or null without evidence. */
  model: string | null;
  /** Null when no distribution point was read; never a stand-in zero. */
  maxShare: number | null;
  /** The dial position where the largest share was projected. */
  qualityBias: number | null;
  status: "ok" | "collapse" | "unknown";
  /** The cap the response reported, or null when it reported no usable one. */
  threshold: number | null;
}

export interface HealthAnomaly {
  detail: string;
  id: string;
  title: string;
  tone: HealthTone;
}

function list<T>(value: T[] | null | undefined): T[] {
  return Array.isArray(value) ? value : [];
}

function requests(outcomes: HealthOverview["outcomes"]): HealthOutcomeBreakdown | null {
  return outcomes?.user_requests ?? null;
}

function ancillary(outcomes: HealthOverview["outcomes"]): HealthOutcomeBreakdown | null {
  return outcomes?.ancillary_operations ?? null;
}

function percent(part: number, whole: number): string {
  if (whole <= 0) return "Unknown";
  return `${Math.round((part / whole) * 100)}% answered`;
}

function hourAge(stamp: string, asOf: string): number | null {
  const then = Date.parse(stamp);
  const now = Date.parse(asOf);
  if (Number.isNaN(then) || Number.isNaN(now)) return null;
  return (now - then) / 3_600_000;
}

/** Zero recorded evidence is `unknown`, never a green zero. */
function hasTraffic(overview: HealthOverview): boolean {
  const counted = requests(overview.outcomes);
  if (counted) return counted.recorded > 0;
  return overview.outcomes.recorded_operations > 0;
}

function reliabilityCard(overview: HealthOverview): StatusCard {
  const outcomes = overview.outcomes;
  const base = { id: "reliability", label: "Serving reliability (24 h)" } as const;
  if (outcomes.status !== "ok") {
    return {
      ...base,
      detail:
        outcomes.status === "unavailable"
          ? "The attempt store is configured but the read failed. No request count is shown."
          : "No outcome evidence in this process. The dashboard is not the cause.",
      tone: "unknown",
      value: outcomes.status === "unavailable" ? "Unknown" : "Unknown",
    };
  }
  if (!hasTraffic(overview)) {
    return {
      ...base,
      detail: "No recorded traffic in the window. An idle router is not a proven outage.",
      tone: "unknown",
      value: "No traffic",
    };
  }
  const counted = requests(outcomes);
  if (counted) {
    const value = percent(counted.answered, counted.recorded);
    if (counted.confirmed_exhausted > 0 || counted.answered === 0) {
      return {
        ...base,
        detail: `${counted.confirmed_exhausted} request(s) exhausted every callable route.`,
        tone: "danger",
        value,
      };
    }
    if (counted.rescued > 0 || counted.incomplete > 0 || counted.predispatch_failed > 0) {
      return {
        ...base,
        detail: `${counted.rescued} rescued, ${counted.incomplete} incomplete, ${counted.predispatch_failed} pre-dispatch.`,
        tone: "warn",
        value,
      };
    }
    return {
      ...base,
      detail: "Every recorded user-facing request was answered without a rescue.",
      tone: "ok",
      value,
    };
  }
  // An older response without request evidence: only the operation totals exist,
  // and they cannot tell exhaustion from an unclassifiable attempt.
  return {
    ...base,
    detail: `${outcomes.unanswered} recorded operation(s) were served by no attempt.`,
    tone: outcomes.unanswered > 0 ? "warn" : "ok",
    value: percent(outcomes.answered, outcomes.recorded_operations),
  };
}

function unservedCard(overview: HealthOverview): StatusCard {
  const outcomes = overview.outcomes;
  const base = { id: "unserved", label: "Unserved operations (24 h)" } as const;
  if (outcomes.status !== "ok") {
    return {
      ...base,
      detail: "No operation-level evidence was read, so no count is shown.",
      tone: "unknown",
      value: "Unknown",
    };
  }
  if (!hasTraffic(overview)) {
    return {
      ...base,
      detail: "No recorded traffic in the window.",
      tone: "unknown",
      value: "No traffic",
    };
  }
  const unanswered = outcomes.unanswered;
  return {
    ...base,
    detail:
      unanswered > 0
        ? "A recorded operation reached no serving attempt. Counted per operation, not per request."
        : "Every recorded operation was served by at least one attempt.",
    tone: unanswered > 0 ? "danger" : "ok",
    value: String(unanswered),
  };
}

function rescuesCard(overview: HealthOverview): StatusCard {
  const outcomes = overview.outcomes;
  const base = { id: "rescues", label: "Active rescues (24 h)" } as const;
  if (outcomes.status !== "ok") {
    return {
      ...base,
      detail: "No rescue evidence was read, so no count is shown.",
      tone: "unknown",
      value: "Unknown",
    };
  }
  if (!hasTraffic(overview)) {
    return {
      ...base,
      detail: "No recorded traffic in the window.",
      tone: "unknown",
      value: "No traffic",
    };
  }
  const counted = requests(outcomes);
  const rescued = counted ? counted.rescued : outcomes.rescued;
  return {
    ...base,
    detail:
      rescued > 0
        ? "A failed attempt preceded the served attempt, so the route walk rescued the turn."
        : "No turn needed a rescue: the first serving attempt answered.",
    tone: rescued > 0 ? "warn" : "ok",
    value: String(rescued),
  };
}

function refreshCard(overview: HealthOverview): StatusCard {
  const base = { id: "refresh", label: "Last policy refresh" } as const;
  const stamp = overview.release?.last_policy_refresh ?? "";
  if (!stamp) {
    return {
      ...base,
      detail: "No successful policy refresh was recorded in this process.",
      tone: "unknown",
      value: "Unknown",
    };
  }
  const age = hourAge(stamp, overview.generated_at);
  const at = formatUtc(stamp);
  if (age === null) {
    return { ...base, detail: `Unreadable timestamp ${stamp}.`, tone: "unknown", value: "Unknown" };
  }
  if (age < 0 || age > POLICY_REFRESH_STALE_HOURS) {
    return {
      ...base,
      detail:
        age < 0
          ? `${at} is in the future, so freshness cannot be judged.`
          : `${at} is older than ${POLICY_REFRESH_STALE_HOURS} h. Catalog readiness needs a fresh refresh.`,
      tone: "warn",
      value: at,
    };
  }
  return {
    ...base,
    detail: `${at} is within ${POLICY_REFRESH_STALE_HOURS} h.`,
    tone: "ok",
    value: at,
  };
}

/**
 * The four summary cards. Reliability, unserved operations and rescues stay
 * separate so no single badge can hide a failure behind a healthy average.
 */
export function statusCards(overview: HealthOverview): StatusCard[] {
  return [
    reliabilityCard(overview),
    unservedCard(overview),
    rescuesCard(overview),
    refreshCard(overview),
  ];
}

function bindingCount(
  overview: HealthOverview,
  predicate: (binding: HealthOverview["catalog"]["models"][number]["bindings"][number]) => boolean,
): number {
  return list(overview.catalog?.models).reduce(
    (sum, model) => sum + list(model?.bindings).filter(predicate).length,
    0,
  );
}

function row(
  id: string,
  label: string,
  value: number,
  empty: boolean,
  warn: boolean,
  detail: string,
): CatalogFoldingRow {
  return {
    detail,
    id,
    label,
    tone: empty ? "unknown" : warn ? "warn" : "ok",
    value,
  };
}

/**
 * Catalog and folding counts, all derived from the response. Nothing here
 * names a model: the counts are what the deployed catalog reports.
 */
export function catalogFoldingSummary(overview: HealthOverview): CatalogFoldingRow[] {
  const catalog = overview.catalog;
  const empty = !catalog || (catalog.model_count === 0 && catalog.binding_count === 0);
  const models = list(catalog?.models);
  const folded = bindingCount(overview, binding => binding.alias === true);
  const unpriced = bindingCount(overview, binding => binding.priced === false);
  const unconfigured = bindingCount(overview, binding => binding.configured === false);
  const multiProvider = models.filter(model => list(model?.providers).length > 1).length;
  const wireIds = bindingCount(overview, binding => (binding.upstream_id ?? "") !== "");
  return [
    row(
      "models",
      "Canonical models",
      catalog?.model_count ?? 0,
      empty,
      false,
      "One row per canonical build.",
    ),
    row(
      "bindings",
      "Provider bindings",
      catalog?.binding_count ?? 0,
      empty,
      false,
      "Every binding of every canonical model.",
    ),
    row(
      "folded",
      "Folded wire ids",
      folded,
      empty,
      false,
      "A binding whose wire id differs from the canonical id.",
    ),
    row(
      "multi-provider",
      "Models on several providers",
      multiProvider,
      empty,
      false,
      "These models have more than one callable binding.",
    ),
    row(
      "wire-ids",
      "Distinct wire ids",
      wireIds,
      empty,
      false,
      "Wire ids the catalog can send upstream.",
    ),
    row(
      "unpriced",
      "Unpriced bindings",
      unpriced,
      empty,
      unpriced > 0,
      "No serving price is recorded, so cost projections skip them.",
    ),
    row(
      "unconfigured",
      "Unconfigured bindings",
      unconfigured,
      empty,
      unconfigured > 0,
      "No credential is configured for these bindings.",
    ),
  ];
}

function points(response: RoutingDistributionResponse): RoutingDistributionResponse["points"] {
  return list(response?.points);
}

function sharesOf(point: RoutingDistributionResponse["points"][number]): DistributionShare[] {
  return list(point?.models)
    .filter(share => share && typeof share.model === "string" && share.model !== "")
    .map(share => ({ model: share.model, share: Number.isFinite(share.share) ? share.share : 0 }))
    .sort((a, b) => (b.share !== a.share ? b.share - a.share : a.model < b.model ? -1 : 1));
}

function mixKey(shares: DistributionShare[]): string {
  return shares.map(share => `${share.model}:${share.share.toFixed(6)}`).join("|");
}

/**
 * Runs of adjacent grid points that project the same model mix collapse into one
 * segment, so a flat region of the quality dial reads as one bar instead of
 * dozens. Shares are ordered largest first; ties break on the model id.
 */
export function distributionSegments(response: RoutingDistributionResponse): DistributionSegment[] {
  const segments: DistributionSegment[] = [];
  for (const point of points(response)) {
    const shares = sharesOf(point);
    if (shares.length === 0) continue;
    const bias = Number.isFinite(point.quality_bias) ? point.quality_bias : 0;
    const maxShare = shares[0].share;
    const last = segments[segments.length - 1];
    if (last && mixKey(last.shares) === mixKey(shares)) {
      last.toBias = bias;
      last.maxShare = Math.max(last.maxShare, maxShare);
      continue;
    }
    segments.push({ fromBias: bias, maxShare, shares, toBias: bias });
  }
  return segments;
}

/** Every model the distribution can project, sorted, from the response alone. */
export function distributionModels(response: RoutingDistributionResponse): string[] {
  const seen = new Set<string>();
  for (const point of points(response)) {
    for (const share of sharesOf(point)) seen.add(share.model);
  }
  return [...seen].sort();
}

/**
 * The single-model collapse gauge. `maxShare` is the largest share any model is
 * projected to take anywhere on the dial; above the cap the response reports
 * (`anti_collapse_max_share`) the gauge reads `collapse` so folding cannot
 * hide in an average. A response without a usable cap keeps the share visible
 * but leaves the judgment unknown instead of assuming a cap.
 */
export function collapseGauge(response: RoutingDistributionResponse): CollapseGauge {
  const threshold = reportedCap(response);
  let best: { bias: number; model: string; share: number } | null = null;
  for (const point of points(response)) {
    const bias = Number.isFinite(point.quality_bias) ? point.quality_bias : 0;
    for (const share of sharesOf(point)) {
      if (best === null || share.share > best.share) {
        best = { bias, model: share.model, share: share.share };
      }
    }
  }
  if (best === null) {
    return {
      detail:
        "No Auto projection was read. This is missing evidence, not a healthy or collapsed pool.",
      headline: "Unknown",
      maxShare: null,
      model: null,
      qualityBias: null,
      status: "unknown",
      threshold: null,
    };
  }
  const pct = `${Math.round(best.share * 100)}%`;
  if (threshold === null) {
    return {
      detail: `${best.model} takes up to ${pct} of projected Auto selections, but the router did not report its anti-collapse cap, so the share cannot be judged against one.`,
      headline: pct,
      maxShare: best.share,
      model: best.model,
      qualityBias: best.bias,
      status: "unknown",
      threshold: null,
    };
  }
  const cap = `${Math.round(threshold * 100)}%`;
  const collapsed = best.share > threshold;
  return {
    detail: collapsed
      ? `${best.model} takes up to ${pct} of projected Auto selections, above the ${cap} single-model cap.`
      : `The largest projected share is ${pct}, at or below the ${cap} single-model cap.`,
    headline: pct,
    maxShare: best.share,
    model: best.model,
    qualityBias: best.bias,
    status: collapsed ? "collapse" : "ok",
    threshold,
  };
}

/**
 * The cap the response reported, or null when it reported none a share can be
 * judged against. A cap outside `(0, 1]` is no cap: an unusable value is
 * missing evidence, not a threshold.
 */
function reportedCap(response: RoutingDistributionResponse): number | null {
  const cap = response.anti_collapse_max_share;
  if (typeof cap !== "number" || !Number.isFinite(cap) || cap <= 0 || cap > 1) return null;
  return cap;
}

function anomaly(id: string, tone: HealthTone, title: string, detail: string): HealthAnomaly {
  return { detail, id, title, tone };
}

/**
 * Reliability signals the page can actually prove from the two reads. A missing
 * benchmark score or an unmeasured tool quality is not an anomaly here: absence
 * of a measurement is not evidence of a fault.
 */
export function reliabilityAnomalies(
  overview: HealthOverview,
  gauge: CollapseGauge,
): HealthAnomaly[] {
  const found: HealthAnomaly[] = [];
  const outcomes = overview.outcomes;

  if (overview.readiness?.status === "not_ready") {
    found.push(
      anomaly(
        "readiness",
        "danger",
        "Readiness check failed",
        "The same probe behind /readyz failed. Read the router log first.",
      ),
    );
  } else if (overview.readiness?.status !== "ready") {
    found.push(
      anomaly(
        "readiness",
        "unknown",
        "Readiness unverified",
        "No readiness checker is wired, so service health is unknown.",
      ),
    );
  }

  const counted = requests(outcomes);
  if (counted) {
    if (counted.confirmed_exhausted > 0) {
      found.push(
        anomaly(
          "exhausted",
          "danger",
          `${counted.confirmed_exhausted} request(s) exhausted every route`,
          "A dispatched attempt failed and nothing answered.",
        ),
      );
    }
    if (counted.rescued > 0) {
      found.push(
        anomaly(
          "rescued",
          "warn",
          `${counted.rescued} request(s) needed a rescue`,
          "A later route answered after an earlier attempt failed.",
        ),
      );
    }
    if (counted.incomplete > 0) {
      found.push(
        anomaly(
          "incomplete",
          "warn",
          `${counted.incomplete} request(s) have incomplete evidence`,
          "Delivery could not be proven either way. This is the honest unknown.",
        ),
      );
    }
  } else if (outcomes?.status === "ok" && outcomes.unanswered > 0) {
    found.push(
      anomaly(
        "unserved",
        "warn",
        `${outcomes.unanswered} operation(s) unserved`,
        "No attempt served these recorded operations.",
      ),
    );
  }

  const extra = ancillary(outcomes);
  if (extra && extra.recorded > extra.answered) {
    found.push(
      anomaly(
        "ancillary",
        "warn",
        `${extra.recorded - extra.answered} ancillary operation(s) unserved`,
        "Summaries, probes or classifier calls reached no serving attempt. They never decide whether a user request was answered.",
      ),
    );
  }

  if (overview.endpoints?.status !== "ok") {
    found.push(
      anomaly(
        "endpoints",
        "warn",
        "Saved endpoint lookup unavailable",
        "Configured providers are unconfirmed, not disconnected.",
      ),
    );
  }

  const unconfigured = list(overview.catalog?.unconfigured_providers);
  if (unconfigured.length > 0) {
    found.push(
      anomaly(
        "unconfigured-providers",
        "warn",
        `${unconfigured.length} catalog provider(s) not configured`,
        "Configuration does not mean availability: no provider is called from this page.",
      ),
    );
  }

  if (gauge.status === "collapse") {
    found.push(anomaly("collapse", "danger", "Single-model collapse projected", gauge.detail));
  } else if (gauge.status === "unknown" && gauge.maxShare !== null) {
    found.push(
      anomaly(
        "collapse-cap",
        "unknown",
        "Anti-collapse cap unreported",
        "The largest projected share is shown, but the router reported no single-model cap, so folding cannot be judged.",
      ),
    );
  } else if (gauge.status === "unknown") {
    found.push(
      anomaly(
        "distribution",
        "unknown",
        "Auto distribution unread",
        "The projection read failed or returned no points, so folding cannot be judged.",
      ),
    );
  }

  if (found.length === 0) {
    return [
      anomaly(
        "none",
        "ok",
        "No anomaly in the evidence read",
        "Every signal this page can read is inside its expected range.",
      ),
    ];
  }
  return found;
}
