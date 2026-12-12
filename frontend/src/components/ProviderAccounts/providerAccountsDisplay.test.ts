import { describe, expect, it } from "vitest";

import { creditsLabel, healthLabel, usageLabel } from "./providerAccountsDisplay";

describe("creditsLabel", () => {
  it("shows a reported balance with its currency", () => {
    expect(creditsLabel({ status: "known", remaining: 62.5, currency: "USD" })).toBe(
      "$62.50 USD left",
    );
  });

  it("shows a subscription allowance as a percentage", () => {
    expect(creditsLabel({ status: "known", allowance_remaining_percent: 72 })).toBe(
      "72% allowance left",
    );
  });

  it("never invents a number for an unknown balance", () => {
    expect(creditsLabel({ status: "unknown", error_class: "http_500" })).toBe("unknown · http_500");
    expect(creditsLabel({ status: "unknown" })).toBe("unknown");
  });
});

describe("healthLabel", () => {
  it("names the failure class", () => {
    expect(healthLabel({ result: "ok", checked_at: null })).toBe("Healthy");
    expect(healthLabel({ result: "error", checked_at: null, error_class: "timeout" })).toBe(
      "Failing · timeout",
    );
    expect(
      healthLabel({ result: "unknown", checked_at: null, error_class: "not_configured" }),
    ).toBe("Unknown · not_configured");
  });
});

describe("usageLabel", () => {
  it("reports requests, tokens, cost and share", () => {
    expect(
      usageLabel({ requests: 10, tokens: 1000, estimated_cost: 2, share_of_total: 0.25 }),
    ).toBe("10 requests · 1,000 tokens · $2.00 (25%)");
  });
});
