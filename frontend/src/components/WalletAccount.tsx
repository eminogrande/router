"use client";

import { ExternalIcon, ExternalIconType } from "@/shared/components/atoms/ExternalIcon";

import { useEffect, useRef, useState } from "react";

const BASE_CHAIN_ID = "0x2105";
const BASE_CHAIN_DECIMAL = 8453;
const ADDRESS_PATTERN = /^0x[0-9a-fA-F]{40}$/;
const SIGN_IN = "View my confirmed 402 Router payments. No transaction or spending approval.";
const CHANGED = "Wallet changed. Sign in with your current account.";

interface WalletRequestArgs {
  method: string;
  params?: unknown[];
}

type AccountsListener = (accounts: unknown) => void;

interface InjectedWallet {
  request(args: WalletRequestArgs): Promise<unknown>;
  on?(event: "accountsChanged", listener: AccountsListener): void;
  removeListener?(event: "accountsChanged", listener: AccountsListener): void;
}

declare global {
  interface Window {
    ethereum?: InjectedWallet;
  }
}

interface WalletAccountRecord {
  address: string;
  payments: number;
  lastPaid: string | null;
}

function readAccount(value: unknown): WalletAccountRecord | null {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return null;
  const { address, last_paid: lastPaid, payments } = value as Record<string, unknown>;
  if (typeof address !== "string" || !ADDRESS_PATTERN.test(address)) return null;
  if (typeof payments !== "number" || !Number.isInteger(payments) || payments < 0) return null;
  if (lastPaid !== null && typeof lastPaid !== "string") return null;
  if (typeof lastPaid === "string" && Number.isNaN(Date.parse(lastPaid))) return null;
  return { address, lastPaid: lastPaid ?? null, payments };
}

function firstAddress(value: unknown): string | null {
  if (!Array.isArray(value)) return null;
  const first: unknown = value[0];
  if (typeof first !== "string") return null;
  const address = first.trim();
  return ADDRESS_PATTERN.test(address) ? address : null;
}

function isBaseChain(value: unknown): boolean {
  if (typeof value === "string") return value.toLowerCase() === BASE_CHAIN_ID;
  if (typeof value === "number") return value === BASE_CHAIN_DECIMAL;
  return false;
}

function utf8Hex(value: string): string {
  const bytes = new TextEncoder().encode(value);
  return "0x" + Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
}

function signInMessage(message: unknown, address: string): message is string {
  if (typeof message !== "string") return false;
  const lines = message.split("\n");
  return (
    lines.length === 11 &&
    lines[0] === `${window.location.host} wants you to sign in with your Ethereum account:` &&
    lines[1].toLowerCase() === address.toLowerCase() &&
    lines[2] === "" &&
    lines[3] === SIGN_IN &&
    lines[4] === "" &&
    lines[5] === `URI: ${window.location.origin}/ui/account` &&
    lines[6] === "Version: 1" &&
    lines[7] === "Chain ID: 8453" &&
    /^Nonce: [a-zA-Z0-9]{8,}$/.test(lines[8]) &&
    /^Issued At: [0-9T:Z-]+$/.test(lines[9]) &&
    /^Expiration Time: [0-9T:Z-]+$/.test(lines[10])
  );
}

function request(path = "", method = "GET", body?: unknown) {
  return fetch("/v1/account" + path, {
    method,
    cache: "no-store",
    credentials: "same-origin",
    redirect: "error",
    ...(body
      ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }
      : {}),
  });
}

export function WalletAccount() {
  const [account, setAccount] = useState<WalletAccountRecord | null>(null);
  const [status, setStatus] = useState<"loading" | "ready" | "unavailable" | "signing" | "leaving">(
    "loading",
  );
  const [error, setError] = useState("");
  const current = useRef("");
  const epoch = useRef(0);

  const [refresh, setRefresh] = useState(0);
  function reload() {
    setStatus("loading");
    setRefresh(n => n + 1);
  }
  useEffect(() => {
    const generation = epoch;
    const sequence = ++generation.current;
    void request()
      .then(async resp => {
        const saved = resp.ok ? readAccount(await resp.json()) : null;
        if (sequence !== generation.current) return;
        setError("");
        if (resp.status !== 401 && !saved) throw new Error();
        if (current.current && saved && current.current !== saved.address.toLowerCase()) {
          setError(CHANGED);
          setAccount(null);
        } else {
          current.current = saved?.address.toLowerCase() ?? "";
          setAccount(saved);
        }
        setStatus("ready");
      })
      .catch(() => {
        if (sequence === generation.current) setStatus("unavailable");
      });
    const wallet = window.ethereum;
    const changed = (value: unknown) => {
      const next = firstAddress(value)?.toLowerCase() ?? "";
      if (current.current && current.current === next) return;
      const previous = current.current;
      current.current = next;
      if (!previous && next) return;
      epoch.current++;
      setAccount(null);
      setStatus("ready");
      setError(CHANGED);
      void request("/session", "DELETE").catch(() => undefined);
    };
    wallet?.on?.("accountsChanged", changed);
    return () => {
      generation.current++;
      wallet?.removeListener?.("accountsChanged", changed);
    };
  }, [refresh]);

  async function signIn() {
    const wallet = window.ethereum;
    if (!wallet) {
      setError("Open this page in a browser with a Base wallet.");
      return;
    }
    setStatus("signing");
    setError("");
    const sequence = ++epoch.current;
    try {
      const address = firstAddress(await wallet.request({ method: "eth_requestAccounts" }));
      if (!address || sequence !== epoch.current) throw new Error();
      current.current = address.toLowerCase();
      if (!isBaseChain(await wallet.request({ method: "eth_chainId" }))) {
        setError("Switch your wallet to Base and try again.");
        return;
      }
      const challenge = await request("/challenge", "POST", { address });
      if (challenge.status === 429) {
        setError("Too many attempts. Please wait a minute.");
        return;
      }
      if (!challenge.ok) throw new Error();
      const { message } = await challenge.json();
      if (sequence !== epoch.current || !signInMessage(message, address)) throw new Error();
      const signature = await wallet.request({
        method: "personal_sign",
        params: [utf8Hex(message), address],
      });
      if (sequence !== epoch.current || typeof signature !== "string") throw new Error();
      const response = await request("/session", "POST", { signature });
      if (!response.ok) throw new Error();
      const result = readAccount(await response.json());
      if (
        !result ||
        result.address.toLowerCase() !== address.toLowerCase() ||
        sequence !== epoch.current
      ) {
        await request("/session", "DELETE");
        throw new Error();
      }
      setAccount(result);
    } catch {
      if (sequence === epoch.current)
        setError("Couldn't verify your wallet. Try signing in again.");
    } finally {
      if (sequence === epoch.current) setStatus("ready");
    }
  }

  async function signOut() {
    const sequence = ++epoch.current;
    setStatus("leaving");
    setError("");
    try {
      const response = await request("/session", "DELETE");
      if (!response.ok) throw new Error();
      current.current = "";
      setAccount(null);
    } catch {
      setError("Couldn't sign out. Please retry.");
    } finally {
      if (sequence === epoch.current) setStatus("ready");
    }
  }

  const busy = status !== "ready";
  const button =
    "rounded-lg bg-[#ffd60a] px-4 py-2 text-sm font-semibold text-black hover:brightness-95 disabled:opacity-50";
  return (
    <main className="h-full overflow-y-auto bg-background text-foreground">
      <div className="mx-auto flex min-h-full max-w-xl flex-col justify-center gap-6 px-5 py-12">
        <header className="flex items-center justify-between gap-2 text-sm">
          <p className="flex items-center gap-2 font-semibold">
            <ExternalIcon type={ExternalIconType.WeaveRouter} className="size-8" alt="" />
            402 Router
          </p>
          <span className="text-muted-foreground">USDC · Base</span>
        </header>
        <section
          className="rounded-2xl border border-border-darker p-6 shadow-sm"
          aria-live="polite"
        >
          <h1 className="mb-4 text-2xl font-semibold tracking-tight">Your wallet account</h1>
          {status === "loading" ? (
            <p>Checking your session…</p>
          ) : status === "unavailable" ? (
            <>
              <p className="mb-4">Wallet accounts are unavailable</p>
              <button className={button} onClick={reload}>
                Retry
              </button>
            </>
          ) : account ? (
            <>
              <code className="block break-all text-sm">{account.address}</code>
              <dl className="my-6 grid gap-4 rounded-xl bg-muted p-4 sm:grid-cols-2">
                <div>
                  <dt className="text-xs text-muted-foreground">Confirmed payments</dt>
                  <dd className="mt-1 font-semibold tabular-nums">
                    {account.payments.toLocaleString()}
                  </dd>
                </div>
                <div>
                  <dt className="text-xs text-muted-foreground">Last payment</dt>
                  <dd className="mt-1 text-sm">
                    {account.lastPaid ? (
                      <time dateTime={account.lastPaid}>
                        {new Date(account.lastPaid).toISOString().slice(0, 16).replace("T", " ")}{" "}
                        UTC
                      </time>
                    ) : (
                      "No payments yet"
                    )}
                  </dd>
                </div>
              </dl>
              <div className="flex items-center gap-4">
                <button className={button} disabled={busy} onClick={reload}>
                  Refresh
                </button>
                <button
                  disabled={busy}
                  className="text-sm hover:underline"
                  onClick={() => void signOut()}
                >
                  Sign out
                </button>
              </div>
            </>
          ) : (
            <>
              <p className="mb-6 text-sm text-muted-foreground">
                Connect the wallet you paid with to see your confirmed payments.
              </p>
              <button className={button} disabled={busy} onClick={() => void signIn()}>
                {busy ? "Waiting for wallet…" : "Sign in with wallet"}
              </button>
            </>
          )}
          {error && (
            <p role="alert" className="mt-4 text-sm text-danger">
              {error}
            </p>
          )}
        </section>
        <footer className="space-y-1 text-xs leading-5 text-muted-foreground">
          <p>Your signature only signs you in. It does not approve spending.</p>
          <p>Confirmed payments since tracking began. No balances or pending payments.</p>
        </footer>
      </div>
    </main>
  );
}
