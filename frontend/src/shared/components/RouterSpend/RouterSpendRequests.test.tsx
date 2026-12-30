import { render, waitFor } from "@testing-library/react";

import { selfHostedDataSource } from "../../../lib/selfHostedDataSource";
import { RouterDashboardDataProvider } from "../../data";
import { TooltipProvider } from "../molecules/Tooltip";
import { RouterDashboardStats, SPEND_SUMMARY_CARDS } from "../RouterDashboardStats";
import {
  RouterCostBreakdownChart,
  RouterCostPerRequestChart,
  RouterCumulativeSavingsChart,
  RouterSavingsRateChart,
  RouterSpendByMakerChart,
} from "./RouterSpendCharts";

const fetchMock = vi.fn();

const RANGE = { from: "2026-01-01T00:00:00.000Z", to: "2026-01-08T00:00:00.000Z" };

function json(body: unknown) {
  return new Response(JSON.stringify(body), { status: 200 });
}

function spendResponse(url: URL) {
  if (url.pathname === "/admin/v1/metrics/report-summary") {
    return json({
      comparison_cost_usd: 0,
      comparison_model: "comparison",
      last_request_at: null,
      request_count: 0,
      savings_usd: 0,
      total_cost_usd: 0,
      total_tokens: 0,
    });
  }
  if (url.pathname === "/admin/v1/metrics/series") return json({ values: [] });
  throw new Error(`Unexpected request: ${url}`);
}

function SpendPage() {
  return (
    <>
      <RouterDashboardStats cards={SPEND_SUMMARY_CARDS} range={RANGE} />
      <RouterCostBreakdownChart granularity="day" range={RANGE} />
      <RouterCumulativeSavingsChart granularity="day" range={RANGE} />
      <RouterSavingsRateChart granularity="day" range={RANGE} />
      <RouterCostPerRequestChart granularity="day" range={RANGE} />
      <RouterSpendByMakerChart range={RANGE} />
    </>
  );
}

beforeEach(() => {
  fetchMock.mockReset();
  fetchMock.mockImplementation((input: RequestInfo | URL) =>
    Promise.resolve(spendResponse(new URL(String(input), "http://router.test"))),
  );
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  vi.unstubAllGlobals();
});

function renderSpend(ui: React.ReactElement) {
  return render(
    <RouterDashboardDataProvider dataSource={selfHostedDataSource}>
      <TooltipProvider>{ui}</TooltipProvider>
    </RouterDashboardDataProvider>,
  );
}

test("Spend page loads nine distinct dashboard requests", async () => {
  renderSpend(<SpendPage />);

  // Two summaries (all + routed), current and previous cost-type series,
  // four cost-per-request series, and one maker breakdown.
  await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(9));
  const urls = fetchMock.mock.calls.map(([input]) => new URL(String(input), "http://router.test"));
  const count = (path: string) => urls.filter(url => url.pathname === path).length;
  expect(count("/admin/v1/metrics/report-summary")).toBe(2);
  expect(count("/admin/v1/metrics/series")).toBe(7);
  expect(new Set(urls.map(String)).size).toBe(9);
});

test("the cumulative savings chart does not fetch its unused previous window", async () => {
  renderSpend(<RouterCumulativeSavingsChart granularity="day" range={RANGE} />);

  await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
  const urls = fetchMock.mock.calls.map(([input]) => new URL(String(input), "http://router.test"));
  expect(urls.every(url => !url.searchParams.has("routing_state"))).toBe(true);
  expect(urls.filter(url => url.pathname === "/admin/v1/metrics/series")).toHaveLength(1);
  expect(
    urls.find(url => url.pathname === "/admin/v1/metrics/series")?.searchParams.get("from"),
  ).toBe(RANGE.from);
});
