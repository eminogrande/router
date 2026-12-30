import { api, type HealthOverview } from "@/lib/api";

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
    checklist_command: "python3 scripts/nuri_refresh_checklist.py --discover findings.json",
    steps: [
      {
        id: "discover",
        label: "Discovery",
        status: "unknown",
        command: "go run ./cmd/model-discovery --json findings.json --github-repo ''",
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

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

test("shows readiness, user-facing requests, serving policy and endpoints separately", async () => {
  vi.spyOn(api.health, "overview").mockResolvedValue(overview());
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Ready")).toBeVisible();
  expect(screen.getByText("75% answered")).toBeVisible();
  expect(screen.getByText(/3\/4 answered, 1 rescued, 1 confirmed unanswered/)).toBeVisible();
  expect(screen.getByText("User-facing requests (24 h)")).toBeVisible();
  expect(screen.getByText("Ancillary operations (24 h)")).toBeVisible();
  expect(screen.getByText("Recorded operations (24 h)")).toBeVisible();
  expect(screen.getByText(/3\/4 answered, 1 rescued, 1 unanswered/)).toBeVisible();
  expect(screen.getByText(/1\/2 answered, 1 without a served attempt/)).toBeVisible();
  expect(screen.getByText(/serving policy rel-7/)).toBeVisible();
  expect(screen.queryByText(/pool rel-7/)).not.toBeInTheDocument();
  expect(screen.getByText("2 configured")).toBeVisible();
  expect(screen.getByText("402-v0.3.42")).toBeVisible();
  expect(screen.getByText("2026-12-29 08:55 UTC")).toBeVisible();
  expect(screen.getByText(/last successful policy refresh \(historical\)/)).toBeVisible();
});

test("an older response without request evidence still renders the operation totals", async () => {
  const data = overview();
  delete data.outcomes.user_requests;
  delete data.outcomes.ancillary_operations;
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Recorded operations (24 h)")).toBeVisible();
  expect(screen.getByText(/3\/4 answered, 1 rescued, 1 unanswered/)).toBeVisible();
  expect(screen.queryByText("Ancillary operations (24 h)")).not.toBeInTheDocument();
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
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Ready")).toBeVisible();
  expect(screen.getAllByText("Evidence unavailable")).toHaveLength(3);
  expect(screen.queryByText(/\d+\/\d+ answered/)).not.toBeInTheDocument();
  const ancillaryCell = screen.getByText("Ancillary operations (24 h)").closest("div");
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
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Ready")).toBeVisible();
  expect(screen.getByText("No recorded operations")).toBeVisible();
  expect(screen.getByText("No recorded user requests")).toBeVisible();
  expect(screen.getByText("No recorded ancillary operations")).toBeVisible();
  expect(screen.queryByText(/0\/0/)).not.toBeInTheDocument();
});

test("checklist steps stay unknown and offer safe commands and next actions", async () => {
  vi.spyOn(api.health, "overview").mockResolvedValue(overview());
  render(<HealthOverviewPanel />);
  const rows = await screen.findAllByRole("listitem");
  expect(rows).toHaveLength(2);
  expect(screen.getByText(/This page does not read report files/)).toBeVisible();
  expect(within(rows[0]).getByText("Unknown")).toBeVisible();
  expect(within(rows[0]).getByText("discover")).toBeVisible();
  expect(within(rows[0]).getByText(/Next: Run discovery/)).toBeVisible();
  expect(within(rows[1]).getByText("Unknown")).toBeVisible();
  expect(screen.getByText(/--discover findings\.json/)).toBeVisible();
  expect(screen.queryByText(/pay|billing|charge/i)).not.toBeInTheDocument();
});

test("binding table shows which bindings are configured; search and filters compose", async () => {
  vi.spyOn(api.health, "overview").mockResolvedValue(overview());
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

test("a failed load leaves serving untouched and offers retry without leaking the error", async () => {
  const load = vi
    .spyOn(api.health, "overview")
    .mockRejectedValueOnce(new Error("private upstream body"))
    .mockResolvedValue(overview());
  render(<HealthOverviewPanel />);
  const alert = await screen.findByRole("alert");
  expect(alert).not.toHaveTextContent("private upstream body");
  expect(alert).toHaveTextContent("Serving is unaffected");
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByText("75% answered")).toBeVisible();
  expect(load).toHaveBeenCalledTimes(2);
});

test("missing evidence reads unknown, not green", async () => {
  const data = overview();
  data.readiness = { status: "unknown", checked_at: "" };
  data.outcomes = { ...data.outcomes, status: "unknown" };
  data.endpoints = { ...data.endpoints, status: "unknown" };
  data.release.last_policy_refresh = null;
  data.release.schema_version = null;
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
  render(<HealthOverviewPanel />);
  expect(await screen.findAllByText("Unknown")).not.toHaveLength(0);
  expect(screen.getAllByText("no dated evidence").length).toBeGreaterThan(0);
  expect(screen.queryByText("Ready")).not.toBeInTheDocument();
});

test("an unknown build display reads Unknown, not evidence", async () => {
  const data = overview();
  data.release.display = "unknown";
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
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
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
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
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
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
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.getByText("1 shown")).toBeVisible();
  expect(screen.getByLabelText("Filter by provider")).toBeVisible();
});
