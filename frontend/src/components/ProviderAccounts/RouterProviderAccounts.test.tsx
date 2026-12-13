import { api, type ProviderAccountsResponse } from "@/lib/api";

import { act, cleanup, render, screen, within } from "@testing-library/react";

import { RouterProviderAccounts } from "./RouterProviderAccounts";

const response: ProviderAccountsResponse = {
  accounts: [
    {
      provider: "openrouter",
      base_host: "openrouter.ai",
      configured: true,
      health: { result: "ok", checked_at: "2026-12-12T08:00:00Z" },
      credits: { status: "known", remaining: 62.5, currency: "USD" },
      usage_24h: { requests: 10, tokens: 1000, estimated_cost: 2, share_of_total: 0.25 },
      usage_7d: { requests: 70, tokens: 7000, estimated_cost: 14, share_of_total: 0.7 },
    },
    {
      provider: "minimax",
      base_host: "api.minimax.io",
      configured: true,
      health: { result: "error", checked_at: "2026-12-12T08:00:00Z", error_class: "http_500" },
      credits: { status: "unknown", error_class: "not_exposed" },
      usage_24h: { requests: 30, tokens: 3000, estimated_cost: 6, share_of_total: 0.75 },
      usage_7d: { requests: 30, tokens: 3000, estimated_cost: 6, share_of_total: 0.3 },
    },
    {
      provider: "codex_subscription",
      base_host: "chatgpt.com",
      configured: true,
      health: { result: "active", checked_at: "2026-12-12T07:00:00Z" },
      credits: { status: "known", allowance_remaining_percent: 72 },
      usage_24h: { requests: 4, tokens: 400, estimated_cost: 1, share_of_total: 0.1 },
      usage_7d: { requests: 40, tokens: 4000, estimated_cost: 10, share_of_total: 0.2 },
    },
  ],
  recent_turns: [
    {
      timestamp: "2026-12-12T07:59:00Z",
      request_id: "req-1",
      requested_model: "auto",
      model: "minimax/minimax-m4",
      provider: "minimax",
    },
  ],
};

beforeEach(() => {
  vi.spyOn(api, "providerAccounts").mockResolvedValue(response);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

async function renderAccounts() {
  render(<RouterProviderAccounts />);
  await act(async () => {});
}

test("lists every connected account with credits, health and usage", async () => {
  await renderAccounts();

  const table = within(screen.getByRole("table", { name: "Connected inference accounts" }));
  expect(table.getAllByRole("columnheader").map(header => header.textContent)).toEqual([
    "Provider",
    "Configured",
    "Health",
    "Credits",
    "Last 24h",
    "Last 7 days",
  ]);

  const openRouter = within(table.getByRole("rowheader", { name: /openrouter/ }).closest("tr")!);
  expect(openRouter.getByText("openrouter.ai")).toBeVisible();
  expect(openRouter.getByText("yes")).toBeVisible();
  expect(openRouter.getByText("Healthy")).toBeVisible();
  expect(openRouter.getByText("$62.50 USD left")).toBeVisible();
  expect(openRouter.getByText(/10 requests · 1,000 tokens · \$2\.00 \(25%\)/)).toBeVisible();

  const miniMax = within(table.getByRole("rowheader", { name: /minimax/ }).closest("tr")!);
  expect(miniMax.getByText("Failing · http_500")).toBeVisible();
  expect(miniMax.getByText("unknown · not_exposed")).toBeVisible();

  const codex = within(table.getByRole("rowheader", { name: /codex subscription/ }).closest("tr")!);
  expect(codex.getByText("72% allowance left")).toBeVisible();
});

test("shows which provider actually served each recent turn", async () => {
  await renderAccounts();

  const turns = within(screen.getByRole("table", { name: "Who served what" }));
  const row = within(turns.getByRole("cell", { name: "minimax/minimax-m4" }).closest("tr")!);
  expect(row.getByRole("cell", { name: "minimax" })).toBeVisible();
  expect(row.getByRole("cell", { name: "auto" })).toBeVisible();
});

test("explains a failed load instead of rendering an empty page", async () => {
  vi.spyOn(api, "providerAccounts").mockRejectedValue(new Error("500: boom"));

  await renderAccounts();

  expect(screen.getByText(/Could not load provider accounts: 500: boom/)).toBeVisible();
});
