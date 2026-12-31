import { RouterMetricGroup, RouterMetricType } from "@/shared/data";

import { api } from "./api";

const fetchMock = vi.fn();

const RANGE = { from: "2026-01-01T00:00:00.000Z", to: "2026-01-08T00:00:00.000Z" };

function json(body: unknown) {
  return new Response(JSON.stringify(body), { status: 200 });
}

function deferred() {
  let resolve: () => void = () => {};
  const promise = new Promise<void>(r => (resolve = r));
  return { promise, resolve };
}

function costSeries(overrides: Partial<Parameters<typeof api.metrics.series>[0]> = {}) {
  return api.metrics.series({
    granularity: "day",
    group: RouterMetricGroup.CostType,
    range: RANGE,
    type: RouterMetricType.Cost,
    ...overrides,
  });
}

beforeEach(() => {
  fetchMock.mockReset();
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  vi.unstubAllGlobals();
});

test("coalesces identical in-flight dashboard reads keyed by the full request path", async () => {
  const gate = deferred();
  fetchMock.mockImplementation(() => gate.promise.then(() => json({ values: [] })));

  const first = costSeries();
  const duplicate = costSeries();
  const otherRange = costSeries({
    range: { from: "2026-02-01T00:00:00.000Z", to: "2026-02-08T00:00:00.000Z" },
  });
  const otherType = costSeries({ type: RouterMetricType.ModelUsage });

  expect(fetchMock).toHaveBeenCalledTimes(3);
  gate.resolve();
  await Promise.all([first, duplicate, otherRange, otherType]);

  const urls = fetchMock.mock.calls.map(([url]) => new URL(String(url), "http://router.test"));
  expect(urls.filter(url => url.searchParams.get("type") === "cost")).toHaveLength(2);
  expect(urls.some(url => url.searchParams.get("from") === "2026-02-01T00:00:00.000Z")).toBe(true);
  expect(urls.some(url => url.searchParams.get("type") === "model_usage")).toBe(true);
});

test("shares the failure of an in-flight read and lets the next read retry", async () => {
  const gate = deferred();
  fetchMock.mockImplementationOnce(() =>
    gate.promise.then(() => {
      throw new Error("offline");
    }),
  );

  const first = costSeries();
  const duplicate = costSeries();
  gate.resolve();
  await expect(first).rejects.toThrow("offline");
  await expect(duplicate).rejects.toThrow("offline");
  expect(fetchMock).toHaveBeenCalledTimes(1);

  fetchMock.mockImplementationOnce(() => Promise.resolve(json({ values: [] })));
  await expect(costSeries()).resolves.toEqual({ values: [] });
  expect(fetchMock).toHaveBeenCalledTimes(2);
});

test("does not share an in-flight read across a tenant login boundary", async () => {
  const oldTenant = deferred();
  fetchMock.mockImplementation((input: RequestInfo | URL) => {
    const path = String(input);
    if (path.includes("/auth/logout")) return Promise.resolve(json({ ok: true }));
    return oldTenant.promise.then(() => json({ values: [{ group: null, time: null, value: 1 }] }));
  });

  const beforeLogout = costSeries();
  await api.auth.logout();
  fetchMock.mockImplementation(() =>
    Promise.resolve(json({ values: [{ group: null, time: null, value: 2 }] })),
  );
  const afterLogout = costSeries();
  oldTenant.resolve();

  await expect(beforeLogout).resolves.toMatchObject({ values: [{ value: 1 }] });
  await expect(afterLogout).resolves.toMatchObject({ values: [{ value: 2 }] });
  const seriesCalls = fetchMock.mock.calls.filter(([url]) =>
    String(url).includes("/metrics/series"),
  );
  expect(seriesCalls).toHaveLength(2);
});

test("does not serve a settled response to a later caller", async () => {
  fetchMock
    .mockImplementationOnce(() =>
      Promise.resolve(json({ values: [{ group: null, time: null, value: 1 }] })),
    )
    .mockImplementationOnce(() =>
      Promise.resolve(json({ values: [{ group: null, time: null, value: 2 }] })),
    );

  const first = await costSeries();
  const second = await costSeries();

  expect(first.values[0]?.value).toBe(1);
  expect(second.values[0]?.value).toBe(2);
  expect(fetchMock).toHaveBeenCalledTimes(2);
});

test("reads the routing distribution projection from the existing read route", async () => {
  fetchMock.mockImplementation(() => Promise.resolve(json({ points: [] })));
  await api.routing.distribution(5);
  const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
  const parsed = new URL(url, "http://router.test");
  expect(parsed.pathname).toBe("/v1/router/routing-distribution");
  expect(parsed.searchParams.get("grid")).toBe("5");
  expect((init.method ?? "GET").toUpperCase()).toBe("GET");
  expect(init.credentials).toBe("include");
});

test("the distribution read defaults to a grid and never writes", async () => {
  fetchMock.mockImplementation(() => Promise.resolve(json({ points: [] })));
  await api.routing.distribution();
  const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
  expect(new URL(url, "http://router.test").searchParams.get("grid")).toBe("21");
  expect(init.body).toBeUndefined();
});
