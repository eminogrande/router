"use client";

import { api, type ProviderAccount, type ProviderAccountsResponse } from "@/lib/api";
import { Text } from "@/shared/components/atoms/Text";
import { Card } from "@/shared/components/molecules/Card";

import { useEffect, useState } from "react";

import {
  accountName,
  checkedAtLabel,
  creditsLabel,
  healthLabel,
  usageLabel,
} from "./providerAccountsDisplay";

const CELL_CLASS = "px-3 py-2 align-top";
const HEADER_CLASS = "px-3 py-2 font-normal";

type LoadState =
  | { kind: "loading" }
  | { kind: "error"; message: string }
  | { kind: "loaded"; value: ProviderAccountsResponse };

export function RouterProviderAccounts() {
  const [state, setState] = useState<LoadState>({ kind: "loading" });

  useEffect(() => {
    let cancelled = false;
    api
      .providerAccounts()
      .then(value => {
        if (!cancelled) setState({ kind: "loaded", value });
      })
      .catch((error: unknown) => {
        if (!cancelled) {
          setState({ kind: "error", message: error instanceof Error ? error.message : "failed" });
        }
      });
    return () => {
      cancelled = true;
    };
  }, []);

  return (
    <div className="flex w-full max-w-content-width flex-col gap-6 p-6">
      <section aria-labelledby="provider-accounts-heading">
        <Card>
          <Card.Title id="provider-accounts-heading" variant="h4">
            Connected inference accounts
          </Card.Title>
          <Text className="mt-1 text-caption text-wv-secondary">
            Every provider this router can reach, what it costs us, and what it still has.
          </Text>
          {state.kind === "loading" && (
            <Text className="mt-3 text-caption text-wv-secondary">Loading accounts…</Text>
          )}
          {state.kind === "error" && (
            <Text className="mt-3 text-caption text-wv-secondary">
              Could not load provider accounts: {state.message}
            </Text>
          )}
          {state.kind === "loaded" && <AccountsTable accounts={state.value.accounts} />}
        </Card>
      </section>
      <section aria-labelledby="provider-turns-heading">
        <Card>
          <Card.Title id="provider-turns-heading" variant="h4">
            Who served what
          </Card.Title>
          <Text className="mt-1 text-caption text-wv-secondary">
            Recent turns with the model and the provider that actually served them.
          </Text>
          {state.kind === "loaded" && <TurnsTable turns={state.value.recent_turns} />}
        </Card>
      </section>
    </div>
  );
}

function AccountsTable({ accounts }: { accounts: readonly ProviderAccount[] }) {
  if (accounts.length === 0) {
    return <Text className="mt-3 text-caption text-wv-secondary">No providers connected.</Text>;
  }
  return (
    <div className="mt-3 overflow-x-auto">
      <table aria-labelledby="provider-accounts-heading" className="w-full min-w-[48rem] text-left">
        <thead className="text-caption text-wv-secondary">
          <tr>
            <th scope="col" className={HEADER_CLASS}>
              Provider
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Configured
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Health
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Credits
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Last 24h
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Last 7 days
            </th>
          </tr>
        </thead>
        <tbody>
          {accounts.map(account => (
            <tr key={account.provider} className="border-t border-wv-subtle">
              <th scope="row" className={`${CELL_CLASS} font-normal`}>
                <Text className="text-body font-medium">{accountName(account)}</Text>
                <Text className="text-caption text-wv-secondary">{account.base_host}</Text>
              </th>
              <td className={CELL_CLASS}>{account.configured ? "yes" : "no"}</td>
              <td className={CELL_CLASS}>
                <Text className="text-body">{healthLabel(account.health)}</Text>
                <Text className="text-caption text-wv-secondary">
                  {checkedAtLabel(account.health)}
                </Text>
              </td>
              <td className={CELL_CLASS}>{creditsLabel(account.credits)}</td>
              <td className={CELL_CLASS}>{usageLabel(account.usage_24h)}</td>
              <td className={CELL_CLASS}>{usageLabel(account.usage_7d)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function TurnsTable({ turns }: { turns: ProviderAccountsResponse["recent_turns"] }) {
  if (turns.length === 0) {
    return <Text className="mt-3 text-caption text-wv-secondary">No turns recorded yet.</Text>;
  }
  return (
    <div className="mt-3 overflow-x-auto">
      <table aria-labelledby="provider-turns-heading" className="w-full min-w-[36rem] text-left">
        <thead className="text-caption text-wv-secondary">
          <tr>
            <th scope="col" className={HEADER_CLASS}>
              Time
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Requested
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Served model
            </th>
            <th scope="col" className={HEADER_CLASS}>
              Served by
            </th>
          </tr>
        </thead>
        <tbody>
          {turns.map(turn => (
            <tr key={turn.request_id} className="border-t border-wv-subtle">
              <td className={CELL_CLASS}>{new Date(turn.timestamp).toLocaleString()}</td>
              <td className={CELL_CLASS}>{turn.requested_model}</td>
              <td className={CELL_CLASS}>{turn.model}</td>
              <td className={CELL_CLASS}>{turn.provider}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
