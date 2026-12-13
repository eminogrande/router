import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { WalletAccount } from "./WalletAccount";

const ADDRESS = "0x" + "12".repeat(20);
const OTHER_ADDRESS = "0x" + "34".repeat(20);
const CHALLENGE = `${window.location.host} wants you to sign in with your Ethereum account:\n${ADDRESS}\n\nView my confirmed 402 Router payments. No transaction or spending approval.\n\nURI: ${window.location.origin}/ui/account\nVersion: 1\nChain ID: 8453\nNonce: 12345678\nIssued At: 2026-12-12T08:00:00Z\nExpiration Time: 2026-12-12T08:03:00Z`;
const SIGNATURE = "0x" + "ab".repeat(65);

interface WalletRequestArgs {
  method: string;
  params?: unknown[];
}

type AccountsHandler = (accounts: unknown) => void;

const fetchMock = vi.fn(
  async (_input: RequestInfo | URL, _init?: RequestInit): Promise<Response> =>
    new Response(null, { status: 401 }),
);

beforeEach(() => {
  fetchMock.mockReset();
  fetchMock.mockResolvedValue(new Response(null, { status: 401 }));
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json" },
    status,
  });
}

function accountResponse(
  overrides: Partial<{ address: string; payments: number; last_paid: string | null }> = {},
) {
  return {
    address: ADDRESS,
    payments: 3,
    last_paid: "2026-12-12T08:00:00Z",
    ...overrides,
  };
}

function utf8Hex(value: string) {
  const bytes = new TextEncoder().encode(value);
  return "0x" + Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
}

function createWallet() {
  let accountsHandler: AccountsHandler | null = null;
  const request = vi.fn<(args: WalletRequestArgs) => Promise<unknown>>();
  const on = vi.fn((event: string, handler: AccountsHandler) => {
    if (event === "accountsChanged") accountsHandler = handler;
  });
  const removeListener = vi.fn();

  return {
    provider: { on, removeListener, request },
    request,
    emitAccountsChanged(accounts: unknown) {
      if (accountsHandler !== null) accountsHandler(accounts);
    },
  };
}

function callFor(path: string, method: string) {
  return fetchMock.mock.calls.find(
    ([input, init]) => String(input) === path && (init?.method ?? "GET") === method,
  );
}

test("restores a server session without touching the wallet", async () => {
  const wallet = createWallet();
  vi.stubGlobal("ethereum", wallet.provider);
  const setItem = vi.spyOn(Storage.prototype, "setItem");
  fetchMock.mockResolvedValueOnce(jsonResponse(accountResponse()));

  render(<WalletAccount />);

  expect(await screen.findByText(ADDRESS)).toBeVisible();
  expect(screen.getByText("3")).toBeVisible();
  expect(screen.getByText("2026-12-12 08:00 UTC")).toBeVisible();
  expect(screen.getByText(/only signs you in/i)).toBeVisible();
  expect(screen.getByText(/No balances or pending payments/i)).toBeVisible();

  expect(wallet.request).not.toHaveBeenCalled();
  expect(setItem).not.toHaveBeenCalled();
  expect(fetchMock).toHaveBeenCalledTimes(1);
  expect(fetchMock.mock.calls[0]).toMatchObject([
    "/v1/account",
    { cache: "no-store", credentials: "same-origin" },
  ]);
});

test("rejects a wallet on another chain without switching or signing", async () => {
  const wallet = createWallet();
  vi.stubGlobal("ethereum", wallet.provider);
  wallet.request.mockImplementation(async ({ method }) => {
    if (method === "eth_requestAccounts") return [ADDRESS];
    if (method === "eth_chainId") return "0x1";
    throw new Error("unexpected wallet method");
  });

  render(<WalletAccount />);
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Sign in with wallet" }));

  expect(await screen.findByRole("alert")).toHaveTextContent(/Base/);
  expect(wallet.request.mock.calls.map(([args]) => args.method)).toEqual([
    "eth_requestAccounts",
    "eth_chainId",
  ]);
  expect(callFor("/v1/account/challenge", "POST")).toBeUndefined();
});

test("never signs arbitrary server text or a challenge for another site", async () => {
  const wallet = createWallet();
  vi.stubGlobal("ethereum", wallet.provider);
  wallet.request.mockResolvedValueOnce([ADDRESS]).mockResolvedValueOnce("0x2105");
  fetchMock
    .mockResolvedValueOnce(new Response(null, { status: 401 }))
    .mockResolvedValueOnce(
      jsonResponse({ message: CHALLENGE.replace(window.location.host, "other.example") }),
    );
  render(<WalletAccount />);
  await userEvent.setup().click(await screen.findByRole("button", { name: "Sign in with wallet" }));
  expect(await screen.findByRole("alert")).toBeVisible();
  expect(wallet.request).toHaveBeenCalledTimes(2);
  expect(callFor("/v1/account/session", "POST")).toBeUndefined();
});

test("signs the hex-encoded challenge and shows confirmed payments", async () => {
  const wallet = createWallet();
  vi.stubGlobal("ethereum", wallet.provider);
  wallet.request.mockImplementation(async ({ method }) => {
    if (method === "eth_requestAccounts") return [ADDRESS];
    if (method === "eth_chainId") return "0x2105";
    if (method === "personal_sign") return SIGNATURE;
    throw new Error("unexpected wallet method");
  });
  fetchMock.mockImplementation(async (input, init) => {
    const path = String(input);
    const method = init?.method ?? "GET";
    if (path === "/v1/account" && method === "GET") return new Response(null, { status: 401 });
    if (path === "/v1/account/challenge") return jsonResponse({ message: CHALLENGE });
    if (path === "/v1/account/session" && method === "POST") {
      return jsonResponse(accountResponse());
    }
    throw new Error(`unexpected request ${method} ${path}`);
  });

  render(<WalletAccount />);
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Sign in with wallet" }));

  expect(await screen.findByText(ADDRESS)).toBeVisible();
  expect(screen.getByText("3")).toBeVisible();
  expect(screen.getByText("2026-12-12 08:00 UTC")).toBeVisible();

  const signCall = wallet.request.mock.calls.find(([args]) => args.method === "personal_sign");
  expect(signCall?.[0]).toEqual({
    method: "personal_sign",
    params: [utf8Hex(CHALLENGE), ADDRESS],
  });

  const challengeCall = callFor("/v1/account/challenge", "POST");
  expect(challengeCall?.[1]).toMatchObject({
    cache: "no-store",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
  expect(JSON.parse(String(challengeCall?.[1]?.body))).toEqual({ address: ADDRESS });

  const sessionCall = callFor("/v1/account/session", "POST");
  expect(sessionCall?.[1]).toMatchObject({
    cache: "no-store",
    credentials: "same-origin",
    method: "POST",
  });
  expect(JSON.parse(String(sessionCall?.[1]?.body))).toEqual({ signature: SIGNATURE });
  expect(fetchMock.mock.calls.every(([input]) => String(input).startsWith("/v1/account"))).toBe(
    true,
  );
});

test("clears the account and ends the session when the wallet account changes", async () => {
  const wallet = createWallet();
  vi.stubGlobal("ethereum", wallet.provider);
  wallet.request.mockImplementation(async ({ method }) => {
    if (method === "eth_requestAccounts") return [ADDRESS];
    if (method === "eth_chainId") return "0x2105";
    if (method === "personal_sign") return SIGNATURE;
    throw new Error("unexpected wallet method");
  });
  fetchMock.mockImplementation(async (input, init) => {
    const path = String(input);
    const method = init?.method ?? "GET";
    if (path === "/v1/account" && method === "GET") return new Response(null, { status: 401 });
    if (path === "/v1/account/challenge") return jsonResponse({ message: CHALLENGE });
    if (path === "/v1/account/session" && method === "POST") {
      return jsonResponse(accountResponse());
    }
    if (path === "/v1/account/session" && method === "DELETE") {
      return new Response(null, { status: 204 });
    }
    throw new Error(`unexpected request ${method} ${path}`);
  });

  render(<WalletAccount />);
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Sign in with wallet" }));
  expect(await screen.findByText(ADDRESS)).toBeVisible();

  act(() => wallet.emitAccountsChanged([OTHER_ADDRESS]));

  expect(await screen.findByRole("button", { name: "Sign in with wallet" })).toBeVisible();
  expect(screen.queryByText(ADDRESS)).not.toBeInTheDocument();
  expect(screen.queryByText("Confirmed payments")).not.toBeInTheDocument();
  expect(screen.getByText(/Wallet changed/i)).toBeVisible();
  expect(wallet.request.mock.calls.map(([args]) => args.method)).toEqual([
    "eth_requestAccounts",
    "eth_chainId",
    "personal_sign",
  ]);
  await waitFor(() =>
    expect(callFor("/v1/account/session", "DELETE")?.[1]).toMatchObject({
      credentials: "same-origin",
      method: "DELETE",
    }),
  );
});

test("signs out with DELETE and removes the account data", async () => {
  fetchMock
    .mockResolvedValueOnce(jsonResponse(accountResponse()))
    .mockResolvedValueOnce(new Response(null, { status: 204 }));

  render(<WalletAccount />);
  expect(await screen.findByText(ADDRESS)).toBeVisible();

  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Sign out" }));

  expect(await screen.findByRole("button", { name: "Sign in with wallet" })).toBeVisible();
  expect(screen.queryByText(ADDRESS)).not.toBeInTheDocument();
  expect(callFor("/v1/account/session", "DELETE")?.[1]).toMatchObject({
    credentials: "same-origin",
    method: "DELETE",
  });
});

test("shows an unavailable state for 503 and retries the session read", async () => {
  fetchMock
    .mockResolvedValueOnce(new Response(null, { status: 503 }))
    .mockResolvedValueOnce(jsonResponse(accountResponse()));

  render(<WalletAccount />);

  expect(await screen.findByText("Wallet accounts are unavailable")).toBeVisible();
  expect(screen.queryByRole("button", { name: "Sign in with wallet" })).not.toBeInTheDocument();

  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Retry" }));

  expect(await screen.findByText(ADDRESS)).toBeVisible();
  expect(fetchMock).toHaveBeenCalledTimes(2);
});
