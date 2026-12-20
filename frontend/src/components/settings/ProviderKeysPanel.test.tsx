import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ProviderKeysPanel } from "./ProviderKeysPanel";

const base = "/admin/v1/provider-keys";
const secret = "synthetic-test-key";

function dashboard({ enabled = true, offline = false } = {}) {
  let keys: Record<string, unknown>[] = [];
  const fetchMock = vi.fn(async (url: string, init: RequestInit) => {
    if (url.endsWith("/config")) return Response.json({ supports_custom_endpoints: enabled });
    if (url.endsWith("/excluded-models")) return Response.json({ available: [] });
    if (url === base && !init.method) return Response.json({ keys });
    if (url === base && init.method === "POST") {
      const { name, protocol, base_url, model_aliases } = JSON.parse(String(init.body));
      const id = String(keys.length + 1);
      const provider = "custom_" + (protocol === "openai" ? "oai_" : "ant_") + id.padStart(20, "0");
      const saved = { id, name, protocol, provider, base_url, model_aliases };
      keys = [...keys, saved];
      return Response.json(saved);
    }
    if (url.endsWith("/discover-models") || url.endsWith("/models")) {
      return offline
        ? new Response(secret, { status: 503 })
        : Response.json({ models: ["example/alpha", "example/beta"] });
    }
    if (init.method === "DELETE") {
      keys = keys.filter(k => url !== base + "/" + k.id);
      return new Response(null, { status: 204 });
    }
    if (init.method === "PUT" && url.endsWith("/model-aliases")) {
      const saved = { ...keys[0], ...JSON.parse(String(init.body)) };
      keys = [saved];
      return Response.json(saved);
    }
    throw new Error("Unexpected request");
  });
  vi.stubGlobal("fetch", fetchMock);
  render(<ProviderKeysPanel />);
  return fetchMock;
}

function fill(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

const button = (name: string) => screen.getByRole("button", { name });

async function add(name: string, protocol = "openai") {
  await userEvent.click(await screen.findByRole("button", { name: "Add custom endpoint" }));
  fill("Name", name);
  fill("API protocol", protocol);
  fill("Base URL", "https://example.test/v1");
  fill("API key", secret);
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

test("discovers on demand and saves only selected models on the requested protocol", async () => {
  const fetchMock = dashboard();
  await add("Primary", "anthropic");
  expect(screen.getByLabelText("API key")).toHaveAttribute("type", "password");
  const endpoint = {
    provider: "custom",
    protocol: "anthropic",
    base_url: "https://example.test/v1",
    key: secret,
  };
  await userEvent.click(button("Discover models"));
  expect(fetchMock).toHaveBeenCalledWith(
    base + "/discover-models",
    expect.objectContaining({
      method: "POST",
      body: expect.any(String),
    }),
  );
  const body = (url: string) =>
    JSON.parse(
      String(
        fetchMock.mock.calls.find(([path, init]) => path === url && init.method === "POST")?.[1]
          .body,
      ),
    );
  expect(body(base + "/discover-models")).toMatchObject(endpoint);
  await userEvent.click(await screen.findByRole("checkbox", { name: "example/beta" }));
  fill("Router ID (optional)", "canonical");
  await userEvent.click(button("Save endpoint"));
  await screen.findByText("Primary");
  expect(body(base)).toMatchObject({
    ...endpoint,
    name: "Primary",
    model_aliases: { canonical: "example/beta" },
  });
  expect(screen.queryByText(/custom_ant_/)).not.toBeInTheDocument();
  expect(screen.queryByDisplayValue(secret)).not.toBeInTheDocument();

  await userEvent.click(button("Edit models"));
  await userEvent.click(button("Discover models"));
  expect(fetchMock).toHaveBeenCalledWith(
    base + "/1/models",
    expect.objectContaining({ credentials: "include" }),
  );
  await userEvent.click(await screen.findByRole("checkbox", { name: "example/alpha" }));
  await userEvent.click(button("Save models"));
  expect(fetchMock).toHaveBeenCalledWith(
    base + "/1/model-aliases",
    expect.objectContaining({
      method: "PUT",
      body: JSON.stringify({
        model_aliases: { canonical: "example/beta", "example/alpha": "example/alpha" },
      }),
    }),
  );
});

test("allows manual IDs after failed discovery and removes one of two independent endpoints", async () => {
  const fetchMock = dashboard({ offline: true });
  await add("First");
  await userEvent.click(button("Discover models"));
  await screen.findByText(/could not list models/i);
  expect(screen.queryByText(new RegExp(secret))).not.toBeInTheDocument();
  fill("Model ID", "MyModel:v2");
  await userEvent.click(button("Save endpoint"));
  await screen.findByText("First");
  const created = fetchMock.mock.calls.find(
    ([url, init]) => url === base && init.method === "POST",
  );
  expect(JSON.parse(String(created?.[1].body))).toMatchObject({
    provider: "custom",
    protocol: "openai",
    model_aliases: { "MyModel:v2": "MyModel:v2" },
  });
  await add("Second");
  await userEvent.click(button("Save endpoint"));
  await screen.findByText("Second");
  expect(screen.getByText("First")).toBeInTheDocument();
  await userEvent.click(button("Remove First"));
  await waitFor(() => expect(screen.queryByText("First")).not.toBeInTheDocument());
  expect(screen.getByText("Second")).toBeInTheDocument();
  expect(fetchMock).toHaveBeenCalledWith(
    base + "/1",
    expect.objectContaining({ method: "DELETE" }),
  );
  expect(fetchMock.mock.calls.filter(([url]) => url.endsWith("/discover-models"))).toHaveLength(1);
});

test("never sends a key to an unsafe URL and prevents duplicate router IDs", async () => {
  dashboard();
  await add("Test");
  for (const url of [
    "http://example.test",
    "https://name:pass@example.test",
    "https://example.test?token=123",
    "https://example.test#fragment",
  ]) {
    fill("Base URL", url);
    expect(button("Discover models")).toBeDisabled();
    expect(button("Save endpoint")).toBeDisabled();
  }
  fill("Base URL", "https://example.test/api");
  fill("Model ID", "invalid id");
  expect(button("Save endpoint")).toBeDisabled();
  fill("Model ID", "auto");
  expect(button("Save endpoint")).toBeDisabled();
  fill("Model ID", "custom/name");
  await userEvent.click(button("Add model"));
  fireEvent.change(screen.getAllByLabelText("Model ID")[1], { target: { value: "custom/name" } });
  expect(button("Save endpoint")).toBeDisabled();
});

test("keeps the provider key form available on deployments without custom endpoint support", async () => {
  dashboard({ enabled: false });
  expect(await screen.findByRole("button", { name: "Save key" })).toBeDisabled();
  expect(screen.queryByRole("button", { name: "Add custom endpoint" })).not.toBeInTheDocument();
});
