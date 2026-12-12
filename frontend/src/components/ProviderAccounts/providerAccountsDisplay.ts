import type {
  ProviderAccount,
  ProviderAccountCredits,
  ProviderAccountHealth,
  ProviderAccountUsage,
} from "@/lib/api";

const usdFormatter = new Intl.NumberFormat(undefined, {
  currency: "USD",
  maximumFractionDigits: 2,
  style: "currency",
});

const integerFormatter = new Intl.NumberFormat(undefined, { maximumFractionDigits: 0 });

const percentFormatter = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

/** A balance the provider reports, an allowance a subscription reports, or an explicit unknown. */
export function creditsLabel(credits: ProviderAccountCredits): string {
  if (credits.status !== "known") {
    return credits.error_class == null ? "unknown" : `unknown · ${credits.error_class}`;
  }
  if (credits.remaining != null) {
    return `${usdFormatter.format(credits.remaining)} ${credits.currency ?? "USD"} left`;
  }
  if (credits.allowance_remaining_percent != null) {
    return `${percentFormatter.format(credits.allowance_remaining_percent)}% allowance left`;
  }
  return "unknown";
}

export function healthLabel(health: ProviderAccountHealth): string {
  if (health.result === "ok") return "Healthy";
  if (health.result === "error") {
    return health.error_class == null ? "Failing" : `Failing · ${health.error_class}`;
  }
  if (health.result === "unknown") {
    return health.error_class == null ? "Unknown" : `Unknown · ${health.error_class}`;
  }
  return health.result;
}

export function usageLabel(usage: ProviderAccountUsage): string {
  return `${integerFormatter.format(usage.requests)} requests · ${integerFormatter.format(
    usage.tokens,
  )} tokens · ${usdFormatter.format(usage.estimated_cost)} (${percentFormatter.format(
    usage.share_of_total * 100,
  )}%)`;
}

export function accountName(account: ProviderAccount): string {
  return account.provider.replaceAll("_", " ");
}

export function checkedAtLabel(health: ProviderAccountHealth): string {
  if (health.checked_at == null) return "never";
  const checked = new Date(health.checked_at);
  if (Number.isNaN(checked.getTime())) return "never";
  return checked.toLocaleString();
}
