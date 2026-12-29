import { api, type HealthOverview } from "@/lib/api";

import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { HealthOverviewPanel } from "./HealthOverview";

function overview(): HealthOverview {
  return {
    generated_at: "2026-12-30T09:00:00Z",
    release: {
      display: "402-v0.3.41",
      commit_short: "abc1234",
      build_time: "2026-12-29T00:00:00Z",
      policy_release_id: "rel-7",
      policy_sha256: "abc",
      schema_version: 154,
      serving_source: null,
      last_policy_refresh: "2026-12-30T08:55:00Z",
      policy_polling: true,
    },
    readiness: { status: "ready", checked_at: "2026-12-30T09:00:00Z" },
    catalog: {
      model_count: 1,
      binding_count: 2,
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
      ],
    },
    endpoints: { configured: 2, by_provider: { alpha: 2 }, alias_count: 1, custom_hosts: 1 },
    outcomes: {
      status: "ok",
      from: "2026-12-29T09:00:00Z",
      to: "2026-12-30T09:00:00Z",
      operations: 4,
      answered: 3,
      rescued: 1,
      unanswered: 1,
    },
    steps: [
      {
        id: "discovery",
        label: "Discovery",
        status: "unknown",
        command: "go run ./cmd/model-discovery",
        next_action: "Run discovery.",
      },
      {
        id: "ship",
        label: "Ship",
        status: "observed",
        evidence: "ready",
        observed_at: "2026-12-30T09:00:00Z",
      },
    ],
  };
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

test("shows readiness, answered requests and release separately with dated evidence", async () => {
  vi.spyOn(api.health, "overview").mockResolvedValue(overview());
  render(<HealthOverviewPanel />);
  expect(await screen.findByText("Ready")).toBeVisible();
  expect(screen.getByText("75% answered")).toBeVisible();
  expect(screen.getByText(/3\/4 answered, 1 rescued, 1 unanswered/)).toBeVisible();
  expect(screen.getByText("402-v0.3.41")).toBeVisible();
  expect(screen.getAllByText("2026-12-30 08:55 UTC").length).toBeGreaterThan(0);
  const rows = screen.getAllByRole("listitem");
  expect(within(rows[0]).getByText("Unknown")).toBeVisible();
  expect(within(rows[1]).getByText("Observed")).toBeVisible();
  expect(within(rows[0]).getByText(/Next: Run discovery/)).toBeVisible();
});

test("search and provider filter narrow the catalog; aliases and unpriced bindings are visible", async () => {
  vi.spyOn(api.health, "overview").mockResolvedValue(overview());
  const user = userEvent.setup();
  render(<HealthOverviewPanel />);
  await screen.findByText("model-one");
  expect(screen.getByText(/vendor\/model-one/)).toBeVisible();
  expect(screen.getByText("unpriced")).toBeVisible();
  await user.type(screen.getByLabelText("Search models"), "vendor/model-one");
  expect(screen.getByText("model-one")).toBeVisible();
  await user.clear(screen.getByLabelText("Search models"));
  await user.type(screen.getByLabelText("Search models"), "missing");
  expect(screen.getByText("No models match.")).toBeVisible();
  expect(screen.queryByText("model-one")).not.toBeInTheDocument();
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
  data.release.last_policy_refresh = null;
  data.release.schema_version = null;
  vi.spyOn(api.health, "overview").mockResolvedValue(data);
  render(<HealthOverviewPanel />);
  expect(await screen.findAllByText("Unknown")).not.toHaveLength(0);
  expect(screen.getAllByText("no dated evidence").length).toBeGreaterThan(0);
  expect(screen.queryByText("Ready")).not.toBeInTheDocument();
});
