import type { RouterAccount } from "@/lib/api";

import { accountLabel, formatUSD, topModel } from "./AccountsPanel";

const base: RouterAccount = {
  id: "0x1234567890abcdef1234567890abcdef12345678",
  kind: "wallet",
  first_seen: "2026-01-01T00:00:00Z",
  last_seen: "2026-01-02T00:00:00Z",
  request_count: 3,
  input_tokens: 100,
  output_tokens: 50,
  estimated_spend_usd: 0.123456,
  model_usage: {
    "model-a": { requests: 1, input_tokens: 10, output_tokens: 5, spend_usd: 0.01 },
    "model-b": { requests: 2, input_tokens: 90, output_tokens: 45, spend_usd: 0.11 },
  },
};

test("top model is the model with the most requests", () => {
  expect(topModel(base)).toBe("model-b");
  expect(topModel({ ...base, model_usage: {} })).toBe("—");
});

test("wallet accounts are shown as a shortened address unless named", () => {
  expect(accountLabel(base)).toBe("0x1234…5678");
  expect(accountLabel({ ...base, display_name: "friend" })).toBe("friend");
  expect(accountLabel({ ...base, id: "token:key_ab", kind: "token" })).toBe("token:key_ab");
});

test("spend is shown with four decimals", () => {
  expect(formatUSD(0.123456)).toBe("$0.1235");
  expect(formatUSD(0)).toBe("$0.0000");
});
