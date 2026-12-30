"use client";

import { api, type HealthOverview } from "@/lib/api";
import { Card } from "@/shared/components/molecules/Card";

import { useEffect, useMemo, useState } from "react";

import {
  ancillaryOperationsSummary,
  endpointsLabel,
  filterHealthModels,
  releaseLabel,
  formatUtc,
  healthProviders,
  healthSteps,
  outcomesLabel,
  providerCoverage,
  readinessLabel,
  recordedOperationsSummary,
  userRequestSummary,
  type HealthStatus,
} from "./healthDisplay";

const STATUS_LABEL: Record<HealthStatus, string> = {
  observed: "Observed",
  failed: "Failed",
  unknown: "Unknown",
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

function CopyButton({
  command,
  copied,
  onCopy,
}: {
  command: string;
  copied: string;
  onCopy: (command: string) => void;
}) {
  return (
    <button
      type="button"
      onClick={() => onCopy(command)}
      className="rounded-md border border-wv-subtle px-2 py-0.5 hover:underline"
    >
      {copied === command ? "Copied" : "Copy"}
    </button>
  );
}

export function HealthOverviewPanel() {
  const [data, setData] = useState<HealthOverview | "error" | null>(null);
  const [revision, refresh] = useState(0);
  const [query, setQuery] = useState("");
  const [provider, setProvider] = useState("");
  const [connectedOnly, setConnectedOnly] = useState(false);
  const [copied, setCopied] = useState("");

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
    return () => {
      cancelled = true;
    };
  }, [revision]);

  const models = useMemo(
    () =>
      data && data !== "error" ? filterHealthModels(data, query, provider, connectedOnly) : [],
    [data, query, provider, connectedOnly],
  );

  const reload = () => {
    setData(null);
    refresh(n => n + 1);
  };

  const copy = async (command: string) => {
    try {
      await navigator.clipboard.writeText(command);
      setCopied(command);
    } catch {
      setCopied("");
    }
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
            <HealthBody data={data} copied={copied} onCopy={copy} />
          )}
        </div>
      </Card>

      {data && data !== "error" && (
        <Card>
          <Card.Title id="health-models-title" variant="h4">
            Catalog coverage
          </Card.Title>
          <p className="mt-1 text-caption text-wv-secondary">
            {data.catalog.model_count} canonical models, {data.catalog.binding_count} provider
            bindings across {(data.catalog.catalog_providers ?? []).length} catalog providers.{" "}
            {providerCoverage(data)} Configuration does not mean a binding is available: no provider
            call is made here.
          </p>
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

function HealthBody({
  data,
  copied,
  onCopy,
}: {
  data: HealthOverview;
  copied: string;
  onCopy: (command: string) => void;
}) {
  const outcomes = data.outcomes;
  const userRequests = outcomes.user_requests ?? null;
  const ancillary = outcomes.ancillary_operations ?? null;
  const legacy = !userRequests && !ancillary;
  return (
    <div className="flex flex-col gap-5">
      <dl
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
            saved endpoints: <Status status={data.endpoints.status} label={endpointsLabel(data)} />
          </dd>
        </div>
      </dl>

      <section aria-labelledby="health-steps-title">
        <h4 id="health-steps-title" className="text-body">
          Catalog refresh checklist
        </h4>
        <p className="text-caption text-wv-secondary">
          This page does not read report files. All eight steps stay unknown here. Run the checklist
          separately with local reports to review catalog readiness.
        </p>
        <div className="mt-2 flex flex-wrap items-center gap-2 text-caption">
          <code className="select-all break-all font-mono">{data.checklist_command}</code>
          <CopyButton command={data.checklist_command} copied={copied} onCopy={onCopy} />
        </div>
        <ol className="mt-2 flex flex-col gap-2">
          {healthSteps(data).map((step, index) => (
            <li key={step.id} className="rounded-md border border-wv-subtle px-3 py-2 text-caption">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <span>
                  {index + 1}. {step.label}{" "}
                  <span className="font-mono text-wv-secondary">{step.id}</span>
                </span>
                <Status status={step.status} label={STATUS_LABEL[step.status]} />
              </div>
              {step.nextAction ? (
                <div className="mt-1 text-wv-secondary">Next: {step.nextAction}</div>
              ) : null}
              {step.command ? (
                <div className="mt-1 flex items-center gap-2">
                  <code className="select-all break-all font-mono">{step.command}</code>
                  <CopyButton command={step.command} copied={copied} onCopy={onCopy} />
                </div>
              ) : null}
            </li>
          ))}
        </ol>
      </section>
    </div>
  );
}
