import type { HealthOverview, RoutingDistributionResponse } from "@/lib/api";

import {
  POLICY_REFRESH_STALE_HOURS,
  catalogFoldingSummary,
  collapseGauge,
  distributionModels,
  distributionSegments,
  reliabilityAnomalies,
  statusCards,
} from "./healthVisuals";

function overview(overrides: Partial<HealthOverview> = {}): HealthOverview {
  return {
    generated_at: "2026-12-29T09:00:00Z",
    release: {
      display: "402-v0.3.42",
      commit_short: "abc1234",
      build_time: "",
      serving_policy_release_id: "",
      serving_policy_sha256: "",
      schema_version: null,
      serving_source: null,
      last_policy_refresh: null,
      policy_polling: false,
    },
    readiness: { status: "unknown", checked_at: "" },
    catalog: {
      model_count: 0,
      binding_count: 0,
      catalog_providers: [],
      configured_providers: [],
      unconfigured_providers: [],
      models: [],
    },
    endpoints: {
      status: "unknown",
      configured: 0,
      by_provider: {},
      alias_count: 0,
      custom_hosts: 0,
    },
    outcomes: {
      status: "unknown",
      from: "2026-12-28T09:00:00Z",
      to: "2026-12-29T09:00:00Z",
      recorded_operations: 0,
      answered: 0,
      rescued: 0,
      unanswered: 0,
    },
    steps: [],
    ...overrides,
  };
}

function servedOverview(): HealthOverview {
  return overview({
    readiness: { status: "ready", checked_at: "2026-12-29T09:00:00Z" },
    release: {
      ...overview().release,
      last_policy_refresh: "2026-12-29T08:55:00Z",
      policy_polling: true,
    },
    endpoints: {
      status: "ok",
      configured: 2,
      by_provider: { alpha: 2 },
      alias_count: 1,
      custom_hosts: 0,
    },
    outcomes: {
      status: "ok",
      from: "2026-12-28T09:00:00Z",
      to: "2026-12-29T09:00:00Z",
      recorded_operations: 4,
      answered: 4,
      rescued: 0,
      unanswered: 0,
      user_requests: {
        recorded: 4,
        answered: 4,
        rescued: 0,
        confirmed_exhausted: 0,
        cancelled: 0,
        predispatch_failed: 0,
        incomplete: 0,
      },
      ancillary_operations: {
        recorded: 2,
        answered: 2,
        rescued: 0,
        confirmed_exhausted: 0,
        cancelled: 0,
        predispatch_failed: 0,
        incomplete: 0,
      },
    },
  });
}

function distribution(
  points: RoutingDistributionResponse["points"],
  reportedCap: number | null = 0.6,
): RoutingDistributionResponse {
  return { anti_collapse_max_share: reportedCap, points };
}

function point(
  bias: number,
  shares: [string, number][],
): RoutingDistributionResponse["points"][number] {
  return {
    quality_bias: bias,
    models: shares.map(([model, share]) => ({ model, share })),
    projected_cost_per_1k_input_usd: 0.001,
  };
}

test("zero recorded traffic reads Unknown, never a healthy green card", () => {
  const empty = overview({
    outcomes: {
      ...overview().outcomes,
      status: "ok",
      recorded_operations: 0,
      user_requests: {
        recorded: 0,
        answered: 0,
        rescued: 0,
        confirmed_exhausted: 0,
        cancelled: 0,
        predispatch_failed: 0,
        incomplete: 0,
      },
      ancillary_operations: {
        recorded: 0,
        answered: 0,
        rescued: 0,
        confirmed_exhausted: 0,
        cancelled: 0,
        predispatch_failed: 0,
        incomplete: 0,
      },
    },
  });
  const cards = statusCards(empty);
  for (const id of ["reliability", "unserved", "rescues"] as const) {
    expect(cards.find(card => card.id === id)?.tone).toBe("unknown");
    expect(cards.find(card => card.id === id)?.value).toBe("No traffic");
  }
  expect(cards.map(card => card.tone)).not.toContain("ok");
});

test("unavailable outcome evidence reads Unknown and never renders a zero count", () => {
  const unavailable = overview({ outcomes: { ...overview().outcomes, status: "unavailable" } });
  const cards = statusCards(unavailable);
  for (const id of ["reliability", "unserved", "rescues"] as const) {
    const card = cards.find(entry => entry.id === id);
    expect(card?.tone).toBe("unknown");
    expect(card?.value).toBe("Unknown");
    expect(card?.detail).not.toMatch(/0\/0|^0$/);
  }
});

test("a fully answered window reads green with the answered share", () => {
  const cards = statusCards(servedOverview());
  expect(cards.map(card => card.id)).toEqual(["reliability", "unserved", "rescues", "refresh"]);
  expect(cards.find(card => card.id === "reliability")).toMatchObject({
    tone: "ok",
    value: "100% answered",
  });
  expect(cards.find(card => card.id === "unserved")).toMatchObject({ tone: "ok", value: "0" });
  expect(cards.find(card => card.id === "rescues")).toMatchObject({ tone: "ok", value: "0" });
});

test("a rescued request is amber, not green, even when every request was answered", () => {
  const data = servedOverview();
  data.outcomes.user_requests = {
    recorded: 4,
    answered: 4,
    rescued: 1,
    confirmed_exhausted: 0,
    cancelled: 0,
    predispatch_failed: 0,
    incomplete: 0,
  };
  const cards = statusCards(data);
  expect(cards.find(card => card.id === "rescues")).toMatchObject({ tone: "warn", value: "1" });
  expect(cards.find(card => card.id === "reliability")?.tone).toBe("warn");
});

test("a request that exhausted every route is red, and unserved operations are red", () => {
  const data = servedOverview();
  data.outcomes.user_requests = {
    recorded: 4,
    answered: 3,
    rescued: 0,
    confirmed_exhausted: 1,
    cancelled: 0,
    predispatch_failed: 0,
    incomplete: 0,
  };
  data.outcomes.unanswered = 2;
  const cards = statusCards(data);
  expect(cards.find(card => card.id === "reliability")).toMatchObject({
    tone: "danger",
    value: "75% answered",
  });
  expect(cards.find(card => card.id === "unserved")).toMatchObject({ tone: "danger", value: "2" });
});

test("incomplete and pre-dispatch evidence is amber, and cancelled alone is not an outage", () => {
  const data = servedOverview();
  data.outcomes.user_requests = {
    recorded: 4,
    answered: 3,
    rescued: 0,
    confirmed_exhausted: 0,
    cancelled: 1,
    predispatch_failed: 0,
    incomplete: 0,
  };
  expect(statusCards(data).find(card => card.id === "reliability")?.tone).toBe("ok");

  data.outcomes.user_requests = {
    recorded: 4,
    answered: 3,
    rescued: 0,
    confirmed_exhausted: 0,
    cancelled: 0,
    predispatch_failed: 0,
    incomplete: 1,
  };
  expect(statusCards(data).find(card => card.id === "reliability")?.tone).toBe("warn");
});

test("an older response without request evidence still reads from the operation totals", () => {
  const data = servedOverview();
  delete data.outcomes.user_requests;
  delete data.outcomes.ancillary_operations;
  data.outcomes.recorded_operations = 4;
  data.outcomes.answered = 3;
  data.outcomes.unanswered = 1;
  const cards = statusCards(data);
  expect(cards.find(card => card.id === "reliability")).toMatchObject({
    tone: "warn",
    value: "75% answered",
  });
  expect(cards.find(card => card.id === "unserved")?.tone).toBe("danger");
});

test("policy refresh freshness is unknown without a timestamp and amber once stale", () => {
  const noStamp = servedOverview();
  noStamp.release.last_policy_refresh = null;
  const missing = statusCards(noStamp).find(card => card.id === "refresh");
  expect(missing?.tone).toBe("unknown");
  expect(missing?.value).toBe("Unknown");

  const fresh = servedOverview();
  fresh.release.last_policy_refresh = "2026-12-29T08:55:00Z";
  expect(statusCards(fresh).find(card => card.id === "refresh")?.tone).toBe("ok");

  const stale = servedOverview();
  stale.release.last_policy_refresh = "2026-12-20T08:55:00Z";
  const staleCard = statusCards(stale).find(card => card.id === "refresh");
  expect(staleCard?.tone).toBe("warn");
  expect(staleCard?.detail).toContain("2026-12-20 08:55 UTC");

  const future = servedOverview();
  future.release.last_policy_refresh = "2026-12-30T09:00:00Z";
  expect(statusCards(future).find(card => card.id === "refresh")?.tone).toBe("warn");

  expect(POLICY_REFRESH_STALE_HOURS).toBe(24);
});

test("the collapse gauge flags the largest projected single-model share against the cap", () => {
  const collapsed = collapseGauge(
    distribution([
      point(0, [
        ["model-a", 0.7],
        ["model-b", 0.3],
      ]),
      point(1, [
        ["model-a", 0.4],
        ["model-b", 0.6],
      ]),
    ]),
  );
  expect(collapsed.status).toBe("collapse");
  expect(collapsed.maxShare).toBeCloseTo(0.7);
  expect(collapsed.model).toBe("model-a");
  expect(collapsed.qualityBias).toBe(0);
  expect(collapsed.threshold).toBe(0.6);
  expect(collapsed.headline).toContain("70%");

  const spread = collapseGauge(
    distribution([
      point(0, [
        ["model-a", 0.5],
        ["model-b", 0.5],
      ]),
    ]),
  );
  expect(spread.status).toBe("ok");
  expect(spread.maxShare).toBeCloseTo(0.5);
  expect(spread.headline).toContain("50%");
});

test("the collapse gauge judges the projected share against the cap the response reports", () => {
  const tight = collapseGauge(distribution([point(0, [["model-a", 0.5]])], 0.45));
  expect(tight.status).toBe("collapse");
  expect(tight.threshold).toBeCloseTo(0.45);
  expect(tight.headline).toContain("50%");
  expect(tight.detail).toContain("above the 45% single-model cap");

  const loose = collapseGauge(distribution([point(0, [["model-a", 0.7]])], 0.8));
  expect(loose.status).toBe("ok");
  expect(loose.threshold).toBeCloseTo(0.8);
  expect(loose.detail).toContain("at or below the 80% single-model cap");
});

test("a share the response reports no cap for reads unknown, never a borrowed default", () => {
  const points = [point(0, [["model-a", 0.7]])];
  const responses: RoutingDistributionResponse[] = [
    { points },
    { anti_collapse_max_share: null, points },
    { anti_collapse_max_share: 0, points },
    { anti_collapse_max_share: 1.5, points },
    { anti_collapse_max_share: Number.NaN, points },
  ];
  for (const response of responses) {
    const gauge = collapseGauge(response);
    expect(gauge.status).toBe("unknown");
    expect(gauge.threshold).toBeNull();
    expect(gauge.maxShare).toBeCloseTo(0.7);
    expect(gauge.model).toBe("model-a");
    expect(gauge.headline).toContain("70%");
    expect(gauge.detail).not.toContain("60%");
  }
});

test("the collapse gauge reads Unknown when no distribution evidence was read", () => {
  const empty = collapseGauge(distribution([]));
  expect(empty.status).toBe("unknown");
  expect(empty.maxShare).toBeNull();
  expect(empty.model).toBeNull();
  expect(empty.headline).toBe("Unknown");
  expect(empty.detail).not.toContain("0%");
});

test("distribution segments merge adjacent grid points that project the same mix", () => {
  const segments = distributionSegments(
    distribution([
      point(0, [
        ["model-a", 0.7],
        ["model-b", 0.3],
      ]),
      point(0.5, [
        ["model-a", 0.7],
        ["model-b", 0.3],
      ]),
      point(1, [
        ["model-b", 0.6],
        ["model-a", 0.4],
      ]),
    ]),
  );
  expect(segments).toHaveLength(2);
  expect(segments[0].fromBias).toBe(0);
  expect(segments[0].toBias).toBe(0.5);
  expect(segments[0].maxShare).toBeCloseTo(0.7);
  expect(segments[1].fromBias).toBe(1);
  expect(segments[1].toBias).toBe(1);
  expect(segments[1].shares.map(share => share.model)).toEqual(["model-b", "model-a"]);
  expect(segments[1].shares.map(share => share.share)).toEqual([0.6, 0.4]);
});

test("distribution segments sort shares largest first and never invent a model id", () => {
  const segments = distributionSegments(
    distribution([
      point(0, [
        ["zz-model", 0.2],
        ["aa-model", 0.8],
      ]),
    ]),
  );
  expect(segments).toHaveLength(1);
  expect(segments[0].shares.map(share => share.model)).toEqual(["aa-model", "zz-model"]);
  expect(distributionModels(distribution([point(0, [["zz-model", 1]])]))).toEqual(["zz-model"]);
});

test("catalog folding counts folded wire ids, unpriced and unconfigured bindings", () => {
  const data = overview({
    catalog: {
      model_count: 2,
      binding_count: 3,
      catalog_providers: ["alpha", "beta"],
      configured_providers: ["alpha"],
      unconfigured_providers: ["beta"],
      models: [
        {
          model: "model-one",
          provider: "alpha",
          providers: ["alpha", "beta"],
          image_input: "unknown",
          tool_quality: "unknown",
          bindings: [
            {
              provider: "alpha",
              upstream_id: "model-one",
              priced: true,
              alias: false,
              configured: true,
            },
            {
              provider: "beta",
              upstream_id: "vendor/model-one",
              priced: false,
              alias: true,
              configured: false,
            },
          ],
        },
        {
          model: "model-two",
          provider: "alpha",
          providers: ["alpha"],
          image_input: "unknown",
          tool_quality: "unknown",
          bindings: [
            { provider: "alpha", upstream_id: "", priced: true, alias: false, configured: true },
          ],
        },
      ],
    },
  });
  const rows = catalogFoldingSummary(data);
  const row = (id: string) => rows.find(entry => entry.id === id);
  expect(row("models")?.value).toBe(2);
  expect(row("bindings")?.value).toBe(3);
  expect(row("folded")?.value).toBe(1);
  expect(row("unpriced")?.value).toBe(1);
  expect(row("unpriced")?.tone).toBe("warn");
  expect(row("unconfigured")?.value).toBe(1);
  expect(row("unconfigured")?.tone).toBe("warn");
  expect(row("multi-provider")?.value).toBe(1);
  expect(row("wire-ids")?.value).toBe(2);
});

test("an empty catalog reads Unknown rather than a healthy zero", () => {
  const rows = catalogFoldingSummary(overview());
  expect(rows.every(entry => entry.tone === "unknown")).toBe(true);
});

test("anomalies name each signal the page can prove, and the gauge collapse", () => {
  const data = servedOverview();
  data.readiness = { status: "not_ready", checked_at: "2026-12-29T09:00:00Z" };
  data.endpoints = { ...data.endpoints, status: "unknown" };
  data.catalog.unconfigured_providers = ["beta"];
  data.outcomes.user_requests = {
    recorded: 4,
    answered: 3,
    rescued: 1,
    confirmed_exhausted: 1,
    cancelled: 0,
    predispatch_failed: 0,
    incomplete: 1,
  };
  data.outcomes.ancillary_operations = {
    recorded: 2,
    answered: 1,
    rescued: 0,
    confirmed_exhausted: 0,
    cancelled: 0,
    predispatch_failed: 1,
    incomplete: 0,
  };
  const anomalies = reliabilityAnomalies(
    data,
    collapseGauge(
      distribution([
        point(0, [
          ["model-a", 0.8],
          ["model-b", 0.2],
        ]),
      ]),
    ),
  );
  const ids = anomalies.map(anomaly => anomaly.id);
  expect(ids).toContain("readiness");
  expect(ids).toContain("exhausted");
  expect(ids).toContain("rescued");
  expect(ids).toContain("incomplete");
  expect(ids).toContain("ancillary");
  expect(ids).toContain("endpoints");
  expect(ids).toContain("unconfigured-providers");
  expect(ids).toContain("collapse");
  expect(anomalies.find(anomaly => anomaly.id === "readiness")?.tone).toBe("danger");
  expect(anomalies.find(anomaly => anomaly.id === "collapse")?.tone).toBe("danger");
  expect(anomalies.find(anomaly => anomaly.id === "rescued")?.tone).toBe("warn");
});

test("a share with an unreported cap is its own unknown anomaly, not a healthy projection", () => {
  const gauge = collapseGauge(distribution([point(0, [["model-a", 0.7]])], null));
  const anomalies = reliabilityAnomalies(servedOverview(), gauge);
  const capAnomaly = anomalies.find(anomaly => anomaly.id === "collapse-cap");
  expect(capAnomaly?.tone).toBe("unknown");
  expect(capAnomaly?.title).toContain("cap");
  expect(anomalies.find(anomaly => anomaly.id === "distribution")).toBeUndefined();
  expect(anomalies.find(anomaly => anomaly.id === "collapse")).toBeUndefined();
});

test("a healthy window reports no anomaly instead of inventing one", () => {
  const anomalies = reliabilityAnomalies(
    servedOverview(),
    collapseGauge(
      distribution([
        point(0, [
          ["model-a", 0.5],
          ["model-b", 0.5],
        ]),
      ]),
    ),
  );
  expect(anomalies).toHaveLength(1);
  expect(anomalies[0].tone).toBe("ok");
});

test("missing benchmark and tool evidence never reads as a tool-support outage", () => {
  const data = servedOverview();
  data.catalog.models = [
    {
      model: "model-one",
      provider: "alpha",
      providers: ["alpha"],
      image_input: "unknown",
      tool_quality: "unknown",
      bindings: [
        { provider: "alpha", upstream_id: "", priced: true, alias: false, configured: true },
      ],
    },
  ];
  const anomalies = reliabilityAnomalies(data, collapseGauge(distribution([])));
  expect(anomalies.some(anomaly => /benchmark|tool/i.test(anomaly.title))).toBe(false);
  expect(anomalies.some(anomaly => anomaly.id === "distribution")).toBe(true);
});

test("null lists and malformed distribution points never crash the helpers", () => {
  const data = overview();
  data.catalog.models = null as unknown as HealthOverview["catalog"]["models"];
  data.catalog.catalog_providers = null as unknown as string[];
  data.outcomes.user_requests = null as unknown as HealthOverview["outcomes"]["user_requests"];
  expect(() => statusCards(data)).not.toThrow();
  expect(catalogFoldingSummary(data).every(row => row.value === 0)).toBe(true);
  expect(distributionSegments({ points: null as unknown as [] })).toEqual([]);
  expect(collapseGauge({ points: null as unknown as [] }).status).toBe("unknown");
  expect(
    collapseGauge(
      distribution([
        { quality_bias: 0, models: null as unknown as [], projected_cost_per_1k_input_usd: 0 },
      ]),
    ).status,
  ).toBe("unknown");
});
