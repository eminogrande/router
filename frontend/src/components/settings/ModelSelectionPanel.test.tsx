import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";

import { ModelSelectionPanel } from "./ModelSelectionPanel";

const CONFIG = {
  sticky_decision_ttl_ms: "0",
  otel_enabled: false,
  dev_mode: false,
  env_provider_keys: ["openai_gateway"],
  deployment_providers: [
    {
      provider: "openai_gateway",
      base_url_host: "gateway.example.com",
      models: ["moonshotai/kimi-k3.1", "z-ai/glm-5.4"],
    },
  ],
};

const EXCLUDED_MODELS = {
  available: [
    { model: "moonshotai/kimi-k3.1", provider: "fireworks" },
    { model: "gpt-5", provider: "openai" },
  ],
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

test("lists a deployment gateway's models under its upstream host", async () => {
  stubFetch({
    "/admin/v1/config": CONFIG,
    "/admin/v1/excluded-models": EXCLUDED_MODELS,
  });

  render(<ModelSelectionPanel />);

  const heading = await screen.findByText("OpenAI-compatible gateway · gateway.example.com");
  const group = within(heading.parentElement as HTMLElement);
  expect(group.getByLabelText("moonshotai/kimi-k3.1")).toBeChecked();
  expect(group.getByLabelText("z-ai/glm-5.4")).toBeChecked();
  expect(group.queryByLabelText("gpt-5")).toBeNull();
  // The model keeps its catalog group too; exclusion is per model, not per provider.
  expect(screen.getAllByLabelText("moonshotai/kimi-k3.1")).toHaveLength(2);
});

test("unchecking a gateway model saves the model exclusion", async () => {
  const fetchMock = stubFetch({
    "/admin/v1/config": CONFIG,
    "/admin/v1/excluded-models": EXCLUDED_MODELS,
  });

  render(<ModelSelectionPanel />);

  const heading = await screen.findByText("OpenAI-compatible gateway · gateway.example.com");
  const group = within(heading.parentElement as HTMLElement);
  fireEvent.click(group.getByLabelText("z-ai/glm-5.4"));

  const save = screen.getByRole("button", { name: "Save" });
  expect(save).toBeEnabled();
  fireEvent.click(save);

  await waitFor(() =>
    expect(fetchMock).toHaveBeenCalledWith(
      "/admin/v1/excluded-models",
      expect.objectContaining({
        method: "PUT",
        body: JSON.stringify({ excluded: ["z-ai/glm-5.4"] }),
      }),
    ),
  );
});

test("keeps the catalog groups when the config request fails", async () => {
  stubFetch({ "/admin/v1/excluded-models": EXCLUDED_MODELS });

  render(<ModelSelectionPanel />);

  expect(await screen.findByText("fireworks")).toBeInTheDocument();
  expect(screen.queryByText("OpenAI-compatible gateway · gateway.example.com")).toBeNull();
});
