import { api, type HealthOverview, type RoutingDistributionResponse } from "@/lib/api";

import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { HealthOverviewPanel } from "./HealthOverview";

function overview(): HealthOverview {
  return {
    generated_at: "2026-12-29T09:00:00Z",
    release: {
      display: "402-v0.3.42",
      commit_short: "abc1234",
      build_time: "2026-12-29T00:00:00Z",
      serving_policy_release_id: "rel-7",
      serving_policy_sha256: "abc",
      schema_version: 154,
      serving_source: null,
      last_policy_refresh: "2026-12-29T08:55:00Z",
      policy_polling: true,
    },
    readiness: { status: "ready", checked_at: "2026-12-29T09:00:00Z" },
    catalog: {
      model_count: 1,
      binding_count: 2,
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
      ],
    },
    endpoints: {
      status: "ok",
      configured: 2,
      by_provider: { alpha: 2 },
      alias_count: 1,
      custom_hosts: 1,
    },
    outcomes: {
      status: "ok",
      from: "2026-12-28T09:00:00Z",
      to: "2026-12-29T09:00:00Z",
      recorded_operations: 4,
      answered: 3,
      rescued: 1,
      unanswered: 1,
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
        recorded: 2,
        answered: 1,
        rescued: 0,
        confirmed_exhausted: 0,
        cancelled: 0,
        predispatch_failed: 1,
        incomplete: 0,
      },
    },
    steps: [
      {
        id: "discover",
        label: "Discovery",
        status: "unknown",
        next_action: "Run discovery against the running router.",
      },
      {
        id: "publish",
        label: "Publish",
        status: "unknown",
        next_action: "Pass the release record as --publish.",
      },
    ],
  };
}

function distribution(
  points: RoutingDistributionResponse["points"] = [
    {
      quality_bias: 0,
      models: [
        { model: "catalog-model-a", share: 0.7 },
        { model: "catalog-model-b", share: 0.3 },
      ],
      projected_cost_per_1k_input_usd: 0.002,
    },
    {
      quality_bias: 1,
      models: [
        { model: "catalog-model-b", share: 0.55 },
        { model: "catalog-model-a", share: 0.45 },
      ],
      projected_cost_per_1k_input_usd: 0.004,
    },
  ],
): RoutingDistributionResponse {
  return { anti_collapse_max_share: 0.6, points };
}

function mockLoads(
  health: HealthOverview = overview(),
  points: RoutingDistributionResponse = distribution(),
) {
  const healthRead = vi.spyOn(api.health, "overview").mockResolvedValue(health);
  const distributionRead = vi.spyOn(api.routing, "distribution").mockResolvedValue(points);
  return { distributionRead, healthRead };
}

/** The outcome evidence block, which carries the operation and request counts. */
async function outcomeEvidence(): Promise<HTMLElement> {
  return screen.findByRole("group", { name: "Outcome evidence" });
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

test("shows readiness, user-facing requests, serving policy and endpoints separately", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Ready")).toBeVisible();
  const evidence = await outcomeEvidence();
  expect(within(evidence).getByText("75% answered")).toBeVisible();
  expect(
    within(evidence).getByText(/3\/4 answered, 1 rescued, 1 confirmed unanswered/),
  ).toBeVisible();
  expect(within(evidence).getByText("User-facing requests (24 h)")).toBeVisible();
  expect(within(evidence).getByText("Ancillary operations (24 h)")).toBeVisible();
  expect(within(evidence).getByText("Recorded operations (24 h)")).toBeVisible();
  expect(within(evidence).getByText(/3\/4 answered, 1 rescued, 1 unanswered/)).toBeVisible();
  expect(within(evidence).getByText(/1\/2 answered, 1 without a served attempt/)).toBeVisible();
  expect(screen.getByText(/serving policy rel-7/)).toBeVisible();
  expect(screen.queryByText(/pool rel-7/)).not.toBeInTheDocument();
  expect(screen.getByText("2 configured")).toBeVisible();
  expect(within(evidence).getByText("402-v0.3.42")).toBeVisible();
  expect(within(evidence).getByText("2026-12-29 08:55 UTC")).toBeVisible();
  expect(within(evidence).getByText(/last successful policy refresh \(historical\)/)).toBeVisible();
});

test("an older response without request evidence still renders the operation totals", async () => {
  const data = overview();
  delete data.outcomes.user_requests;
  delete data.outcomes.ancillary_operations;
  mockLoads(data);
  render(<HealthOverviewPanel />);
  const evidence = await outcomeEvidence();
  expect(within(evidence).getByText("Recorded operations (24 h)")).toBeVisible();
  expect(within(evidence).getByText(/3\/4 answered, 1 rescued, 1 unanswered/)).toBeVisible();
  expect(within(evidence).queryByText("Ancillary operations (24 h)")).not.toBeInTheDocument();
});

test("unavailable outcome evidence never renders zero counts in the outcome tiles", async () => {
  const data = overview();
  data.outcomes = {
    ...data.outcomes,
    status: "unavailable",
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
  };
  mockLoads(data);
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Ready")).toBeVisible();
  const evidence = await outcomeEvidence();
  expect(within(evidence).getAllByText("Evidence unavailable")).toHaveLength(3);
  expect(within(evidence).queryByText(/\d+\/\d+ answered/)).not.toBeInTheDocument();
  const ancillaryCell = within(evidence).getByText("Ancillary operations (24 h)").closest("div");
  expect(within(ancillaryCell!).getByText("Evidence unavailable")).toBeVisible();
  expect(within(ancillaryCell!).queryByText(/0\/0/)).not.toBeInTheDocument();
});

test("empty outcome traffic reads as no recorded evidence, not zero counts", async () => {
  const data = overview();
  data.outcomes = {
    ...data.outcomes,
    status: "ok",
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
  };
  mockLoads(data);
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Ready")).toBeVisible();
  const evidence = await outcomeEvidence();
  expect(within(evidence).getByText("No recorded operations")).toBeVisible();
  expect(within(evidence).getByText("No recorded user requests")).toBeVisible();
  expect(within(evidence).getByText("No recorded ancillary operations")).toBeVisible();
  expect(within(evidence).queryByText(/0\/0/)).not.toBeInTheDocument();
});

test("checklist steps stay unknown without a report, explain the next action and offer no command", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const checklist = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  const rows = within(checklist).getAllByRole("listitem");
  expect(rows).toHaveLength(2);
  expect(screen.getByText("No checklist report read")).toBeVisible();
  expect(screen.getByText(/offers no command to copy/)).toBeVisible();
  expect(within(rows[0]).getByText("Unknown")).toBeVisible();
  expect(within(rows[0]).getByText("discover")).toBeVisible();
  expect(within(rows[0]).getByText(/Next: Run discovery/)).toBeVisible();
  expect(within(rows[1]).getByText("Unknown")).toBeVisible();
  expect(within(checklist).queryByText(/--discover findings\.json/)).not.toBeInTheDocument();
  expect(screen.queryByText(/pay|billing|charge/i)).not.toBeInTheDocument();
});

test("a checklist report shows the report's own state, blocker and evidence age per step", async () => {
  const base = overview();
  mockLoads({
    ...base,
    refresh_checklist: {
      status: "ok",
      as_of: "2026-12-29T08:00:00Z",
      max_age_hours: 24,
      overall: "review",
    },
    steps: [
      {
        id: "discover",
        label: "Discovery",
        status: "observed",
        state: "pass",
        age_hours: 2.5,
        next_action: "Run discovery against the running router.",
      },
      {
        id: "normalize",
        label: "Normalize",
        status: "unknown",
        state: "review",
        reason: "2 unpriced offers need review",
      },
      {
        id: "reconcile",
        label: "Reconcile",
        status: "failed",
        state: "failed",
        reason: "draft PR",
      },
      { id: "publish", label: "Publish", status: "unknown", state: "missing" },
      { id: "probe", label: "Probe", status: "unknown", state: "stale" },
      { id: "benchmark", label: "Benchmark", status: "unknown" },
    ],
  });
  render(<HealthOverviewPanel />);
  const checklist = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  expect(
    screen.getByText(/Checklist report of 2026-12-29T08:00:00Z: overall review/),
  ).toBeVisible();
  const rows = within(checklist).getAllByRole("listitem");
  expect(rows).toHaveLength(6);
  expect(within(rows[0]).getByText("Pass")).toBeVisible();
  expect(within(rows[0]).getByText("Evidence age: 2.5 h")).toBeVisible();
  expect(within(rows[1]).getByText("Needs review")).toBeVisible();
  expect(within(rows[1]).getByText("Blocker: 2 unpriced offers need review")).toBeVisible();
  expect(within(rows[2]).getByText("Failed")).toBeVisible();
  expect(within(rows[3]).getByText("Missing")).toBeVisible();
  expect(within(rows[4]).getByText("Stale")).toBeVisible();
  // A step without report evidence stays unknown, never a pass.
  expect(within(rows[5]).getByText("Unknown")).toBeVisible();
  expect(within(checklist).queryAllByText("Pass")).toHaveLength(1);
});

test("an unreadable checklist report says so and leaves every step unknown", async () => {
  const base = overview();
  mockLoads({
    ...base,
    refresh_checklist: { status: "unavailable" },
    steps: [{ id: "discover", label: "Discovery", status: "unknown" }],
  });
  render(<HealthOverviewPanel />);
  const checklist = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  expect(screen.getByText("Checklist report unreadable")).toBeVisible();
  expect(within(checklist).getByText("Unknown")).toBeVisible();
});

/** A three-week-old report whose steps still claim pass with a one-hour evidence age. */
function staleChecklist(asOf: string): HealthOverview {
  const base = overview();
  return {
    ...base,
    snapshot_time: asOf,
    refresh_checklist: { status: "ok", as_of: asOf, max_age_hours: 24, overall: "pass" },
    steps: [
      {
        id: "discover",
        label: "Discovery",
        status: "observed",
        state: "pass",
        age_hours: 1,
        next_action: "Run discovery against the running router.",
      },
      {
        id: "reconcile",
        label: "Reconcile",
        status: "failed",
        state: "failed",
        reason: "draft PR",
      },
    ],
  };
}

test("a stale checklist report reads unverified and never shows a current pass", async () => {
  // generated_at is 2026-12-29T09:00:00Z: the report is 21 days and 1 hour old.
  mockLoads(staleChecklist("2026-12-08T08:00:00Z"));
  render(<HealthOverviewPanel />);
  const checklist = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  const rows = within(checklist).getAllByRole("listitem");
  expect(rows).toHaveLength(2);
  // The summary keeps the report's time but never claims a current overall pass.
  expect(
    screen.getByText(/Checklist report of 2026-12-08T08:00:00Z: overall unverified/),
  ).toBeVisible();
  // The reason appears in the summary and in every step row it qualifies.
  expect(
    screen.getAllByText(/the report is 505 h old, older than the 24 h freshness policy/),
  ).toHaveLength(3);
  expect(screen.queryByText(/overall pass/)).not.toBeInTheDocument();
  // A historical pass keeps its word, marked unverified, with its report-time age qualified.
  expect(within(rows[0]).getByText("Pass (unverified)")).toBeVisible();
  expect(within(rows[0]).queryByText("Pass")).not.toBeInTheDocument();
  expect(within(rows[0]).getByText(/Evidence age: 1 h \(measured at report time\)/)).toBeVisible();
  expect(within(rows[0]).getByText(/Unverified: the report is 505 h old/)).toBeVisible();
  // A historical failure stays a failure.
  expect(within(rows[1]).getByText("Failed")).toBeVisible();
  expect(within(rows[1]).getByText("Blocker: draft PR")).toBeVisible();
  // The catalog snapshot time is still shown as historical information.
  expect(screen.getByText("2026-12-08 08:00 UTC")).toBeVisible();
});

test("a stale checklist report leaves the live answer and rescue metrics untouched", async () => {
  mockLoads(staleChecklist("2026-12-08T08:00:00Z"));
  render(<HealthOverviewPanel />);
  const evidence = await outcomeEvidence();
  expect(within(evidence).getByText("75% answered")).toBeVisible();
  expect(
    within(evidence).getByText(/3\/4 answered, 1 rescued, 1 confirmed unanswered/),
  ).toBeVisible();
  const summary = screen.getByRole("list", { name: "Health summary" });
  expect(within(summary).getByText("75% answered")).toBeVisible();
  const rescueCard = within(summary).getByText("Active rescues (24 h)").closest("li");
  expect(rescueCard).not.toBeNull();
  expect(within(rescueCard as HTMLElement).getByText("1")).toBeVisible();
  expect(
    within(rescueCard as HTMLElement).getByText(/A failed attempt preceded the served attempt/),
  ).toBeVisible();
  // The checklist verdict never reaches the live metrics.
  expect(within(summary).queryByText(/unverified/i)).not.toBeInTheDocument();
});

test("a fresh checklist report still shows its pass and its overall verdict", async () => {
  mockLoads(staleChecklist("2026-12-29T08:00:00Z"));
  render(<HealthOverviewPanel />);
  const checklist = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  expect(screen.getByText("Checklist report of 2026-12-29T08:00:00Z: overall pass")).toBeVisible();
  const rows = within(checklist).getAllByRole("listitem");
  expect(within(rows[0]).getByText("Pass")).toBeVisible();
  expect(within(rows[0]).queryByText(/unverified/i)).not.toBeInTheDocument();
  expect(within(rows[0]).getByText("Evidence age: 1 h")).toBeVisible();
});

test("a future or invalid checklist report time reads unverified, never fresh", async () => {
  mockLoads(staleChecklist("not-a-time"));
  render(<HealthOverviewPanel />);
  const checklist = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  expect(
    screen.getByText(/overall unverified \(reported pass; the report time is unreadable/),
  ).toBeVisible();
  expect(within(checklist).getByText("Pass (unverified)")).toBeVisible();
  cleanup();
  vi.restoreAllMocks();

  mockLoads(staleChecklist("2026-12-30T08:00:00Z"));
  render(<HealthOverviewPanel />);
  const future = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  expect(
    screen.getByText(/overall unverified \(reported pass; the report time is in the future/),
  ).toBeVisible();
  expect(within(future).getByText("Pass (unverified)")).toBeVisible();
});

test("binding table shows which bindings are configured; search and filters compose", async () => {
  mockLoads();
  const user = userEvent.setup();
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.getByText(/vendor\/model-one/)).toBeVisible();
  expect(screen.getByText("unpriced")).toBeVisible();
  expect(screen.getAllByText("configured").length).toBeGreaterThan(0);
  expect(screen.getAllByText("not configured").length).toBeGreaterThan(0);
  expect(screen.getByText(/Configuration does not mean a binding is available/)).toBeVisible();

  await user.click(screen.getByLabelText("Configured bindings only"));
  expect(screen.getByText("model-one")).toBeVisible();
  await user.selectOptions(screen.getByLabelText("Filter by provider"), "beta");
  expect(screen.getByText("No models match.")).toBeVisible();
  await user.clear(screen.getByLabelText("Search models"));
  await user.type(screen.getByLabelText("Search models"), "missing");
  expect(screen.getByText("No models match.")).toBeVisible();
});

/** Two models whose bindings carry distinct endpoint plans. */
function planOverview(): HealthOverview {
  const base = overview();
  base.catalog.model_count = 2;
  base.catalog.binding_count = 3;
  base.catalog.models = [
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
          plan: "included_subscription",
        },
        {
          provider: "beta",
          upstream_id: "vendor/model-one",
          priced: true,
          alias: true,
          configured: false,
          plan: "metered",
        },
      ],
    },
    {
      model: "model-two",
      provider: "gamma",
      providers: ["gamma"],
      image_input: "unknown",
      tool_quality: "unknown",
      bindings: [
        {
          provider: "gamma",
          upstream_id: "",
          priced: false,
          alias: false,
          configured: false,
          plan: "unknown",
        },
      ],
    },
  ];
  return base;
}

test("binding table distinguishes included, metered and unpriced bindings", async () => {
  mockLoads(planOverview());
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.getByText("included")).toBeVisible();
  expect(screen.getByText("metered")).toBeVisible();
  expect(screen.getByText("plan unknown")).toBeVisible();
  expect(screen.getByText("unpriced")).toBeVisible();
});

test("the plan filter narrows the table to models with a binding of the selected plan", async () => {
  mockLoads(planOverview());
  const user = userEvent.setup();
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.getByText("model-two")).toBeVisible();

  await user.selectOptions(screen.getByLabelText("Filter by plan"), "included_subscription");
  expect(screen.getByText("model-one")).toBeVisible();
  expect(screen.queryByText("model-two")).not.toBeInTheDocument();

  await user.selectOptions(screen.getByLabelText("Filter by plan"), "unknown");
  expect(screen.queryByText("model-one")).not.toBeInTheDocument();
  expect(screen.getByText("model-two")).toBeVisible();

  await user.selectOptions(screen.getByLabelText("Filter by plan"), "");
  expect(screen.getByText("model-one")).toBeVisible();
  expect(screen.getByText("model-two")).toBeVisible();
});

test("a failed load leaves serving untouched and offers retry without leaking the error", async () => {
  const load = vi
    .spyOn(api.health, "overview")
    .mockRejectedValueOnce(new Error("private upstream body"))
    .mockResolvedValue(overview());
  vi.spyOn(api.routing, "distribution").mockResolvedValue(distribution());
  render(<HealthOverviewPanel />);
  const alert = await screen.findByRole("alert");
  expect(alert).not.toHaveTextContent("private upstream body");
  expect(alert).toHaveTextContent("Serving is unaffected");
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByRole("list", { name: "Health summary" })).toBeVisible();
  expect(within(await outcomeEvidence()).getByText("75% answered")).toBeVisible();
  expect(load).toHaveBeenCalledTimes(2);
});

test("missing evidence reads unknown, not green", async () => {
  const data = overview();
  data.readiness = { status: "unknown", checked_at: "" };
  data.outcomes = { ...data.outcomes, status: "unknown" };
  data.endpoints = { ...data.endpoints, status: "unknown" };
  data.release.last_policy_refresh = null;
  data.release.schema_version = null;
  mockLoads(data, { points: [] });
  render(<HealthOverviewPanel />);
  expect(await screen.findAllByText("Unknown")).not.toHaveLength(0);
  expect(screen.getAllByText("no dated evidence").length).toBeGreaterThan(0);
  expect(screen.queryByText("Ready")).not.toBeInTheDocument();
});

test("an unknown build display reads Unknown, not evidence", async () => {
  const data = overview();
  data.release.display = "unknown";
  mockLoads(data);
  render(<HealthOverviewPanel />);
  await screen.findByText("Ready");
  const release = screen.getByText("Deployed release").closest("div");
  expect(within(release!).getByText("Unknown")).toBeVisible();
  expect(within(release!).queryByText("unknown")).not.toBeInTheDocument();
});

test("a failed saved-endpoint lookup reads unknown and leaves providers unconfirmed", async () => {
  const data = overview();
  data.endpoints = { ...data.endpoints, status: "unknown", configured: 0, by_provider: {} };
  data.catalog.configured_providers = ["alpha"];
  data.catalog.unconfigured_providers = ["beta"];
  data.catalog.models[0].bindings[0].configured = true;
  mockLoads(data);
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.queryByText("0 configured")).not.toBeInTheDocument();
  expect(screen.getByText(/remaining providers are unconfirmed/)).toBeVisible();
  expect(screen.getByText("unconfirmed")).toBeVisible();
  expect(screen.queryByText("not configured")).not.toBeInTheDocument();
});

test("no environment providers and a failed lookup leave configuration unknown", async () => {
  const data = overview();
  data.endpoints = { ...data.endpoints, status: "unknown", configured: 0, by_provider: {} };
  data.catalog.configured_providers = [];
  data.catalog.unconfigured_providers = ["alpha", "beta"];
  data.catalog.models[0].bindings[0].configured = false;
  mockLoads(data);
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.queryByText(/No provider is configured/)).not.toBeInTheDocument();
  expect(screen.getByText(/Provider configuration is unknown/)).toBeVisible();
  expect(screen.getAllByText("unconfirmed")).toHaveLength(2);
});

test("null provider lists render without crashing", async () => {
  const data = overview();
  data.catalog.catalog_providers = null as unknown as string[];
  data.catalog.configured_providers = null as unknown as string[];
  data.catalog.unconfigured_providers = null as unknown as string[];
  mockLoads(data);
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.getByText("1 shown")).toBeVisible();
  expect(screen.getByLabelText("Filter by provider")).toBeVisible();
});

test("status cards keep reliability, unserved operations, rescues and refresh separate", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const cards = await screen.findByRole("list", { name: "Health summary" });
  const items = within(cards).getAllByRole("listitem");
  expect(items).toHaveLength(4);
  expect(within(items[0]).getByText("Serving reliability (24 h)")).toBeVisible();
  expect(within(items[1]).getByText("Unserved operations (24 h)")).toBeVisible();
  expect(within(items[2]).getByText("Active rescues (24 h)")).toBeVisible();
  expect(within(items[3]).getByText("Last policy refresh")).toBeVisible();
  expect(within(items[0]).getByText("75% answered")).toBeVisible();
  expect(within(items[1]).getByText("1")).toBeVisible();
  expect(within(items[2]).getByText("1")).toBeVisible();
  expect(within(items[3]).getByText("2026-12-29 08:55 UTC")).toBeVisible();
});

test("zero traffic renders Unknown on the traffic cards, never a green zero", async () => {
  const data = overview();
  data.outcomes = {
    ...data.outcomes,
    status: "ok",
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
  };
  mockLoads(data);
  render(<HealthOverviewPanel />);
  const cards = await screen.findByRole("list", { name: "Health summary" });
  const items = within(cards).getAllByRole("listitem");
  for (const item of items.slice(0, 3)) {
    expect(within(item).getByText("No traffic")).toBeVisible();
  }
  expect(within(items[3]).getByText("2026-12-29 08:55 UTC")).toBeVisible();
});

test("the collapse gauge names the worst projected model and warns above the cap", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const gauge = await screen.findByRole("region", { name: "Single-model collapse gauge" });
  expect(within(gauge).getByText("70%")).toBeVisible();
  expect(within(gauge).getByText("catalog-model-a")).toBeVisible();
  expect(within(gauge).getByText(/above the 60% single-model cap/)).toBeVisible();
  expect(within(gauge).getByText("Single-model collapse")).toBeVisible();
});

test("the collapse gauge is green when no model exceeds the cap", async () => {
  mockLoads(overview(), {
    anti_collapse_max_share: 0.6,
    points: [
      {
        quality_bias: 0,
        models: [
          { model: "catalog-model-a", share: 0.5 },
          { model: "catalog-model-b", share: 0.5 },
        ],
        projected_cost_per_1k_input_usd: 0.002,
      },
    ],
  });
  render(<HealthOverviewPanel />);
  const gauge = await screen.findByRole("region", { name: "Single-model collapse gauge" });
  expect(within(gauge).getByText("50%")).toBeVisible();
  expect(within(gauge).getByText(/at or below the 60% single-model cap/)).toBeVisible();
  expect(within(gauge).queryByText("Single-model collapse")).not.toBeInTheDocument();
});

test("the collapse gauge judges the projected share against the cap the response reports", async () => {
  mockLoads(overview(), {
    anti_collapse_max_share: 0.45,
    points: [
      {
        quality_bias: 0,
        models: [
          { model: "catalog-model-a", share: 0.5 },
          { model: "catalog-model-b", share: 0.5 },
        ],
        projected_cost_per_1k_input_usd: 0.002,
      },
    ],
  });
  render(<HealthOverviewPanel />);
  const gauge = await screen.findByRole("region", { name: "Single-model collapse gauge" });
  expect(within(gauge).getByText(/above the 45% single-model cap/)).toBeVisible();
  expect(within(gauge).queryByText(/60%/)).not.toBeInTheDocument();
});

test("a share with an unreported cap stays unknown instead of assuming a default cap", async () => {
  mockLoads(overview(), {
    points: [
      {
        quality_bias: 0,
        models: [{ model: "catalog-model-a", share: 0.7 }],
        projected_cost_per_1k_input_usd: 0.002,
      },
    ],
  });
  render(<HealthOverviewPanel />);
  const gauge = await screen.findByRole("region", { name: "Single-model collapse gauge" });
  expect(within(gauge).getByText("70%")).toBeVisible();
  expect(within(gauge).getByText(/did not report/)).toBeVisible();
  expect(within(gauge).queryByText("Single-model collapse")).not.toBeInTheDocument();
  expect(within(gauge).queryByText(/Dashed line/)).not.toBeInTheDocument();
});

test("an unreadable distribution reads Unknown on the gauge, not a healthy zero", async () => {
  const data = overview();
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
  vi.spyOn(api.routing, "distribution").mockRejectedValue(new Error("distribution unavailable"));
  render(<HealthOverviewPanel />);
  await screen.findByText("Ready");
  const gauge = await screen.findByRole("region", { name: "Single-model collapse gauge" });
  expect(within(gauge).getByText("Unknown")).toBeVisible();
  expect(within(gauge).queryByText(/0% of/)).not.toBeInTheDocument();
  expect(within(gauge).getByText(/missing evidence/)).toBeVisible();
});

test("a failed distribution read never hides the request evidence or the release", async () => {
  vi.spyOn(api.health, "overview").mockResolvedValue(overview());
  vi.spyOn(api.routing, "distribution").mockRejectedValue(new Error("private roster body"));
  render(<HealthOverviewPanel />);
  expect(await screen.findByRole("list", { name: "Health summary" })).toBeVisible();
  expect(within(await outcomeEvidence()).getByText("75% answered")).toBeVisible();
  expect(screen.getByText("402-v0.3.42")).toBeVisible();
  const alert = screen.queryByRole("alert");
  if (alert) expect(alert).not.toHaveTextContent("private roster body");
});

test("the Auto distribution lists model bars from the response, never a hardcoded id", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: "Auto-served model distribution" });
  expect(within(section).getAllByText("catalog-model-a").length).toBeGreaterThan(0);
  expect(within(section).getAllByText("catalog-model-b").length).toBeGreaterThan(0);
  expect(within(section).queryByText(/gpt|claude|gemini|grok|qwen/i)).not.toBeInTheDocument();
});

test("the distribution shows the quality-dial range each projected mix covers", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: "Auto-served model distribution" });
  const rows = within(section)
    .getAllByRole("listitem")
    .filter(row => /Quality \d+%/.test(row.textContent ?? ""));
  expect(rows).toHaveLength(2);
  expect(within(rows[0]).getByText(/Quality 0%/)).toBeVisible();
  expect(within(rows[1]).getByText(/Quality 100%/)).toBeVisible();
});

test("catalog folding counts the deployed catalog without naming a model", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: "Catalog and folding" });
  const rows = within(section).getAllByRole("listitem");
  const rowFor = (label: string) => {
    const found = rows.find(row => within(row).queryByText(label) !== null);
    if (!found) throw new Error(`no row for ${label}`);
    return found;
  };
  expect(within(rowFor("Canonical models")).getByText("1")).toBeVisible();
  expect(within(rowFor("Provider bindings")).getByText("2")).toBeVisible();
  expect(within(rowFor("Folded wire ids")).getByText("1")).toBeVisible();
  expect(within(rowFor("Unpriced bindings")).getByText("1")).toBeVisible();
  expect(within(rowFor("Unconfigured bindings")).getByText("1")).toBeVisible();
});

test("reliability anomalies name the exhausted request and the collapse", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: "Reliability anomalies" });
  expect(within(section).getByText(/1 request\(s\) exhausted every route/)).toBeVisible();
  expect(within(section).getByText("Single-model collapse projected")).toBeVisible();
  expect(within(section).getByText(/1 request\(s\) needed a rescue/)).toBeVisible();
});

test("a healthy window reports no anomaly rather than inventing one", async () => {
  const data = overview();
  data.readiness = { status: "ready", checked_at: "2026-12-29T09:00:00Z" };
  data.endpoints = { ...data.endpoints, status: "ok" };
  data.catalog.unconfigured_providers = [];
  data.outcomes.user_requests = {
    recorded: 4,
    answered: 4,
    rescued: 0,
    confirmed_exhausted: 0,
    cancelled: 0,
    predispatch_failed: 0,
    incomplete: 0,
  };
  data.outcomes.ancillary_operations = {
    recorded: 2,
    answered: 2,
    rescued: 0,
    confirmed_exhausted: 0,
    cancelled: 0,
    predispatch_failed: 0,
    incomplete: 0,
  };
  mockLoads(data, {
    anti_collapse_max_share: 0.6,
    points: [
      {
        quality_bias: 0,
        models: [
          { model: "catalog-model-a", share: 0.5 },
          { model: "catalog-model-b", share: 0.5 },
        ],
        projected_cost_per_1k_input_usd: 0.002,
      },
    ],
  });
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: "Reliability anomalies" });
  expect(within(section).getByText("No anomaly in the evidence read")).toBeVisible();
});

test("an unreported anti-collapse cap is named as unknown evidence, not a healthy pool", async () => {
  const data = overview();
  data.endpoints = { ...data.endpoints, status: "ok" };
  data.catalog.unconfigured_providers = [];
  mockLoads(data, {
    points: [
      {
        quality_bias: 0,
        models: [
          { model: "catalog-model-a", share: 0.5 },
          { model: "catalog-model-b", share: 0.5 },
        ],
        projected_cost_per_1k_input_usd: 0.002,
      },
    ],
  });
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: "Reliability anomalies" });
  expect(within(section).getByText("Anti-collapse cap unreported")).toBeVisible();
  expect(within(section).queryByText("No anomaly in the evidence read")).not.toBeInTheDocument();
});

test("the page offers no copyable mutating refresh command", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  await screen.findByText("Ready");
  expect(screen.queryByRole("button", { name: "Copy" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Copied" })).not.toBeInTheDocument();
  expect(screen.queryByText(/nuri_refresh_checklist\.py/)).not.toBeInTheDocument();
  expect(screen.queryByText(/model-discovery/)).not.toBeInTheDocument();
});

test("the refresh button reloads both reads with GETs and writes nothing", async () => {
  const { distributionRead, healthRead } = mockLoads();
  const user = userEvent.setup();
  render(<HealthOverviewPanel />);
  await screen.findByText("Ready");
  expect(healthRead).toHaveBeenCalledTimes(1);
  expect(distributionRead).toHaveBeenCalledTimes(1);
  expect(distributionRead).toHaveBeenCalledWith(21);
  await user.click(screen.getByRole("button", { name: "Refresh" }));
  expect(await screen.findByText("Ready")).toBeVisible();
  expect(healthRead).toHaveBeenCalledTimes(2);
  expect(distributionRead).toHaveBeenCalledTimes(2);
  // The refresh re-reads the same grid: no parameter grows and nothing is sent.
  expect(new Set(distributionRead.mock.calls.map(([grid]) => grid))).toEqual(new Set([21]));
});

test("the page still explains that it is read-only and makes no provider call", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  expect(
    await screen.findByText(/Read-only and admin-only\. Observed service health is separate/),
  ).toBeVisible();
});

function withServedByProvider(served: HealthOverview["outcomes"]["served_by_provider"]) {
  const data = overview();
  data.outcomes = { ...data.outcomes, served_by_provider: served };
  return data;
}

test("served by provider shows the actual serving provider, sample count and window", async () => {
  mockLoads(
    withServedByProvider({
      sample_size: 3,
      providers: [
        { provider: "alpha", requests: 2 },
        { provider: "beta", requests: 1 },
      ],
    }),
  );
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: /Served by provider/ });
  expect(
    within(section).getByText(/Window 2026-12-28 09:00 UTC to 2026-12-29 09:00 UTC/),
  ).toBeVisible();
  expect(within(section).getByText(/3 served user requests attributed/)).toBeVisible();
  const table = within(section).getByRole("table");
  const rows = within(table).getAllByRole("row").slice(1);
  expect(rows.map(row => within(row).getByRole("rowheader").textContent)).toEqual([
    "alpha",
    "beta",
  ]);
  expect(within(rows[0]).getByText("2")).toBeVisible();
  expect(within(rows[0]).getByText("67%")).toBeVisible();
  expect(
    within(section).getByText(/provider of the attempt that actually served it/),
  ).toBeVisible();
  expect(within(section).getByText(/never against the policy-selected plan/)).toBeVisible();
  expect(
    within(section).queryByText(/Configured providers with no served request/),
  ).not.toBeInTheDocument();
});

test("served by provider separates configured providers that served nothing", async () => {
  const data = withServedByProvider({
    sample_size: 1,
    providers: [{ provider: "alpha", requests: 1 }],
  });
  data.outcomes.user_requests = { ...data.outcomes.user_requests!, answered: 1 };
  data.catalog.configured_providers = ["alpha", "beta"];
  mockLoads(data);
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: /Served by provider/ });
  expect(
    within(section).getByText(
      /Configured providers with no served request recorded in this window: beta/,
    ),
  ).toBeVisible();
  expect(within(section).getByText(/absence of evidence in this window/)).toBeVisible();
});

test("served by provider shows unattributed answered requests instead of hiding them", async () => {
  mockLoads(
    withServedByProvider({
      sample_size: 2,
      providers: [{ provider: "alpha", requests: 2 }],
    }),
  );
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: /Served by provider/ });
  expect(
    within(section).getByText(
      /2 served user requests attributed, 1 answered user request not attributed/,
    ),
  ).toBeVisible();
});

test("served by provider reads Unknown without an attribution, never zero", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: /Served by provider/ });
  expect(within(section).getByText("Unknown")).toBeVisible();
  expect(within(section).queryByRole("table")).not.toBeInTheDocument();
  expect(within(section).queryByText(/\d+ served user request/)).not.toBeInTheDocument();
});

test("served by provider reads Evidence unavailable when the outcome read failed", async () => {
  const data = overview();
  data.outcomes = {
    ...data.outcomes,
    status: "unavailable",
    user_requests: {
      recorded: 0,
      answered: 0,
      rescued: 0,
      confirmed_exhausted: 0,
      cancelled: 0,
      predispatch_failed: 0,
      incomplete: 0,
    },
  };
  mockLoads(data);
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: /Served by provider/ });
  expect(within(section).getByText("Evidence unavailable")).toBeVisible();
  expect(within(section).queryByRole("table")).not.toBeInTheDocument();
  expect(within(section).queryByText(/0 served/)).not.toBeInTheDocument();
});

test("served by provider reports zero served traffic as empty, not a zero table", async () => {
  const data = withServedByProvider({ sample_size: 0, providers: [] });
  data.outcomes.user_requests = {
    ...data.outcomes.user_requests!,
    recorded: 0,
    answered: 0,
    rescued: 0,
    confirmed_exhausted: 0,
  };
  mockLoads(data);
  render(<HealthOverviewPanel />);
  const section = await screen.findByRole("region", { name: /Served by provider/ });
  expect(within(section).getByText("No served user requests in this window.")).toBeVisible();
  expect(within(section).queryByRole("table")).not.toBeInTheDocument();
  expect(within(section).queryByText(/0 served/)).not.toBeInTheDocument();
});

test("shows the catalog snapshot time from the checklist as_of, not the request time", async () => {
  const base = overview();
  mockLoads({
    ...base,
    snapshot_time: "2026-12-30T06:00:00Z",
    release: { ...base.release, pool_revision: "unknown" },
    refresh_checklist: {
      status: "ok",
      as_of: "2026-12-30T06:00:00Z",
      max_age_hours: 24,
      overall: "pass",
    },
  });
  render(<HealthOverviewPanel />);
  await screen.findByText("Ready");
  expect(screen.getByText(/catalog snapshot/)).toBeVisible();
  expect(screen.getByText("2026-12-30 06:00 UTC")).toBeVisible();
  expect(screen.getByText(/pool revision: unknown/)).toBeVisible();
});

test("snapshot time and pool revision read unknown without checklist evidence", async () => {
  mockLoads();
  render(<HealthOverviewPanel />);
  await screen.findByText("Ready");
  expect(screen.getByText(/catalog snapshot: unknown/)).toBeVisible();
  expect(screen.getByText(/pool revision: unknown/)).toBeVisible();
});

test("each refresh step shows its in-repo runbook path as non-navigable source text", async () => {
  const base = overview();
  mockLoads({
    ...base,
    steps: base.steps.map(step => ({
      ...step,
      runbook_url: "docs/NURI-REFRESH-CHECKLIST.md#steps-and-their-producers",
    })),
  });
  render(<HealthOverviewPanel />);
  const checklist = await screen.findByRole("list", { name: "Catalog refresh checklist" });
  expect(within(checklist).queryAllByRole("link")).toHaveLength(0);
  const paths = within(checklist).getAllByText(
    "docs/NURI-REFRESH-CHECKLIST.md#steps-and-their-producers",
  );
  expect(paths).toHaveLength(base.steps.length);
  for (const path of paths) {
    expect(path).toBeVisible();
    expect(path.getAttribute("href")).toBeNull();
  }
  expect(screen.queryByRole("button", { name: "Copy" })).not.toBeInTheDocument();
});
