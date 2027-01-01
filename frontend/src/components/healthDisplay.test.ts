import type { HealthOverview } from "@/lib/api";

import {
  ancillaryOperationsSummary,
  checklistFreshness,
  endpointsLabel,
  filterHealthModels,
  healthProviders,
  healthSteps,
  outcomesEvidenceLabel,
  outcomesLabel,
  readinessLabel,
  recordedOperationsSummary,
  refreshChecklistLabel,
  releaseLabel,
  servedByProvider,
  servedProviderShareLabel,
  userRequestSummary,
} from "./healthDisplay";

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
      model_count: 2,
      binding_count: 3,
      catalog_providers: ["alpha", "beta"],
      configured_providers: ["alpha", "beta"],
      unconfigured_providers: [],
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
              upstream_id: "",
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
          model: "model-two-1017",
          provider: "beta",
          providers: ["beta"],
          image_input: "unsupported",
          tool_quality: "low",
          bindings: [
            {
              provider: "beta",
              upstream_id: "",
              priced: true,
              alias: false,
              configured: true,
            },
          ],
        },
      ],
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
    steps: [
      { id: "discover", label: "Discovery", status: "unknown" },
      { id: "publish", label: "Publish", status: "unknown" },
    ],
    ...overrides,
  };
}

test("readiness, outcomes and endpoints stay separate and never read as green when unknown", () => {
  expect(readinessLabel("ready")).toBe("Ready");
  expect(readinessLabel("not_ready")).toBe("Not ready");
  expect(readinessLabel("unknown")).toBe("Unknown");
  expect(endpointsLabel(overview())).toBe("Unknown");
  expect(outcomesLabel(overview())).toBe("Unknown");
  expect(
    outcomesLabel(overview({ outcomes: { ...overview().outcomes, status: "unavailable" } })),
  ).toBe("Evidence unavailable");
  expect(outcomesLabel(overview({ outcomes: { ...overview().outcomes, status: "ok" } }))).toBe(
    "No recorded user requests",
  );
  expect(
    endpointsLabel(
      overview({ endpoints: { ...overview().endpoints, status: "ok", configured: 2 } }),
    ),
  ).toBe("2 configured");
});

test("user-facing request evidence counts requests, never operations or retries", () => {
  const data = overview({
    outcomes: {
      ...overview().outcomes,
      status: "ok",
      recorded_operations: 9,
      answered: 6,
      rescued: 2,
      unanswered: 3,
      user_requests: {
        recorded: 4,
        answered: 3,
        rescued: 1,
        confirmed_exhausted: 1,
        cancelled: 0,
        predispatch_failed: 0,
        incomplete: 0,
      },
      ancillary_operations: {
        recorded: 5,
        answered: 3,
        rescued: 1,
        confirmed_exhausted: 1,
        cancelled: 0,
        predispatch_failed: 1,
        incomplete: 0,
      },
    },
  });
  expect(outcomesLabel(data)).toBe("75% answered");
  expect(userRequestSummary(data)).toBe("3/4 answered, 1 rescued, 1 confirmed unanswered");
  expect(ancillaryOperationsSummary(data)).toBe("3/5 answered, 2 without a served attempt");
});

test("skipped and aborted evidence never reads as confirmed unanswered", () => {
  const data = overview({
    outcomes: {
      ...overview().outcomes,
      status: "ok",
      user_requests: {
        recorded: 3,
        answered: 1,
        rescued: 0,
        confirmed_exhausted: 0,
        cancelled: 1,
        predispatch_failed: 1,
        incomplete: 0,
      },
    },
  });
  expect(userRequestSummary(data)).toBe("1/3 answered, 1 cancelled, 1 pre-dispatch");
  expect(userRequestSummary(data)).not.toContain("confirmed unanswered");
});

test("an older response without request evidence still reads from operation totals", () => {
  const outcomes = { ...overview().outcomes, status: "ok" as const };
  delete outcomes.user_requests;
  delete outcomes.ancillary_operations;
  const data = overview({
    outcomes: { ...outcomes, recorded_operations: 4, answered: 3, rescued: 1, unanswered: 1 },
  });
  expect(outcomesLabel(data)).toBe("75% answered");
  expect(userRequestSummary(data)).toBe("");
  expect(ancillaryOperationsSummary(data)).toBe("");
});

test("unavailable outcome evidence never reads as zero request or ancillary counts", () => {
  const unavailable = overview({
    outcomes: { ...overview().outcomes, status: "unavailable" },
  });
  expect(outcomesEvidenceLabel("unavailable")).toBe("Evidence unavailable");
  expect(outcomesEvidenceLabel("unknown")).toBe("Unknown");
  expect(outcomesLabel(unavailable)).toBe("Evidence unavailable");
  expect(recordedOperationsSummary(unavailable)).toBe("Evidence unavailable");
  expect(userRequestSummary(unavailable)).toBe("Evidence unavailable");
  expect(ancillaryOperationsSummary(unavailable)).toBe("Evidence unavailable");
  expect(ancillaryOperationsSummary(unavailable)).not.toContain("0/0");
  expect(userRequestSummary(unavailable)).not.toContain("0/0");
  expect(recordedOperationsSummary(overview())).toBe("Unknown");
  expect(userRequestSummary(overview())).toBe("Unknown");
  expect(ancillaryOperationsSummary(overview())).toBe("Unknown");
  expect(ancillaryOperationsSummary(overview())).not.toContain("0/0");

  const empty = overview({ outcomes: { ...overview().outcomes, status: "ok" } });
  expect(recordedOperationsSummary(empty)).toBe("No recorded operations");
  expect(userRequestSummary(empty)).toBe("");
  expect(ancillaryOperationsSummary(empty)).toBe("");
});

test("recorded operations stay visible beside the separate request and ancillary counts", () => {
  const data = overview({
    outcomes: {
      ...overview().outcomes,
      status: "ok",
      recorded_operations: 9,
      answered: 6,
      rescued: 2,
      unanswered: 3,
      user_requests: {
        recorded: 4,
        answered: 3,
        rescued: 1,
        confirmed_exhausted: 1,
        cancelled: 0,
        predispatch_failed: 0,
        incomplete: 0,
      },
      ancillary_operations: {
        recorded: 5,
        answered: 3,
        rescued: 0,
        confirmed_exhausted: 1,
        cancelled: 0,
        predispatch_failed: 1,
        incomplete: 0,
      },
    },
  });
  expect(recordedOperationsSummary(data)).toBe("6/9 answered, 2 rescued, 3 unanswered");
  expect(userRequestSummary(data)).toBe("3/4 answered, 1 rescued, 1 confirmed unanswered");
  expect(ancillaryOperationsSummary(data)).toBe("3/5 answered, 2 without a served attempt");
  expect(
    ancillaryOperationsSummary(overview({ outcomes: { ...overview().outcomes, status: "ok" } })),
  ).toBe("");
});

test("unknown step statuses stay unknown; only observed and failed are trusted", () => {
  const steps = healthSteps(
    overview({
      steps: [
        { id: "a", label: "A", status: "unknown" },
        { id: "b", label: "B", status: "failed" },
        { id: "c", label: "C", status: "something-else" },
      ],
    }),
  );
  expect(steps.map(s => s.status)).toEqual(["unknown", "failed", "unknown"]);
  expect(steps.map(s => s.id)).toEqual(["a", "b", "c"]);
});

test("search matches canonical ids and wire aliases; filters compose", () => {
  const data = overview();
  expect(filterHealthModels(data, "", "", false)).toHaveLength(2);
  expect(filterHealthModels(data, "vendor/model-one", "", false).map(m => m.model)).toEqual([
    "model-one",
  ]);
  expect(filterHealthModels(data, "1017", "", false).map(m => m.model)).toEqual(["model-two-1017"]);
  expect(filterHealthModels(data, "", "alpha", false).map(m => m.model)).toEqual(["model-one"]);
  expect(filterHealthModels(data, "", "beta", false).map(m => m.model)).toEqual([
    "model-one",
    "model-two-1017",
  ]);
  expect(filterHealthModels(data, "no-such-model", "", false)).toHaveLength(0);
});

test("provider and wire id must match the same binding in either mode", () => {
  const data = overview();
  expect(filterHealthModels(data, "vendor/model-one", "alpha", false)).toEqual([]);
  expect(filterHealthModels(data, "vendor/model-one", "alpha", true)).toEqual([]);
  expect(filterHealthModels(data, "vendor/model-one", "beta", false).map(m => m.model)).toEqual([
    "model-one",
  ]);
});

test("configured-only matches the same binding for provider and search", () => {
  const data = overview();
  expect(filterHealthModels(data, "", "", true).map(m => m.model)).toEqual([
    "model-one",
    "model-two-1017",
  ]);
  // model-one's beta binding is not configured, so beta+configured drops it.
  expect(filterHealthModels(data, "", "beta", true).map(m => m.model)).toEqual(["model-two-1017"]);
  // The wire id vendor/model-one lives on the unconfigured beta binding.
  expect(filterHealthModels(data, "vendor/model-one", "", true)).toHaveLength(0);
  expect(filterHealthModels(data, "vendor/model-one", "beta", true)).toHaveLength(0);
  expect(filterHealthModels(data, "1017", "beta", true).map(m => m.model)).toEqual([
    "model-two-1017",
  ]);
  expect(filterHealthModels(data, "model-one", "alpha", true).map(m => m.model)).toEqual([
    "model-one",
  ]);
});

test("the plan filter matches the same binding and narrows to that plan", () => {
  const data = overview();
  data.catalog.models[0].bindings[0].plan = "included_subscription"; // model-one alpha
  data.catalog.models[0].bindings[1].plan = "metered"; // model-one beta
  data.catalog.models[1].bindings[0].plan = "metered"; // model-two beta
  expect(
    filterHealthModels(data, "", "", false, "included_subscription").map(m => m.model),
  ).toEqual(["model-one"]);
  expect(filterHealthModels(data, "", "", false, "metered").map(m => m.model)).toEqual([
    "model-one",
    "model-two-1017",
  ]);
  expect(filterHealthModels(data, "", "", false, "unknown")).toEqual([]);
  // Plan and provider must match the same binding, not different bindings of one model.
  expect(filterHealthModels(data, "", "alpha", false, "metered")).toEqual([]);
  expect(filterHealthModels(data, "", "beta", false, "metered").map(m => m.model)).toEqual([
    "model-one",
    "model-two-1017",
  ]);
  // A binding whose plan is absent never matches a plan filter.
  const legacy = overview();
  expect(filterHealthModels(legacy, "", "", false, "metered")).toEqual([]);
  expect(filterHealthModels(legacy, "", "", false)).toHaveLength(2);
});

test("an unknown build display is not evidence", () => {
  expect(releaseLabel(overview())).toBe("402-v0.3.42");
  const unknown = overview();
  unknown.release.display = "unknown";
  expect(releaseLabel(unknown)).toBe("Unknown");
  const empty = overview();
  empty.release.display = "  ";
  expect(releaseLabel(empty)).toBe("Unknown");
});

test("null provider and model lists do not crash the helpers", () => {
  const data = overview();
  data.catalog.catalog_providers = null as unknown as string[];
  data.catalog.configured_providers = null as unknown as string[];
  data.catalog.models = null as unknown as HealthOverview["catalog"]["models"];
  data.steps = null as unknown as HealthOverview["steps"];
  expect(healthProviders(data)).toEqual([]);
  expect(filterHealthModels(data, "", "", false)).toEqual([]);
  expect(filterHealthModels(data, "x", "beta", true)).toEqual([]);
  expect(healthSteps(data)).toEqual([]);
});

function servedOverview(
  served: HealthOverview["outcomes"]["served_by_provider"],
  answered = 3,
): HealthOverview {
  const base = overview();
  return {
    ...base,
    catalog: { ...base.catalog, configured_providers: ["alpha", "beta"] },
    outcomes: {
      ...base.outcomes,
      status: "ok",
      user_requests: { ...base.outcomes.user_requests!, answered },
      served_by_provider: served,
    },
  };
}

test("served-by-provider attributes to the serving provider only and keeps configured apart", () => {
  const view = servedByProvider(
    servedOverview({
      sample_size: 3,
      providers: [
        { provider: "alpha", requests: 1 },
        { provider: "beta", requests: 2 },
      ],
    }),
  );
  expect(view.status).toBe("ok");
  expect(view.sampleSize).toBe(3);
  expect(view.unattributed).toBe(0);
  expect(view.windowLabel).toBe("2026-12-28 09:00 UTC to 2026-12-29 09:00 UTC");
  expect(view.providers.map(row => [row.provider, row.requests])).toEqual([
    ["beta", 2],
    ["alpha", 1],
  ]);
  expect(view.providers.map(servedProviderShareLabel)).toEqual(["67%", "33%"]);
  expect(view.configuredWithoutServed).toEqual([]);
});

test("served-by-provider names configured providers that served nothing, without claiming a fault", () => {
  const view = servedByProvider(
    servedOverview(
      {
        sample_size: 1,
        providers: [{ provider: "alpha", requests: 1 }],
      },
      1,
    ),
  );
  expect(view.configuredWithoutServed).toEqual(["beta"]);
});

test("served-by-provider reports unattributed answered requests instead of hiding them", () => {
  const view = servedByProvider(
    servedOverview(
      {
        sample_size: 2,
        providers: [{ provider: "alpha", requests: 2 }],
      },
      3,
    ),
  );
  expect(view.status).toBe("ok");
  expect(view.sampleSize).toBe(2);
  expect(view.unattributed).toBe(1);
});

test("served-by-provider is unknown without attribution and empty only on zero served", () => {
  const base = overview();
  expect(servedByProvider({ ...base, outcomes: { ...base.outcomes, status: "ok" } }).status).toBe(
    "unknown",
  );
  expect(servedByProvider(servedOverview(null, 0)).status).toBe("unknown");
  expect(servedByProvider(servedOverview({ sample_size: 0, providers: [] }, 0)).status).toBe(
    "empty",
  );
});

test("served-by-provider treats a sample whose rows do not add up as unknown", () => {
  const view = servedByProvider(
    servedOverview({ sample_size: 4, providers: [{ provider: "alpha", requests: 1 }] }),
  );
  expect(view.status).toBe("unknown");
  expect(view.sampleSize).toBeNull();
  expect(view.providers).toEqual([]);
});

test("checklist steps show the report's own state and never treat missing or stale as observed", () => {
  const report = overview({
    refresh_checklist: {
      status: "ok",
      as_of: "2026-12-29T08:00:00Z",
      max_age_hours: 24,
      overall: "review",
    },
    steps: [
      { id: "discover", label: "Discovery", status: "observed", state: "pass", age_hours: 2.5 },
      {
        id: "normalize",
        label: "Normalize",
        status: "unknown",
        state: "review",
        reason: "unpriced",
      },
      { id: "probe", label: "Probe", status: "unknown", state: "missing" },
      { id: "benchmark", label: "Benchmark", status: "unknown", state: "stale" },
      { id: "publish", label: "Publish", status: "unknown" },
      { id: "compare", label: "Compare", status: "observed", state: "future-word" },
    ],
  });
  expect(healthSteps(report).map(step => [step.id, step.state, step.status])).toEqual([
    ["discover", "pass", "observed"],
    ["normalize", "review", "unknown"],
    ["probe", "missing", "unknown"],
    ["benchmark", "stale", "unknown"],
    ["publish", "", "unknown"],
    ["compare", "", "unknown"],
  ]);
  expect(healthSteps(report)[0].ageHours).toBe(2.5);
  expect(healthSteps(report)[1].reason).toBe("unpriced");
  expect(healthSteps(report)[4].ageHours).toBeNull();
  expect(refreshChecklistLabel(report)).toBe(
    "Checklist report of 2026-12-29T08:00:00Z: overall review",
  );
});

test("the checklist label never claims a report that was not read", () => {
  expect(refreshChecklistLabel(overview())).toBe("No checklist report read");
  expect(refreshChecklistLabel(overview({ refresh_checklist: { status: "unknown" } }))).toBe(
    "No checklist report read",
  );
  expect(refreshChecklistLabel(overview({ refresh_checklist: { status: "unavailable" } }))).toBe(
    "Checklist report unreadable",
  );
  expect(
    refreshChecklistLabel(
      overview({ refresh_checklist: { status: "ok", as_of: "", overall: "future-word" } }),
    ),
  ).toBe("Checklist report of unknown time: overall unknown");
});

test("each checklist step carries its in-repo runbook path, empty when absent", () => {
  const report = overview({
    steps: [
      {
        id: "discover",
        label: "Discovery",
        status: "unknown",
        runbook_url: "docs/NURI-REFRESH-CHECKLIST.md#steps-and-their-producers",
      },
      { id: "publish", label: "Publish", status: "unknown" },
    ],
  });
  const steps = healthSteps(report);
  expect(steps[0].runbookUrl).toBe("docs/NURI-REFRESH-CHECKLIST.md#steps-and-their-producers");
  expect(steps[1].runbookUrl).toBe("");
});

/** A checklist report whose own timestamp is `asOf`; steps carry the report's words. */
function reportOverview(asOf: string, maxAgeHours?: number, overall = "pass") {
  return overview({
    refresh_checklist: {
      status: "ok",
      as_of: asOf,
      max_age_hours: maxAgeHours,
      overall,
    },
    steps: [
      { id: "discover", label: "Discovery", status: "observed", state: "pass", age_hours: 1 },
      {
        id: "reconcile",
        label: "Reconcile",
        status: "failed",
        state: "failed",
        reason: "draft PR",
      },
    ],
  });
}

test("a fresh checklist report keeps its overall verdict and its observed steps", () => {
  const report = reportOverview("2026-12-29T08:00:00Z", 24, "pass");
  const freshness = checklistFreshness(report);
  expect(freshness.status).toBe("fresh");
  expect(freshness.ageHours).toBeCloseTo(1);
  expect(refreshChecklistLabel(report)).toBe(
    "Checklist report of 2026-12-29T08:00:00Z: overall pass",
  );
  const steps = healthSteps(report);
  expect(steps[0].status).toBe("observed");
  expect(steps[0].verified).toBe(true);
  expect(steps[1].status).toBe("failed");
  expect(steps[1].verified).toBe(true);
});

test("a three-week-old report is stale: its overall pass and its pass steps read unverified", () => {
  const report = reportOverview("2026-12-08T08:00:00Z", 24, "pass");
  const freshness = checklistFreshness(report);
  expect(freshness.status).toBe("stale");
  expect(freshness.ageHours).toBeCloseTo(505);
  // The summary keeps the report's word and its time, but never claims a pass.
  const label = refreshChecklistLabel(report);
  expect(label).not.toContain("overall pass");
  expect(label).toContain("overall unverified");
  expect(label).toContain("2026-12-08T08:00:00Z");
  expect(label).toContain("505");
  const steps = healthSteps(report);
  // A pass claim from a stale report is never observed.
  expect(steps[0].status).toBe("unknown");
  expect(steps[0].verified).toBe(false);
  expect(steps[0].state).toBe("pass");
  expect(steps[0].note).toContain("505");
  // A failure is historical information and stays visible as a failure.
  expect(steps[1].status).toBe("failed");
  expect(steps[1].verified).toBe(false);
  expect(steps[1].reason).toBe("draft PR");
});

test("a stale report that failed keeps its failure in the summary", () => {
  const report = reportOverview("2026-12-08T08:00:00Z", 24, "failed");
  const label = refreshChecklistLabel(report);
  expect(label).toContain("failed");
  expect(label).toContain("unverified");
});

test("the report's own freshness window decides staleness", () => {
  const wide = reportOverview("2026-12-27T08:00:00Z", 72, "pass");
  expect(checklistFreshness(wide).status).toBe("fresh");
  expect(refreshChecklistLabel(wide)).toBe(
    "Checklist report of 2026-12-27T08:00:00Z: overall pass",
  );
  const narrow = reportOverview("2026-12-27T08:00:00Z", 1, "pass");
  expect(checklistFreshness(narrow).status).toBe("stale");
});

test("a future report time is unknown, never fresh", () => {
  const report = reportOverview("2026-12-30T08:00:00Z", 24, "pass");
  const freshness = checklistFreshness(report);
  expect(freshness.status).toBe("unknown");
  expect(freshness.ageHours).toBeNull();
  const label = refreshChecklistLabel(report);
  expect(label).not.toContain("overall pass");
  expect(label).toContain("overall unverified");
  expect(label).toContain("future");
  expect(healthSteps(report)[0].status).toBe("unknown");
  expect(healthSteps(report)[0].verified).toBe(false);
});

test("an unreadable report time is unknown, never fresh", () => {
  const report = reportOverview("not-a-time", 24, "pass");
  const freshness = checklistFreshness(report);
  expect(freshness.status).toBe("unknown");
  expect(freshness.ageHours).toBeNull();
  const label = refreshChecklistLabel(report);
  expect(label).not.toContain("overall pass");
  expect(label).toContain("overall unverified");
  expect(healthSteps(report)[0].status).toBe("unknown");
  expect(healthSteps(report)[0].verified).toBe(false);
});

test("a report without a timestamp is unknown, never fresh", () => {
  const report = reportOverview("", 24, "pass");
  expect(checklistFreshness(report).status).toBe("unknown");
  const label = refreshChecklistLabel(report);
  expect(label).not.toContain("overall pass");
  expect(label).toContain("overall unverified");
  expect(healthSteps(report)[0].verified).toBe(false);
});

test("an unreadable or absent report is not freshness evidence", () => {
  expect(checklistFreshness(overview()).status).toBe("unknown");
  expect(
    checklistFreshness(overview({ refresh_checklist: { status: "unavailable" } })).status,
  ).toBe("unknown");
});
