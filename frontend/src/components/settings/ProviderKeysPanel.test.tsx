import { cleanup, render, screen } from "@testing-library/react";

import { ProviderKeysPanel } from "./ProviderKeysPanel";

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

test("lists the deployment gateway by host and never its credential", async () => {
  stubFetch({
    "/admin/v1/config": CONFIG,
    "/admin/v1/provider-keys": { keys: [] },
    "/admin/v1/excluded-models": { available: [], excluded: [], env_override_active: false },
  });

  render(<ProviderKeysPanel />);

  expect(await screen.findByText("OpenAI-compatible gateway · gateway.example.com")).toBeVisible();
  expect(screen.getByText("Set via OPENAI_GATEWAY_TOKEN")).toBeInTheDocument();
  expect(screen.getByTitle("Unset the env var and restart the router to remove.")).toBeDisabled();
  expect(document.body.textContent).not.toContain("OPENAI_GATEWAY_TOKEN=");
});
