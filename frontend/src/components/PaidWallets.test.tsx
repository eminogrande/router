import { api } from "@/lib/api";

import { cleanup, render, screen } from "@testing-library/react";

import { PaidWallets } from "./PaidWallets";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

test("shows the verified payer, not the receiving wallet or provider balance", async () => {
  const address = "0x" + "1".repeat(40);
  vi.spyOn(api, "paidWallets").mockResolvedValue({
    enabled: true,
    wallets: [{ address, payments: 3, last_paid: "2026-12-12T08:00:00Z" }],
  });
  render(<PaidWallets />);
  expect(await screen.findByText(address)).toBeVisible();
  expect(screen.getByRole("cell", { name: "3" })).toBeVisible();
  expect(screen.getByText("2026-12-12 08:00 UTC")).toBeVisible();
});

test("distinguishes no settlements from an outage and handles retry", async () => {
  const load = vi
    .spyOn(api, "paidWallets")
    .mockRejectedValueOnce(new Error("private"))
    .mockResolvedValue({ enabled: true, wallets: [] });
  render(<PaidWallets />);
  expect(await screen.findByRole("alert")).not.toHaveTextContent("private");
  screen.getByRole("button", { name: "Retry" }).click();
  expect(await screen.findByText(/No confirmed payments/)).toBeVisible();
  expect(load).toHaveBeenCalledTimes(2);
});
