"use client";

import { api, type PaidWalletsResponse } from "@/lib/api";
import { Card } from "@/shared/components/molecules/Card";

import { useEffect, useState } from "react";

export function PaidWallets() {
  const [data, setData] = useState<PaidWalletsResponse | "error" | null>(null);
  const [revision, refresh] = useState(0);
  useEffect(() => {
    let cancelled = false;
    api
      .paidWallets()
      .then(result => {
        if (!cancelled) setData(result);
      })
      .catch(() => {
        if (!cancelled) setData("error");
      });
    return () => {
      cancelled = true;
    };
  }, [revision]);

  return (
    <div className="flex w-full max-w-content-width flex-col gap-6 p-6">
      <Card>
        <div className="flex items-center justify-between gap-3">
          <Card.Title id="wallets-title" variant="h4">
            Paying wallets
          </Card.Title>
          <button
            type="button"
            disabled={!data}
            onClick={() => {
              setData(null);
              refresh(n => n + 1);
            }}
            className="rounded-md border border-wv-subtle px-3 py-1 text-caption hover:underline disabled:opacity-50"
          >
            {data === "error" ? "Retry" : "Refresh"}
          </button>
        </div>
        <p className="mt-1 text-caption text-wv-secondary">
          Each wallet that pays in USDC on Base is one account. Replaying a receipt does not count
          as another payment.
        </p>
        <div className="mt-4 text-body" aria-live="polite">
          {!data ? (
            <p>Loading wallets…</p>
          ) : data === "error" ? (
            <p role="alert">Could not load paying wallets.</p>
          ) : !data.enabled ? (
            <p>Wallet payments are disabled on this router.</p>
          ) : !data.wallets.length ? (
            <p>No confirmed payments since wallet tracking began.</p>
          ) : (
            <div className="overflow-x-auto">
              <table aria-labelledby="wallets-title" className="w-full text-left">
                <thead className="text-caption text-wv-secondary">
                  <tr>
                    <th className="py-2 pr-3 font-normal" scope="col">
                      Payer address
                    </th>
                    <th scope="col" className="px-3 py-2 text-right font-normal">
                      Payments
                    </th>
                    <th className="py-2 pl-3 font-normal" scope="col">
                      Last payment
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {data.wallets.map(row => (
                    <tr key={row.address} className="border-t border-wv-subtle">
                      <th
                        scope="row"
                        className="select-all whitespace-nowrap py-3 pr-3 font-mono text-caption font-normal"
                      >
                        {row.address}
                      </th>
                      <td className="px-3 py-3 text-right tabular-nums">
                        {row.payments.toLocaleString()}
                      </td>
                      <td className="whitespace-nowrap py-3 pl-3">
                        <time dateTime={row.last_paid}>
                          {new Date(row.last_paid).toISOString().slice(0, 16).replace("T", " ")} UTC
                        </time>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              <p className="mt-3 text-caption text-wv-secondary">
                Up to 50 most recent accounts. Only confirmed payments since tracking began are
                included, not free chats or provider costs.
              </p>
            </div>
          )}
        </div>
      </Card>
    </div>
  );
}
