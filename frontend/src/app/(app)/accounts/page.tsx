"use client";

import { AccountsPanel } from "@/components/AccountsPanel";
import { Page } from "@/shared/components/Page";
import { PageHeader } from "@/shared/components/PageHeader";

export default function AccountsPage() {
  return (
    <Page header={<PageHeader left={<h1 className="text-sm font-medium">Accounts</h1>} />}>
      <AccountsPanel />
    </Page>
  );
}
