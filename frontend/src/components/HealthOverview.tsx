"use client";

import {
  api,
  DEFAULT_DISTRIBUTION_GRID,
  type HealthOverview,
  type RoutingDistributionResponse,
} from "@/lib/api";
import { Card } from "@/shared/components/molecules/Card";

import { useEffect, useMemo, useState } from "react";

import {
  ancillaryOperationsSummary,
  endpointPlanLabel,
  endpointsLabel,
  filterHealthModels,
  releaseLabel,
  formatUtc,
  healthProviders,
  healthSteps,
  outcomesEvidenceLabel,
  outcomesLabel,
  providerCoverage,
  readinessLabel,
  recordedOperationsSummary,
  refreshChecklistLabel,
  servedByProvider,
  servedProviderShareLabel,
  userRequestSummary,
  type HealthStatus,
  type HealthStepView,
} from "./healthDisplay";
import {
  catalogFoldingSummary,
  collapseGauge,
  distributionSegments,
  reliabilityAnomalies,
  statusCards,
  type CollapseGauge,
  type HealthTone,
} from "./healthVisuals";

const STATUS_LABEL: Record<HealthStatus, string> = {
  observed: "Observed",
  failed: "Failed",
  unknown: "Unknown",
};

// The checklist report's own words, shown as written: review, missing and
// stale evidence is never rendered as observed. A report that is not fresh
// keeps its word but never reads as current evidence.
const STEP_STATE_LABEL: Record<string, string> = {
  pass: "Pass",
  review: "Needs review",
  failed: "Failed",
  missing: "Missing",
  stale: "Stale",
};

// The chart palette the design system already reserves for a routing
// distribution. Indexed by position, never by model, so no model id is baked in.
const DISTRIBUTION_COLORS = [
  "var(--wv-chart-routing-distribution-1)",
  "var(--wv-chart-routing-distribution-2)",
  "var(--wv-chart-routing-distribution-3)",
  "var(--wv-chart-routing-distribution-4)",
  "var(--wv-chart-routing-distribution-5)",
  "var(--wv-chart-routing-distribution-6)",
  "var(--wv-chart-routing-distribution-7)",
  "var(--wv-chart-routing-distribution-8)",
  "var(--wv-chart-routing-distribution-9)",
  "var(--wv-chart-routing-distribution-10)",
  "var(--wv-chart-routing-distribution-11)",
  "var(--wv-chart-routing-distribution-12)",
];

const TONE_TEXT: Record<HealthTone, string> = {
  danger: "text-wv-status-danger",
  ok: "text-wv-status-success",
  unknown: "text-wv-secondary",
  warn: "text-wv-status-warning",
};

const TONE_DOT: Record<HealthTone, string> = {
  danger: "bg-wv-status-danger",
  ok: "bg-wv-status-success",
  unknown: "bg-wv-status-neutral",
  warn: "bg-wv-status-warning",
};

function Status({ status, label }: { status: string; label: string }) {
  const tone =
    status === "ready" || status === "observed" || status === "ok"
      ? "text-wv-secondary"
      : status === "not_ready" || status === "failed"
        ? "text-red-600 dark:text-red-400"
        : "text-wv-secondary";
  return <span className={tone}>{label}</span>;
}

function Evidence({ at }: { at: string }) {
  return at ? <time dateTime={at}>{formatUtc(at)}</time> : <span>no dated evidence</span>;
}

/**
 * The step's own word, qualified when the report is not fresh evidence. A
 * pass from a stale or undated report never reads as an observed pass; a
 * failure keeps its word, because a failure is history worth keeping.
 */
function stepLabel(step: HealthStepView): string {
  const base = step.state ? STEP_STATE_LABEL[step.state] : STATUS_LABEL[step.status];
  if (step.verified || step.state !== "pass") return base;
  return "Pass (unverified)";
}

function ToneDot({ tone }: { tone: HealthTone }) {
  return (
    <span aria-hidden="true" className={`inline-block h-2 w-2 rounded-full ${TONE_DOT[tone]}`} />
  );
}

/** A share as a bar width; the width is the only thing that encodes the number. */
function ShareBar({ share, color }: { share: number; color: string }) {
  const width = Math.max(0, Math.min(1, share)) * 100;
  return (
    <div aria-hidden="true" className="h-2 w-full overflow-hidden rounded-full bg-wv-track">
      <div className="h-full rounded-full" style={{ backgroundColor: color, width: `${width}%` }} />
    </div>
  );
}

function StatusCards({ overview }: { overview: HealthOverview }) {
  return (
    <ul
      aria-label="Health summary"
      className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4"
    >
      {statusCards(overview).map(card => (
        <li
          key={card.id}
          className="flex flex-col gap-1 rounded-lg border border-wv-subtle px-4 py-3"
        >
          <span className="flex items-center gap-2 text-caption text-wv-secondary">
            <ToneDot tone={card.tone} />
            {card.label}
          </span>
          <span className={`text-section-title font-medium ${TONE_TEXT[card.tone]}`}>
            {card.value}
          </span>
          <span className="text-caption text-wv-secondary">{card.detail}</span>
        </li>
      ))}
    </ul>
  );
}

/**
 * The single-model collapse gauge. The bar shows the largest projected share
 * against the cap the distribution response reports; above it the gauge turns
 * red and the badge says so in words, so a folded pool cannot pass as a healthy
 * average. A response that reports no cap keeps the share visible, draws no
 * cap line and claims no verdict.
 */
function CollapseGaugePanel({ gauge }: { gauge: CollapseGauge }) {
  const share = gauge.maxShare;
  const capped = share === null ? 0 : Math.min(1, share) * 100;
  const threshold = gauge.threshold === null ? null : gauge.threshold * 100;
  const tone: HealthTone =
    gauge.status === "collapse" ? "danger" : gauge.status === "ok" ? "ok" : "unknown";
  return (
    <section aria-label="Single-model collapse gauge" className="flex flex-col gap-2">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h5 className="text-body">Largest projected single-model share</h5>
        {gauge.status === "collapse" ? (
          <span className="inline-flex items-center gap-1 rounded-full bg-wv-status-danger-subtle px-2 py-0.5 text-caption text-wv-status-danger">
            <ToneDot tone="danger" />
            Single-model collapse
          </span>
        ) : null}
      </div>
      <div className="flex items-baseline gap-3">
        <span className={`text-page-title font-semibold ${TONE_TEXT[tone]}`}>{gauge.headline}</span>
        {gauge.model ? <span className="font-mono text-caption">{gauge.model}</span> : null}
      </div>
      <div className="relative">
        <div aria-hidden="true" className="h-3 w-full overflow-hidden rounded-full bg-wv-track">
          <div
            className={`h-full rounded-full ${gauge.status === "collapse" ? "bg-wv-status-danger" : gauge.status === "ok" ? "bg-wv-status-success" : "bg-wv-status-neutral"}`}
            style={{ width: `${capped}%` }}
          />
        </div>
        {threshold !== null ? (
          <div
            aria-hidden="true"
            className="absolute inset-y-0 border-l border-dashed border-wv-default"
            style={{ left: `${threshold}%` }}
          />
        ) : null}
      </div>
      <p className="text-caption text-wv-secondary">
        {threshold !== null
          ? `Dashed line: the ${Math.round(threshold)}% single-model cap the router reports. ${gauge.detail}`
          : gauge.detail}
      </p>
    </section>
  );
}

function DistributionPanel({ response }: { response: RoutingDistributionResponse }) {
  const segments = distributionSegments(response);
  const models = useMemo(() => {
    const seen = new Set<string>();
    for (const segment of segments) {
      for (const share of segment.shares) seen.add(share.model);
    }
    return [...seen].sort();
  }, [segments]);
  const colorFor = (model: string) =>
    DISTRIBUTION_COLORS[Math.max(0, models.indexOf(model)) % DISTRIBUTION_COLORS.length];

  if (segments.length === 0) {
    return (
      <section aria-label="Auto-served model distribution" className="flex flex-col gap-2">
        <p className="text-caption text-wv-secondary">
          No Auto projection was read, so the model mix is unknown. This is missing evidence, not a
          healthy or collapsed pool.
        </p>
      </section>
    );
  }
  return (
    <section aria-label="Auto-served model distribution" className="flex flex-col gap-3">
      <ul className="flex flex-col gap-3">
        {segments.map(segment => (
          <li
            key={`${segment.fromBias}-${segment.toBias}`}
            className="flex flex-col gap-2 rounded-lg border border-wv-subtle px-3 py-2"
          >
            <span className="text-caption text-wv-secondary">
              Quality {Math.round(segment.fromBias * 100)}%
              {segment.toBias !== segment.fromBias ? `–${Math.round(segment.toBias * 100)}%` : ""}{" "}
              dial
            </span>
            <ul className="flex flex-col gap-1.5">
              {segment.shares.map(share => (
                <li key={share.model} className="flex items-center gap-3">
                  <span
                    className="w-48 shrink-0 truncate font-mono text-caption"
                    title={share.model}
                  >
                    {share.model}
                  </span>
                  <span className="min-w-0 grow">
                    <ShareBar color={colorFor(share.model)} share={share.share} />
                  </span>
                  <span className="w-12 shrink-0 text-right text-caption text-wv-secondary">
                    {Math.round(share.share * 100)}%
                  </span>
                </li>
              ))}
            </ul>
          </li>
        ))}
      </ul>
      <p className="text-caption text-wv-secondary">
        Projected by the same Go scorer that serves, over the quality dial. It is a projection, not
        recorded traffic; observed requests are counted in the cards above.
      </p>
    </section>
  );
}

function CatalogFoldingPanel({ overview }: { overview: HealthOverview }) {
  const rows = catalogFoldingSummary(overview);
  return (
    <section aria-label="Catalog and folding" className="flex flex-col gap-2">
      <ul className="grid grid-cols-1 gap-2 sm:grid-cols-2 xl:grid-cols-4">
        {rows.map(row => (
          <li
            key={row.id}
            className="flex flex-col gap-1 rounded-lg border border-wv-subtle px-3 py-2"
          >
            <span className="flex items-center gap-2 text-caption text-wv-secondary">
              <ToneDot tone={row.tone} />
              {row.label}
            </span>
            <span className={`text-section-title font-medium ${TONE_TEXT[row.tone]}`}>
              {row.tone === "unknown" ? "Unknown" : row.value}
            </span>
            <span className="text-caption text-wv-secondary">{row.detail}</span>
          </li>
        ))}
      </ul>
      <p className="text-caption text-wv-secondary">
        Counts come from the deployed catalog. An unpriced or unconfigured binding is not proof that
        a model is unavailable: no provider is called from this page.
      </p>
    </section>
  );
}

function AnomaliesPanel({ overview, gauge }: { overview: HealthOverview; gauge: CollapseGauge }) {
  const anomalies = reliabilityAnomalies(overview, gauge);
  return (
    <section aria-label="Reliability anomalies" className="flex flex-col gap-2">
      <ul className="flex flex-col gap-2">
        {anomalies.map(anomaly => (
          <li
            key={anomaly.id}
            className="flex flex-col gap-0.5 rounded-md border border-wv-subtle px-3 py-2"
          >
            <span className={`flex items-center gap-2 text-body ${TONE_TEXT[anomaly.tone]}`}>
              <ToneDot tone={anomaly.tone} />
              {anomaly.title}
            </span>
            <span className="text-caption text-wv-secondary">{anomaly.detail}</span>
          </li>
        ))}
      </ul>
      <p className="text-caption text-wv-secondary">
        A missing benchmark score or an unmeasured tool quality is not listed here: absent evidence
        is unknown, not a fault.
      </p>
    </section>
  );
}

export function HealthOverviewPanel() {
  const [data, setData] = useState<HealthOverview | "error" | null>(null);
  const [distribution, setDistribution] = useState<RoutingDistributionResponse | "error" | null>(
    null,
  );
  const [revision, refresh] = useState(0);
  const [query, setQuery] = useState("");
  const [provider, setProvider] = useState("");
  const [connectedOnly, setConnectedOnly] = useState(false);
  const [plan, setPlan] = useState("");

  useEffect(() => {
    let cancelled = false;
    api.health
      .overview()
      .then(result => {
        if (!cancelled) setData(result);
      })
      .catch(() => {
        if (!cancelled) setData("error");
      });
    api.routing
      .distribution(DEFAULT_DISTRIBUTION_GRID)
      .then(result => {
        if (!cancelled) setDistribution(result);
      })
      .catch(() => {
        if (!cancelled) setDistribution("error");
      });
    return () => {
      cancelled = true;
    };
  }, [revision]);

  const models = useMemo(
    () =>
      data && data !== "error"
        ? filterHealthModels(data, query, provider, connectedOnly, plan)
        : [],
    [data, query, provider, connectedOnly, plan],
  );

  const gauge = useMemo(
    () => collapseGauge(distribution && distribution !== "error" ? distribution : { points: [] }),
    [distribution],
  );

  // Cleared here rather than in the effect so a reload is one render, not two:
  // the in-flight flag is what suppresses a stale render, and the reset belongs
  // to the click that caused it.
  const reload = () => {
    setData(null);
    setDistribution(null);
    refresh(n => n + 1);
  };

  return (
    <div className="flex w-full max-w-content-width flex-col gap-6 p-6">
      <Card>
        <div className="flex items-center justify-between gap-3">
          <Card.Title id="health-title" variant="h4">
            Health
          </Card.Title>
          <button
            type="button"
            disabled={!data}
            onClick={reload}
            className="rounded-md border border-wv-subtle px-3 py-1 text-caption hover:underline disabled:opacity-50"
          >
            {data === "error" ? "Retry" : "Refresh"}
          </button>
        </div>
        <p className="mt-1 text-caption text-wv-secondary">
          Read-only and admin-only. Observed service health is separate from catalog readiness. This
          view makes no provider calls and changes no route.
        </p>
        <div className="mt-4 text-body" aria-live="polite">
          {!data ? (
            <p>Loading health…</p>
          ) : data === "error" ? (
            <p role="alert">Could not load the health overview. Serving is unaffected.</p>
          ) : (
            <div className="flex flex-col gap-5">
              <StatusCards overview={data} />
              <HealthBody data={data} />
            </div>
          )}
        </div>
      </Card>

      <Card>
        <Card.Title id="health-distribution-title" variant="h4">
          Auto routing
        </Card.Title>
        <p className="mt-1 text-caption text-wv-secondary">
          What Auto would serve across the quality dial, read once per load from the existing
          routing-distribution read. The gauge is the anti-collapse check.
        </p>
        <div className="mt-4 flex flex-col gap-6">
          <CollapseGaugePanel gauge={gauge} />
          {distribution === "error" ? (
            <p className="text-caption text-wv-secondary">
              The distribution read failed. The projection is unknown; serving and the request
              evidence above are unaffected.
            </p>
          ) : (
            <DistributionPanel response={distribution ?? { points: [] }} />
          )}
        </div>
      </Card>

      {data && data !== "error" && (
        <Card>
          <Card.Title id="health-catalog-title" variant="h4">
            Catalog and folding
          </Card.Title>
          <p className="mt-1 text-caption text-wv-secondary">
            {data.catalog.model_count} canonical models, {data.catalog.binding_count} provider
            bindings across {(data.catalog.catalog_providers ?? []).length} catalog providers.{" "}
            {providerCoverage(data)} Configuration does not mean a binding is available: no provider
            call is made here.
          </p>
          <div className="mt-4">
            <CatalogFoldingPanel overview={data} />
          </div>
        </Card>
      )}

      {data && data !== "error" && (
        <Card>
          <Card.Title id="health-anomalies-title" variant="h4">
            Reliability anomalies
          </Card.Title>
          <p className="mt-1 text-caption text-wv-secondary">
            Every signal this page can read, kept separate so no single badge hides a failure.
          </p>
          <div className="mt-4">
            <AnomaliesPanel gauge={gauge} overview={data} />
          </div>
        </Card>
      )}

      {data && data !== "error" && (
        <Card>
          <Card.Title id="health-models-title" variant="h4">
            Model bindings
          </Card.Title>
          <div className="mt-3 flex flex-wrap items-center gap-3 text-caption">
            <label className="flex items-center gap-2">
              <span className="text-wv-secondary">Search</span>
              <input
                type="search"
                value={query}
                onChange={e => setQuery(e.target.value)}
                placeholder="model or wire id"
                className="rounded-md border border-wv-subtle bg-transparent px-2 py-1"
                aria-label="Search models"
              />
            </label>
            <label className="flex items-center gap-2">
              <span className="text-wv-secondary">Provider</span>
              <select
                value={provider}
                onChange={e => setProvider(e.target.value)}
                className="rounded-md border border-wv-subtle bg-transparent px-2 py-1"
                aria-label="Filter by provider"
              >
                <option value="">All</option>
                {healthProviders(data).map(p => (
                  <option key={p} value={p}>
                    {p}
                  </option>
                ))}
              </select>
            </label>
            <label className="flex items-center gap-2">
              <span className="text-wv-secondary">Plan</span>
              <select
                value={plan}
                onChange={e => setPlan(e.target.value)}
                className="rounded-md border border-wv-subtle bg-transparent px-2 py-1"
                aria-label="Filter by plan"
              >
                <option value="">All</option>
                <option value="included_subscription">Included</option>
                <option value="metered">Metered</option>
                <option value="unknown">Unknown</option>
              </select>
            </label>
            <label className="flex items-center gap-2">
              <input
                type="checkbox"
                checked={connectedOnly}
                onChange={e => setConnectedOnly(e.target.checked)}
              />
              Configured bindings only
            </label>
            <span className="text-wv-secondary">{models.length} shown</span>
          </div>
          <div className="mt-3 overflow-x-auto">
            <table aria-labelledby="health-models-title" className="w-full text-left">
              <thead className="text-caption text-wv-secondary">
                <tr>
                  <th scope="col" className="py-2 pr-3 font-normal">
                    Canonical model
                  </th>
                  <th scope="col" className="px-3 py-2 font-normal">
                    Provider bindings (wire id)
                  </th>
                  <th scope="col" className="px-3 py-2 font-normal">
                    Image
                  </th>
                  <th scope="col" className="py-2 pl-3 font-normal">
                    Tools
                  </th>
                </tr>
              </thead>
              <tbody>
                {models.map(model => (
                  <tr key={model.model} className="border-t border-wv-subtle align-top">
                    <th scope="row" className="py-3 pr-3 font-mono text-caption font-normal">
                      {model.model}
                    </th>
                    <td className="px-3 py-3 text-caption">
                      {model.bindings.map(b => (
                        <span
                          key={b.provider}
                          className={`mr-3 inline-block ${b.configured ? "" : "text-wv-secondary"}`}
                        >
                          {b.provider}
                          {b.upstream_id ? (
                            <span className="font-mono"> ({b.upstream_id})</span>
                          ) : null}
                          {b.configured ? (
                            <span> configured</span>
                          ) : data.endpoints.status === "ok" ? (
                            <span> not configured</span>
                          ) : (
                            <span> unconfirmed</span>
                          )}
                          {b.alias ? <span className="text-wv-secondary"> alias</span> : null}
                          <span className="text-wv-secondary"> {endpointPlanLabel(b.plan)}</span>
                          {b.priced ? null : <span className="text-wv-secondary"> unpriced</span>}
                        </span>
                      ))}
                    </td>
                    <td className="px-3 py-3 text-caption">{model.image_input}</td>
                    <td className="py-3 pl-3 text-caption">{model.tool_quality}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {models.length === 0 && <p className="mt-3 text-caption">No models match.</p>}
          </div>
        </Card>
      )}
    </div>
  );
}

function ServedByProviderPanel({ data }: { data: HealthOverview }) {
  const served = servedByProvider(data);
  const statusLabel =
    data.outcomes.status === "unavailable" ? outcomesEvidenceLabel("unavailable") : "Unknown";
  return (
    <section aria-labelledby="health-served-providers-title" className="flex flex-col gap-2">
      <h4 id="health-served-providers-title" className="text-body">
        Served by provider (24 h)
      </h4>
      <p className="text-caption text-wv-secondary">
        Window {served.windowLabel}. One count per answered user-facing request, attributed to the
        provider of the attempt that actually served it. A request rescued away from its first route
        counts against the provider that served it, never against the policy-selected plan, the
        first route tried or a configured provider. Requests with several attempts count once.
      </p>
      {served.status === "unknown" ? (
        <p role="status" className="text-caption">
          <Status
            status={data.outcomes.status === "ok" ? "unknown" : data.outcomes.status}
            label={statusLabel}
          />
          <span className="ml-2">
            No provider attribution was read for this window. No zero counts are shown.
          </span>
        </p>
      ) : served.status === "empty" ? (
        <p className="text-caption">No served user requests in this window.</p>
      ) : (
        <>
          <p className="text-caption text-wv-secondary">
            {served.sampleSize} served user request{served.sampleSize === 1 ? "" : "s"} attributed
            {served.unattributed != null && served.unattributed > 0
              ? `, ${served.unattributed} answered user request${
                  served.unattributed === 1 ? "" : "s"
                } not attributed`
              : ""}
            .
          </p>
          <div className="overflow-x-auto">
            <table aria-labelledby="health-served-providers-title" className="w-full text-left">
              <thead className="text-caption text-wv-secondary">
                <tr>
                  <th scope="col" className="py-2 pr-3 font-normal">
                    Provider
                  </th>
                  <th scope="col" className="px-3 py-2 font-normal">
                    Served requests
                  </th>
                  <th scope="col" className="py-2 pl-3 font-normal">
                    Share
                  </th>
                </tr>
              </thead>
              <tbody>
                {served.providers.map(row => (
                  <tr key={row.provider} className="border-t border-wv-subtle">
                    <th scope="row" className="py-2 pr-3 font-mono text-caption font-normal">
                      {row.provider}
                    </th>
                    <td className="px-3 py-2 text-caption">{row.requests}</td>
                    <td className="py-2 pl-3 text-caption">{servedProviderShareLabel(row)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
      {served.status !== "unknown" && served.configuredWithoutServed.length > 0 ? (
        <p className="text-caption text-wv-secondary">
          Configured providers with no served request recorded in this window:{" "}
          {served.configuredWithoutServed.join(", ")}. This is absence of evidence in this window,
          not proof that a provider is unavailable.
        </p>
      ) : null}
    </section>
  );
}

function HealthBody({ data }: { data: HealthOverview }) {
  const outcomes = data.outcomes;
  const userRequests = outcomes.user_requests ?? null;
  const ancillary = outcomes.ancillary_operations ?? null;
  const legacy = !userRequests && !ancillary;
  return (
    <div className="flex flex-col gap-5">
      <dl
        role="group"
        aria-label="Outcome evidence"
        className={`grid grid-cols-1 gap-3 text-caption ${legacy ? "sm:grid-cols-3" : "sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-5"}`}
      >
        <div>
          <dt className="text-wv-secondary">Observed readiness</dt>
          <dd>
            <Status status={data.readiness.status} label={readinessLabel(data.readiness.status)} />
            {data.readiness.checked_at ? (
              <span className="ml-2">
                <Evidence at={data.readiness.checked_at} />
              </span>
            ) : null}
          </dd>
        </div>
        <div>
          <dt className="text-wv-secondary">Recorded operations (24 h)</dt>
          <dd>
            <Status
              status={outcomes.status}
              label={legacy ? outcomesLabel(data) : recordedOperationsSummary(data)}
            />
            {legacy && outcomes.status === "ok" && outcomes.recorded_operations > 0 ? (
              <span className="ml-2">{recordedOperationsSummary(data)}</span>
            ) : null}
          </dd>
          <dd className="text-wv-secondary">
            Counted per recorded operation, not per request; an operation count, never a count of
            unanswered users.
          </dd>
        </div>
        {!legacy && (
          <div>
            <dt className="text-wv-secondary">User-facing requests (24 h)</dt>
            <dd>
              <Status status={outcomes.status} label={outcomesLabel(data)} />
              {outcomes.status === "ok"
                ? userRequestSummary(data) && (
                    <span className="ml-2">{userRequestSummary(data)}</span>
                  )
                : null}
            </dd>
            <dd className="text-wv-secondary">
              Counted once per request, never per operation or retry.
            </dd>
          </div>
        )}
        {!legacy && (
          <div>
            <dt className="text-wv-secondary">Ancillary operations (24 h)</dt>
            <dd>
              <Status
                status={outcomes.status}
                label={ancillaryOperationsSummary(data) || "No recorded ancillary operations"}
              />
            </dd>
            <dd className="text-wv-secondary">
              Includes handover and compaction summaries, probes and client utilities; they never
              decide whether a user-facing request was answered.
            </dd>
          </div>
        )}
        <div>
          <dt className="text-wv-secondary">Deployed release</dt>
          <dd className="font-mono">{releaseLabel(data)}</dd>
          <dd className="text-wv-secondary">
            serving policy {data.release.serving_policy_release_id || "unknown"} · schema{" "}
            {data.release.schema_version ?? "unknown"}
          </dd>
          <dd className="text-wv-secondary">
            last successful policy refresh (historical):{" "}
            <Evidence at={data.release.last_policy_refresh ?? ""} />
          </dd>
          <dd className="text-wv-secondary">
            catalog snapshot:{" "}
            {data.snapshot_time && data.snapshot_time !== "unknown" ? (
              <time dateTime={data.snapshot_time}>{formatUtc(data.snapshot_time)}</time>
            ) : (
              "unknown"
            )}
          </dd>
          <dd className="text-wv-secondary">
            pool revision: {data.release.pool_revision || "unknown"}
          </dd>
          <dd className="text-wv-secondary">
            saved endpoints: <Status status={data.endpoints.status} label={endpointsLabel(data)} />
          </dd>
        </div>
      </dl>

      <ServedByProviderPanel data={data} />

      <section aria-labelledby="health-steps-title">
        <h4 id="health-steps-title" className="text-body">
          Catalog refresh checklist
        </h4>
        <p className="text-caption text-wv-secondary">{refreshChecklistLabel(data)}</p>
        <p className="text-caption text-wv-secondary">
          Step evidence comes only from the checklist report the operator wrote; the router runs no
          step. A pass is catalog readiness evidence, never proof that a request was answered. This
          view changes no route, runs nothing and offers no command to copy.
        </p>
        <ol aria-label="Catalog refresh checklist" className="mt-2 flex flex-col gap-2">
          {healthSteps(data).map((step, index) => (
            <li key={step.id} className="rounded-md border border-wv-subtle px-3 py-2 text-caption">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <span>
                  {index + 1}. {step.label}{" "}
                  <span className="font-mono text-wv-secondary">{step.id}</span>
                </span>
                <Status status={step.status} label={stepLabel(step)} />
              </div>
              {step.ageHours !== null ? (
                <div className="mt-1 text-wv-secondary">
                  Evidence age: {step.ageHours} h{step.verified ? "" : " (measured at report time)"}
                </div>
              ) : null}
              {step.note ? (
                <div className="mt-1 text-wv-secondary">Unverified: {step.note}</div>
              ) : null}
              {step.reason ? (
                <div className="mt-1 text-wv-secondary">Blocker: {step.reason}</div>
              ) : null}
              {step.nextAction ? (
                <div className="mt-1 text-wv-secondary">Next: {step.nextAction}</div>
              ) : null}
              {step.runbookUrl ? (
                <div className="mt-1 text-wv-secondary">
                  Runbook source: <span className="font-mono">{step.runbookUrl}</span>
                </div>
              ) : null}
            </li>
          ))}
        </ol>
      </section>
    </div>
  );
}
