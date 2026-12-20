import { Input } from "@/components/Input";
import { api, type DeployedModel, type EndpointProtocol, type ExternalKey } from "@/lib/api";
import { Button } from "@/shared/components/molecules/Button";
import { Appearance, Intent } from "@/shared/components/types";

import { Plus, Trash2 } from "lucide-react";

import { useId, useRef, useState } from "react";

import { ErrorBanner } from "./shared";

export const PROTOCOL_LABEL = {
  openai: "OpenAI-compatible",
  anthropic: "Anthropic-compatible",
} satisfies Record<EndpointProtocol, string>;

function validBaseURL(value: string) {
  if (!/^https:\/\//i.test(value) || !URL.canParse(value) || /[?#]/.test(value)) return false;
  const url = new URL(value);
  return url.protocol === "https:" && !url.username && !url.password;
}

const emptyRow = { id: "", routerID: "" };

function modelErrorFor(entries: string[][]) {
  if (entries.length > 256) return "Use up to 256 models per endpoint.";
  const seen = new Set<string>();
  for (const [routerID, id] of entries) {
    if (!id) return "Enter a model ID for each router ID.";
    if (seen.has(routerID)) return "Use a different router ID for each model.";
    seen.add(routerID);
    for (const value of [id, routerID]) {
      if (value === "auto" || value === "weave-auto")
        return "Choose a specific model ID for this endpoint.";
      if (!/^[a-zA-Z0-9_][a-zA-Z0-9._:@+~/-]{0,254}$/.test(value)) {
        return "Use a model ID of up to 255 characters with letters, numbers or . _ : @ + ~ / -";
      }
    }
  }
  return null;
}

export function CustomEndpointForm({
  endpoint,
  models,
  onSaved,
  onCancel,
}: {
  endpoint?: ExternalKey;
  models: DeployedModel[];
  onSaved: () => void;
  onCancel?: () => void;
}) {
  const prefix = useId();
  const [name, setName] = useState("");
  const [protocol, setProtocol] = useState<EndpointProtocol>("openai");
  const [url, setURL] = useState("");
  const [key, setKey] = useState("");
  const [rows, setRows] = useState(() =>
    Object.entries(endpoint?.model_aliases ?? {}).map(([routerID, id]) => ({
      id,
      routerID: routerID === id ? "" : routerID,
    })),
  );
  const [found, setFound] = useState<string[] | null>(null);
  const [fetching, setFetching] = useState(false);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const discovery = useRef(0);

  const validURL = validBaseURL(url.trim());
  const ready = !!endpoint || (validURL && !!key.trim());
  const entries = rows
    .filter(row => row.id.trim() || row.routerID.trim())
    .map(row => [row.routerID.trim() || row.id.trim(), row.id.trim()]);
  const selected = new Set(entries.map(([, id]) => id));
  const modelError = modelErrorFor(entries);
  const canSave = ready && (!!endpoint || !!name.trim()) && !modelError && !saving;

  function resetDiscovery() {
    discovery.current++;
    setFetching(false);
    setFound(null);
    setNotice("");
    setError("");
  }

  async function discover() {
    if (!ready) return;
    const request = ++discovery.current;
    setFetching(true);
    setNotice("");
    try {
      const result = endpoint
        ? await api.providerKeys.listUpstreamModels(endpoint.id)
        : await api.providerKeys.discoverModels("custom", key.trim(), url.trim(), protocol);
      if (request !== discovery.current) return;
      const ids = [...new Set(result.models ?? [])];
      setFound(ids);
      if (!ids.length) setNotice("No models found. Enter a model ID manually.");
    } catch {
      if (request === discovery.current) {
        setNotice("Could not list models. Enter IDs manually or save and try again later.");
      }
    } finally {
      if (request === discovery.current) setFetching(false);
    }
  }

  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (!canSave) return;
    setSaving(true);
    setError("");
    try {
      const aliases = Object.fromEntries(entries);
      if (endpoint) {
        await api.providerKeys.updateModelAliases(endpoint.id, aliases);
      } else {
        await api.providerKeys.createEndpoint({
          name: name.trim(),
          protocol,
          base_url: url.trim(),
          key: key.trim(),
          model_aliases: aliases,
        });
        setKey("");
        setName("");
        setURL("");
        setRows([]);
        resetDiscovery();
      }
      onSaved();
    } catch {
      setError(
        endpoint
          ? "Could not save models. Check the model IDs and try again."
          : "Could not save this endpoint. Check the URL and model IDs and try again.",
      );
    } finally {
      setSaving(false);
    }
  }

  const visible = rows.length ? rows : [emptyRow];
  return (
    <form onSubmit={save} autoComplete="off">
      <fieldset className="min-w-0 space-y-3" disabled={saving}>
        {!endpoint && (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Input
              label="Name"
              placeholder="My inference server"
              value={name}
              onChange={e => setName(e.target.value)}
              maxLength={255}
              required
            />
            <div className="flex flex-col gap-1.5">
              <label htmlFor={prefix} className="text-xs font-medium text-foreground">
                API protocol
              </label>
              <select
                id={prefix}
                className="h-9 w-full rounded-md border border-input bg-background px-3 text-sm shadow-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
                value={protocol}
                onChange={e => {
                  resetDiscovery();
                  setProtocol(e.target.value as EndpointProtocol);
                }}
              >
                <option value="openai">{PROTOCOL_LABEL.openai}</option>
                <option value="anthropic">{PROTOCOL_LABEL.anthropic}</option>
              </select>
            </div>
            <Input
              label="Base URL"
              type="url"
              required
              placeholder={protocol === "openai" ? "https://example.com/v1" : "https://example.com"}
              value={url}
              onChange={e => {
                resetDiscovery();
                setURL(e.target.value);
              }}
              error={
                url && !validURL
                  ? "Use an HTTPS URL without credentials, query parameters or a fragment."
                  : undefined
              }
              hint={
                protocol === "openai"
                  ? "The router appends /chat/completions."
                  : "The router appends /v1/messages."
              }
            />
            <Input
              label="API key"
              type="password"
              required
              autoComplete="new-password"
              data-1p-ignore
              data-lpignore="true"
              data-form-type="other"
              value={key}
              onChange={e => {
                resetDiscovery();
                setKey(e.target.value);
              }}
            />
          </div>
        )}
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <p className="text-xs font-medium">Models (optional)</p>
            <p className="text-2xs text-muted-foreground">
              Select models or enter IDs manually. Leave the router ID blank to use the same ID.
            </p>
          </div>
          <Button
            type="button"
            size="sm"
            appearance={Appearance.Hollow}
            disabled={!ready || fetching}
            onClick={discover}
          >
            {fetching ? "Discovering…" : "Discover models"}
          </Button>
        </div>
        {notice && (
          <p role="status" className="text-xs text-wv-status-warning">
            {notice}
          </p>
        )}
        {found && found.length > 0 && (
          <div className="grid max-h-40 gap-1 overflow-y-auto rounded-md border border-border p-2 sm:grid-cols-2">
            {found.map(id => (
              <label
                key={id}
                className="flex min-w-0 items-center gap-2 rounded px-1 py-1 text-xs hover:bg-muted"
              >
                <input
                  type="checkbox"
                  checked={selected.has(id)}
                  onChange={e =>
                    setRows(
                      e.target.checked
                        ? [
                            ...rows.filter(row => row.id.trim() || row.routerID.trim()),
                            { id, routerID: "" },
                          ]
                        : rows.filter(row => row.id.trim() !== id),
                    )
                  }
                />
                <span className="break-all">{id}</span>
              </label>
            ))}
          </div>
        )}
        <datalist id={prefix + "-models"}>
          {models.map(m => (
            <option key={m.model} value={m.model} />
          ))}
        </datalist>
        {visible.map((row, index) => (
          <div
            key={index}
            className="grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] items-end gap-2"
          >
            <Input
              label="Model ID"
              id={prefix + "-model-" + index}
              maxLength={255}
              placeholder="Endpoint model ID"
              value={row.id}
              onChange={e =>
                setRows(visible.map((r, i) => (i === index ? { ...row, id: e.target.value } : r)))
              }
            />
            <Input
              label="Router ID (optional)"
              id={prefix + "-alias-" + index}
              maxLength={255}
              list={prefix + "-models"}
              placeholder={row.id || "Same as model ID"}
              value={row.routerID}
              onChange={e =>
                setRows(
                  visible.map((r, i) => (i === index ? { ...row, routerID: e.target.value } : r)),
                )
              }
            />
            <Button
              type="button"
              size="icon"
              appearance={Appearance.Hollow}
              intent={Intent.Danger}
              aria-label={"Remove model " + (index + 1)}
              disabled={!rows.length}
              onClick={() => setRows(rows.filter((_, i) => i !== index))}
            >
              <Trash2 className="size-3.5" />
            </Button>
          </div>
        ))}
        {modelError && <p className="text-xs text-danger">{modelError}</p>}
        <Button
          type="button"
          appearance={Appearance.Hollow}
          size="sm"
          disabled={!rows.length || !rows.at(-1)?.id.trim()}
          onClick={() => setRows([...rows, emptyRow])}
        >
          <Plus className="size-3.5" /> Add model
        </Button>
        {error && <ErrorBanner>{error}</ErrorBanner>}
        <div className="flex gap-2">
          <Button
            type="submit"
            intent={Intent.Primary}
            appearance={Appearance.Tinted}
            className="!border-brand !bg-brand !text-wv-on-action hover:!bg-brand/90"
            disabled={!canSave}
          >
            {saving ? "Saving…" : endpoint ? "Save models" : "Save endpoint"}
          </Button>
          {onCancel && (
            <Button type="button" appearance={Appearance.Hollow} onClick={onCancel}>
              Cancel
            </Button>
          )}
        </div>
      </fieldset>
    </form>
  );
}
