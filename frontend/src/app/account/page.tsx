import type { Metadata } from "next";

import { WalletAccount } from "@/components/WalletAccount";

export const metadata: Metadata = {
  title: "Wallet account · 402 Router",
  description: "Sign in with a Base wallet to see confirmed 402 Router payments.",
};

export default function AccountPage() {
  return <WalletAccount />;
}
