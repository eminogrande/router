"use client";

import { api, type RouterAccount, type RouterAccountTurn } from "@/lib/api";
import { Card } from "@/shared/components/molecules/Card";

import { useCallback, useEffect, useState } from "react";

const REFRESH_INTERVAL_MS = 30_000;

export function topModel(account: RouterAccount): string {
  let best = "";
  let bestRequests = -1;
  for (const [model, usage] of Object.entries(account.model_usage ?? {})) {
    if (usage.requests > bestRequests) {
      best = model;
      bestRequests = usage.requests;
    }
  }
  return best || "—";
}

export function accountLabel(account: RouterAccount): string {
  if (account.display_name) return account.display_name;
  if (account.id.startsWith("0x") && account.id.length > 12) {
    return `${account.id.slice(0, 6)}…${account.id.slice(-4)}`;
  }
  return account.id;
}

export function formatUSD(value: number): string {
  return `$${(value ?? 0).toFixed(4)}`;
}

function formatTime(iso: string): string {
  const date = new Date(iso);
  return Number.isNaN(date.getTime()) ? iso : date.toLocaleString();
}

function totalTokens(account: RouterAccount): number {
  return (account.input_tokens ?? 0) + (account.output_tokens ?? 0);
}

function ErrorBanner({ message }: { message: string }) {
  return (
    <div className="rounded-md border border-danger/30 bg-danger/5 p-3 text-xs text-danger">
      {message}
    </div>
  );
}

function EmptyHint({ children }: { children: React.ReactNode }) {
  return (
    <div className="rounded-lg border-2 border-dashed border-border-darker px-5 py-8 text-center text-2xs text-muted-foreground">
      {children}
    </div>
  );
}

function TurnsTable({ turns }: { turns: RouterAccountTurn[] }) {
  return (
    <table className="w-full border-collapse text-left text-xs">
      <thead>
        <tr className="border-b border-border text-2xs uppercase tracking-wide text-muted-foreground">
          <th className="px-5 py-2 font-medium">Time</th>
          <th className="px-5 py-2 font-medium">Model</th>
          <th className="px-5 py-2 font-medium">Provider</th>
          <th className="px-5 py-2 text-right font-medium">In / out tokens</th>
          <th className="px-5 py-2 text-right font-medium">Cost</th>
          <th className="px-5 py-2 font-medium">Error</th>
        </tr>
      </thead>
      <tbody>
        {turns.map((turn, index) => (
          <tr key={`${turn.time}-${index}`} className="border-border/50 border-b last:border-b-0">
            <td className="whitespace-nowrap px-5 py-3 text-muted-foreground">
              {formatTime(turn.time)}
            </td>
            <td className="px-5 py-3 font-medium text-foreground">{turn.model || "—"}</td>
            <td className="px-5 py-3 text-muted-foreground">{turn.provider || "—"}</td>
            <td className="px-5 py-3 text-right tabular-nums text-muted-foreground">
              {turn.input_tokens} / {turn.output_tokens}
            </td>
            <td className="px-5 py-3 text-right tabular-nums text-foreground">
              {formatUSD(turn.cost_usd)}
            </td>
            <td className="px-5 py-3 text-danger">{turn.error_class || "—"}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function AccountDetail({ id, onBack }: { id: string; onBack: () => void }) {
  const [account, setAccount] = useState<RouterAccount | null>(null);
  const [turns, setTurns] = useState<RouterAccountTurn[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);

  const load = useCallback(() => {
    api.accounts
      .get(id)
      .then(detail => {
        setAccount(detail.account);
        setTurns(detail.turns ?? []);
        setError(null);
      })
      .catch((err: unknown) => setError(err instanceof Error ? err.message : String(err)))
      .finally(() => setLoading(false));
  }, [id]);

  useEffect(() => {
    load();
    const timer = setInterval(load, REFRESH_INTERVAL_MS);
    return () => clearInterval(timer);
  }, [load]);

  return (
    <div className="flex w-full max-w-content-width flex-col gap-4 p-6">
      <button
        type="button"
        onClick={onBack}
        className="w-fit text-xs text-muted-foreground underline-offset-2 hover:underline"
      >
        ← All accounts
      </button>
      {error && <ErrorBanner message={error} />}
      {account && (
        <Card className="p-0">
          <Card.Header className="border-b border-border px-5 py-3">
            <h2 className="text-sm font-medium text-foreground">{accountLabel(account)}</h2>
            <p className="text-2xs text-muted-foreground">
              {account.id} · {account.kind} · first seen {formatTime(account.first_seen)}
            </p>
          </Card.Header>
          <div className="flex flex-wrap gap-8 px-5 py-4 text-xs">
            <div>
              <p className="text-2xs text-muted-foreground">Requests</p>
              <p className="tabular-nums text-foreground">{account.request_count}</p>
            </div>
            <div>
              <p className="text-2xs text-muted-foreground">Tokens in / out</p>
              <p className="tabular-nums text-foreground">
                {account.input_tokens} / {account.output_tokens}
              </p>
            </div>
            <div>
              <p className="text-2xs text-muted-foreground">Estimated spend</p>
              <p className="tabular-nums text-foreground">
                {formatUSD(account.estimated_spend_usd)}
              </p>
            </div>
            <div>
              <p className="text-2xs text-muted-foreground">Top model</p>
              <p className="text-foreground">{topModel(account)}</p>
            </div>
          </div>
        </Card>
      )}
      <Card className="p-0">
        <Card.Header className="border-b border-border px-5 py-3">
          <h3 className="text-sm font-medium text-foreground">Recent turns</h3>
        </Card.Header>
        {!loading && turns.length === 0 ? (
          <EmptyHint>No turns recorded for this account yet.</EmptyHint>
        ) : (
          <TurnsTable turns={turns} />
        )}
      </Card>
    </div>
  );
}

export function AccountsPanel() {
  const [accounts, setAccounts] = useState<RouterAccount[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [selected, setSelected] = useState<string | null>(null);

  const load = useCallback(() => {
    api.accounts
      .list()
      .then(response => {
        setAccounts(response.accounts ?? []);
        setError(null);
      })
      .catch((err: unknown) => setError(err instanceof Error ? err.message : String(err)))
      .finally(() => setLoading(false));
  }, []);

  useEffect(() => {
    load();
    const timer = setInterval(load, REFRESH_INTERVAL_MS);
    return () => clearInterval(timer);
  }, [load]);

  if (selected) {
    return <AccountDetail id={selected} onBack={() => setSelected(null)} />;
  }

  return (
    <div className="flex w-full max-w-content-width flex-col gap-4 p-6">
      <p className="text-xs text-muted-foreground">
        The paying wallet is the account. Every verified x402 payment and every access token is
        attributed without a login.
      </p>
      {error && <ErrorBanner message={error} />}
      {!loading && accounts.length === 0 ? (
        <EmptyHint>No accounts yet. A paid request or a token request creates one.</EmptyHint>
      ) : (
        <Card className="p-0">
          <table className="w-full border-collapse text-left text-xs">
            <thead>
              <tr className="border-b border-border text-2xs uppercase tracking-wide text-muted-foreground">
                <th className="px-5 py-2 font-medium">Account</th>
                <th className="px-5 py-2 font-medium">Kind</th>
                <th className="px-5 py-2 font-medium">Last seen</th>
                <th className="px-5 py-2 text-right font-medium">Requests</th>
                <th className="px-5 py-2 text-right font-medium">Tokens</th>
                <th className="px-5 py-2 text-right font-medium">Spend</th>
                <th className="px-5 py-2 font-medium">Top model</th>
              </tr>
            </thead>
            <tbody>
              {accounts.map(account => (
                <tr
                  key={account.id}
                  onClick={() => setSelected(account.id)}
                  className="border-border/50 cursor-pointer border-b last:border-b-0 hover:bg-muted/40"
                >
                  <td className="px-5 py-3 font-medium text-foreground">{accountLabel(account)}</td>
                  <td className="px-5 py-3 text-muted-foreground">{account.kind}</td>
                  <td className="whitespace-nowrap px-5 py-3 text-muted-foreground">
                    {formatTime(account.last_seen)}
                  </td>
                  <td className="px-5 py-3 text-right tabular-nums text-foreground">
                    {account.request_count}
                  </td>
                  <td className="px-5 py-3 text-right tabular-nums text-muted-foreground">
                    {totalTokens(account)}
                  </td>
                  <td className="px-5 py-3 text-right tabular-nums text-foreground">
                    {formatUSD(account.estimated_spend_usd)}
                  </td>
                  <td className="px-5 py-3 text-muted-foreground">{topModel(account)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>
      )}
    </div>
  );
}
