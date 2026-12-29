import type { HealthOverview } from "@/lib/api";

import { filterHealthModels, healthSteps, outcomesLabel, readinessLabel } from "./healthDisplay";

function overview(overrides: Partial<HealthOverview> = {}): HealthOverview {
  return {
    generated_at: "2026-12-30T09:00:00Z",
    release: {
      display: "402-v0.3.41",
      commit_short: "abc1234",
      build_time: "",
      policy_release_id: "",
      policy_sha256: "",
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
      connected_providers: ["alpha"],
      unconnected_providers: ["beta"],
      models: [
        {
          model: "model-one",
          provider: "alpha",
          providers: ["alpha", "beta"],
          image_input: "unknown",
          tool_quality: "unknown",
          bindings: [
            { provider: "alpha", upstream_id: "", priced: true, alias: false },
            { provider: "beta", upstream_id: "vendor/model-one", priced: false, alias: true },
          ],
        },
        {
          model: "model-two-1017",
          provider: "beta",
          providers: ["beta"],
          image_input: "unsupported",
          tool_quality: "low",
          bindings: [{ provider: "beta", upstream_id: "", priced: true, alias: false }],
        },
      ],
    },
    endpoints: { configured: 0, by_provider: {}, alias_count: 0, custom_hosts: 0 },
    outcomes: {
      status: "unknown",
      from: "2026-12-29T09:00:00Z",
      to: "2026-12-30T09:00:00Z",
      operations: 0,
      answered: 0,
      rescued: 0,
      unanswered: 0,
    },
    steps: [
      { id: "discovery", label: "Discovery", status: "unknown" },
      {
        id: "ship",
        label: "Ship",
        status: "observed",
        evidence: "ready",
        observed_at: "2026-12-30T09:00:00Z",
      },
    ],
    ...overrides,
  };
}

test("readiness and outcome states stay separate and never read as green when unknown", () => {
  expect(readinessLabel("ready")).toBe("Ready");
  expect(readinessLabel("not_ready")).toBe("Not ready");
  expect(readinessLabel("unknown")).toBe("Unknown");
  expect(outcomesLabel(overview())).toBe("Unknown");
  expect(
    outcomesLabel(overview({ outcomes: { ...overview().outcomes, status: "unavailable" } })),
  ).toBe("Evidence unavailable");
  expect(outcomesLabel(overview({ outcomes: { ...overview().outcomes, status: "ok" } }))).toBe(
    "No recorded traffic",
  );
  expect(
    outcomesLabel(
      overview({
        outcomes: {
          ...overview().outcomes,
          status: "ok",
          operations: 4,
          answered: 3,
          rescued: 1,
          unanswered: 1,
        },
      }),
    ),
  ).toBe("75% answered");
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
  expect(steps[0].observedAt).toBe("");
});

test("search matches canonical ids and wire aliases; filters compose", () => {
  const data = overview();
  expect(filterHealthModels(data, "", "", false)).toHaveLength(2);
  expect(filterHealthModels(data, "vendor/model-one", "", false).map(m => m.model)).toEqual([
    "model-one",
  ]);
  expect(filterHealthModels(data, "1017", "", false).map(m => m.model)).toEqual(["model-two-1017"]);
  expect(filterHealthModels(data, "", "alpha", false).map(m => m.model)).toEqual(["model-one"]);
  expect(filterHealthModels(data, "", "beta", true).map(m => m.model)).toEqual(["model-one"]);
  expect(filterHealthModels(data, "", "beta", false).map(m => m.model)).toEqual([
    "model-one",
    "model-two-1017",
  ]);
  expect(filterHealthModels(data, "no-such-model", "", false)).toHaveLength(0);
});
