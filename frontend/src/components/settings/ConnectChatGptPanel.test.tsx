import { api } from "@/lib/api";
import { RouterSubscriptionProvider } from "@/shared/data";

import { act, cleanup, render, screen } from "@testing-library/react";

import { ConnectChatGptPanel } from "./ConnectChatGptPanel";

vi.mock("@/lib/api", () => ({
  api: { subscriptionLogins: { start: vi.fn(), complete: vi.fn() } },
}));

const started = {
  login_token: "sealed-token",
  verification_url: "https://auth.openai.com/codex/device",
  user_code: "ABCD-1234",
  poll_interval_seconds: 7,
  expires_at: "2026-12-11T22:00:00Z",
};

afterEach(cleanup);

test("starts a Codex sign-in, shows the code, and completes once approved", async () => {
  vi.mocked(api.subscriptionLogins.start).mockResolvedValue(started);
  vi.mocked(api.subscriptionLogins.complete).mockResolvedValueOnce({ status: "pending" });
  vi.mocked(api.subscriptionLogins.complete).mockResolvedValueOnce({
    id: "account-1",
    provider: RouterSubscriptionProvider.Codex,
    display_name: "dev@example.com",
  });

  render(<ConnectChatGptPanel />);
  await act(async () => {
    screen.getByRole("button", { name: "Connect ChatGPT" }).click();
  });

  expect(api.subscriptionLogins.start).toHaveBeenCalledTimes(1);
  expect(screen.getByRole("link", { name: started.verification_url })).toHaveAttribute(
    "href",
    started.verification_url,
  );
  expect(screen.getByText("ABCD-1234")).toBeInTheDocument();

  const complete = screen.getByRole("button", { name: "Complete connection" });
  await act(async () => {
    complete.click();
  });
  expect(api.subscriptionLogins.complete).toHaveBeenLastCalledWith("sealed-token", "");
  expect(screen.getByRole("status")).toHaveTextContent("Still waiting for approval");

  await act(async () => {
    screen.getByRole("button", { name: "Complete connection" }).click();
  });
  expect(screen.getByText(/Connected dev@example.com/)).toBeInTheDocument();
});

test("shows the server failure when a sign-in cannot start", async () => {
  vi.mocked(api.subscriptionLogins.start).mockRejectedValue(
    new Error('503: {"error":"subscription_login_unavailable"}'),
  );

  render(<ConnectChatGptPanel />);
  await act(async () => {
    screen.getByRole("button", { name: "Connect ChatGPT" }).click();
  });

  expect(screen.getByText(/Subscription login is unavailable/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Connect ChatGPT" })).toBeInTheDocument();
});
