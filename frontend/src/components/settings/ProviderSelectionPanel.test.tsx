import { cleanup, fireEvent, render, screen } from "@testing-library/react";

import { ProviderSelectionPanel } from "./ProviderSelectionPanel";

const CONFIG = {
  sticky_decision_ttl_ms: "0",
  otel_enabled: false,
  dev_mode: false,
  env_provider_keys: ["openai_gateway"],
  deployment_providers: [
    {
      provider: "openai_gateway",
      base_url_host: "gateway.example.com",
      models: ["moonshotai/kimi-k3.1"],
    },
  ],
};

const EXCLUDED_PROVIDERS = {
  available: ["fireworks"],
  excluded: [],
  env_override_active: false,
};

function stubFetch(routes: Record<string, unknown>) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const path = new URL(String(input), "http://router.test").pathname;
    const body = routes[path];
    if (body === undefined) return new Response("not found", { status: 404 });
    return new Response(JSON.stringify(body), { status: 200 });
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

test("shows a deployment gateway read-only, named by its upstream host", async () => {
  stubFetch({
    "/admin/v1/config": CONFIG,
    "/admin/v1/excluded-providers": EXCLUDED_PROVIDERS,
  });

  render(<ProviderSelectionPanel />);

  const gateway = await screen.findByLabelText("OpenAI-compatible gateway · gateway.example.com");
  expect(gateway).toBeChecked();
  expect(gateway).toBeDisabled();
  expect(screen.getByText("Deployment provider · not excludable")).toBeInTheDocument();

  const fireworks = screen.getByLabelText("fireworks");
  expect(fireworks).toBeEnabled();
  fireEvent.click(gateway);
  expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
});
