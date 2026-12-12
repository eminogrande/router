import { api } from "./api";

const fetchMock = vi.fn();

beforeEach(() => {
  fetchMock.mockResolvedValue(
    new Response(JSON.stringify({ accounts: [], account: {}, turns: [] }), { status: 200 }),
  );
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  vi.unstubAllGlobals();
});

function requestedURL() {
  return new URL(String(fetchMock.mock.lastCall?.[0]), "http://router.test");
}

test("accounts list reads /admin/v1/accounts", async () => {
  const result = await api.accounts.list();

  expect(requestedURL().pathname).toBe("/admin/v1/accounts");
  expect(result.accounts).toEqual([]);
});

test("account detail encodes the wallet address", async () => {
  await api.accounts.get("0xabc/def");

  expect(requestedURL().pathname).toBe("/admin/v1/accounts/0xabc%2Fdef");
});
