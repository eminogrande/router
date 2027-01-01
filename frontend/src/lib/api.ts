import type {
  RouterMetricSeries,
  RouterMetricSeriesRequest,
  RouterRoutingState,
  RouterSubscriptionProvider,
  RouterSubscriptionSeatState,
} from "@/shared/data";
import type {
  AnthropicFederationConfig,
  APIKey,
  APIKeyScope,
  EndpointProtocol,
  ExcludedModelsResponse,
  ExcludedProvidersResponse,
  ExternalKey,
  IssueAPIKeyResponse,
  MeResponse,
  MetricsDetails,
  MetricsModelBreakdown,
  MetricsSummary,
  MetricsTimeseries,
  OnboardingStatus,
  ProviderAuthType,
  RouterConfig,
  RoutingPreferencesResponse,
} from "@/shared/data/types";

export type * from "@/shared/data/types";

export interface PaidWalletsResponse {
  enabled: boolean;
  wallets: { address: string; payments: number; last_paid: string }[];
}

const BASE = "/admin/v1";

const inFlightReads = new Map<string, Promise<unknown>>();

async function fetchJSON<T>(path: string, init?: RequestInit, base = BASE): Promise<T> {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    ...((init?.headers as Record<string, string>) ?? {}),
  };
  const res = await fetch(`${base}${path}`, {
    ...init,
    credentials: "include",
    headers,
  });
  if (res.status === 401 && typeof window !== "undefined") {
    // Session expired or never authenticated — bounce to login. The
    // (app) layout's auth gate handles the same case on initial load,
    // but in-flight calls (chart refreshes, mutations) need their own
    // bounce so users don't sit on a broken page.
    if (!window.location.pathname.startsWith("/ui/login")) {
      // Strip the /ui basePath so Next's router.replace() doesn't re-prepend
      // it after login (which would yield /ui/ui/...). Anything outside the
      // basePath isn't an app path; default to /dashboard.
      const path = window.location.pathname;
      const internal = path.startsWith("/ui/") ? path.slice(3) : "/dashboard";
      const next = encodeURIComponent(internal);
      window.location.href = `/ui/login?next=${next}`;
      throw new Error("401: redirecting to login");
    }
  }
  if (!res.ok) {
    const body = await res.text();
    throw new Error(`${res.status}: ${body}`);
  }
  if (res.status === 204) return undefined as T;
  return res.json() as Promise<T>;
}

/**
 * Coalesces identical dashboard telemetry GETs that are in flight at the same
 * time. The key is the full request path, including the query string, so
 * different filters and ranges never share; settled reads are evicted so
 * refreshes stay fresh.
 */
function request<T>(path: string, init?: RequestInit, base = BASE): Promise<T> {
  const method = (init?.method ?? "GET").toUpperCase();
  if (method !== "GET" || !path.startsWith("/metrics/")) {
    // A write can change the session or the data a read returns; reads still
    // in flight must not answer requests issued after it.
    if (method !== "GET") inFlightReads.clear();
    return fetchJSON<T>(path, init, base);
  }
  const existing = inFlightReads.get(path);
  if (existing) return existing as Promise<T>;
  const shared = fetchJSON<T>(path, init, base).finally(() => {
    if (inFlightReads.get(path) === shared) inFlightReads.delete(path);
  });
  inFlightReads.set(path, shared);
  return shared;
}

export const api = {
  auth: {
    me: () => request<MeResponse>("/auth/me"),
    login: (password: string) =>
      request<{ ok: boolean; expires_at: string }>("/auth/login", {
        method: "POST",
        body: JSON.stringify({ password }),
      }),
    logout: () => request<{ ok: boolean }>("/auth/logout", { method: "POST" }),
  },
  metrics: {
    summary: (from?: string, to?: string) => {
      const params = new URLSearchParams();
      if (from) params.set("from", from);
      if (to) params.set("to", to);
      const qs = params.toString();
      return request<MetricsSummary>(`/metrics/summary${qs ? `?${qs}` : ""}`);
    },
    timeseries: (granularity: "hour" | "day" | "week", from?: string, to?: string) => {
      const params = new URLSearchParams({ granularity });
      if (from) params.set("from", from);
      if (to) params.set("to", to);
      return request<MetricsTimeseries>(`/metrics/timeseries?${params.toString()}`);
    },
    details: (from: string, to: string, limit: number = 100) => {
      const params = new URLSearchParams({ from, to, limit: String(limit) });
      return request<MetricsDetails>(`/metrics/details?${params.toString()}`);
    },
    modelBreakdown: (granularity: "hour" | "day" | "week", from?: string, to?: string) => {
      const params = new URLSearchParams({ granularity });
      if (from) params.set("from", from);
      if (to) params.set("to", to);
      return request<MetricsModelBreakdown>(`/metrics/model-breakdown?${params.toString()}`);
    },
    series: ({ billing, granularity, group, range, type }: RouterMetricSeriesRequest) => {
      const params = new URLSearchParams({ granularity: granularity ?? "total", type });
      if (billing) params.set("billing", billing);
      if (group) params.set("group", group);
      params.set("from", range.from);
      params.set("to", range.to);
      return request<RouterMetricSeries>(`/metrics/series?${params.toString()}`);
    },
    people: () => request<PeopleResponse>("/metrics/people"),
    individuals: (granularity: "hour" | "day" | "week", from: string, to: string) =>
      request<IndividualsResponse>(
        `/metrics/individuals?${new URLSearchParams({ from, granularity, to }).toString()}`,
      ),
    drillDown: (params: URLSearchParams) =>
      request<DrillDownResponse>(`/metrics/drill-down?${params.toString()}`),
    reportSummary: (from: string, to: string, routingState?: RouterRoutingState) => {
      const params = new URLSearchParams({ from, to });
      if (routingState) params.set("routing_state", routingState);
      return request<ReportSummaryResponse>(`/metrics/report-summary?${params.toString()}`);
    },
  },
  health: {
    overview: () => request<HealthOverview>("/health", { cache: "no-store" }),
  },
  routing: {
    /**
     * The Auto projection over the quality dial, from the same Go scorer that
     * serves. Read-only: the route takes a grid size and nothing else, and it
     * is mounted at the app root, not under the admin prefix.
     */
    distribution: (grid: number = DEFAULT_DISTRIBUTION_GRID) =>
      request<RoutingDistributionResponse>(
        `/v1/router/routing-distribution?${new URLSearchParams({ grid: String(grid) })}`,
        { cache: "no-store" },
        "",
      ),
  },
  subscriptionPool: () => request<SubscriptionPoolResponse>("/subscription-pool"),
  providerAccounts: () => request<ProviderAccountsResponse>("/provider-accounts"),
  paidWallets: () => request<PaidWalletsResponse>("/paid-wallets", { cache: "no-store" }),
  keys: {
    list: () => request<{ keys: APIKey[] }>("/keys"),
    issue: (name?: string, scope: APIKeyScope = "routing") =>
      request<IssueAPIKeyResponse>("/keys", {
        method: "POST",
        body: JSON.stringify({ name: name ?? "", scope }),
      }),
    // Soft-deletes the named key and issues a replacement in one round-trip.
    // The previous token stops working immediately. Carries forward the
    // previous key's name server-side.
    rotate: (id: string) => request<IssueAPIKeyResponse>(`/keys/${id}/rotate`, { method: "POST" }),
    delete: (id: string) => request<void>(`/keys/${id}`, { method: "DELETE" }),
  },
  providerKeys: {
    list: () => request<{ keys: ExternalKey[] }>("/provider-keys"),
    createEndpoint: (endpoint: {
      protocol: EndpointProtocol;
      name: string;
      key: string;
      base_url: string;
      model_aliases: Record<string, string>;
    }) =>
      request<ExternalKey>("/provider-keys", {
        method: "POST",
        body: JSON.stringify({ provider: "custom", ...endpoint }),
      }),
    upsert: (
      provider: string,
      key: string,
      name?: string,
      baseURL?: string,
      modelAliases?: Record<string, string>,
      auth?: {
        type: ProviderAuthType;
        account?: string;
        user?: string;
        federationConfig?: AnthropicFederationConfig;
      },
    ) =>
      request<ExternalKey>("/provider-keys", {
        method: "POST",
        body: JSON.stringify({
          provider,
          key,
          name,
          base_url: baseURL,
          model_aliases: modelAliases,
          auth_type: auth?.type ?? "bearer",
          federation_config: auth?.federationConfig,
          auth_account: auth?.account,
          auth_user: auth?.user,
        }),
      }),
    // Replaces the alias map in place; the stored secret is untouched, so
    // retargeting model names doesn't need the credential re-entered.
    updateModelAliases: (id: string, modelAliases: Record<string, string>) =>
      request<ExternalKey>(`/provider-keys/${id}/model-aliases`, {
        method: "PUT",
        body: JSON.stringify({ model_aliases: modelAliases }),
      }),
    delete: (id: string) => request<void>(`/provider-keys/${id}`, { method: "DELETE" }),
    // Lists the model IDs a saved key's endpoint publishes.
    listUpstreamModels: (id: string) =>
      request<{ models: string[] }>(`/provider-keys/${id}/models`),
    // Lists an endpoint's models before the key is saved; the credential is
    // used for the one upstream call and never persisted.
    discoverModels: (
      provider: string,
      key: string,
      baseURL?: string,
      protocol?: EndpointProtocol,
    ) =>
      request<{ models: string[] }>("/provider-keys/discover-models", {
        method: "POST",
        body: JSON.stringify({ provider, key, base_url: baseURL, protocol }),
      }),
  },
  config: {
    get: () => request<RouterConfig>("/config"),
  },
  onboarding: {
    get: () => request<OnboardingStatus>("/onboarding"),
  },
  excludedModels: {
    get: () => request<ExcludedModelsResponse>("/excluded-models"),
    update: (excluded: string[]) =>
      request<ExcludedModelsResponse>("/excluded-models", {
        method: "PUT",
        body: JSON.stringify({ excluded }),
      }),
  },
  excludedProviders: {
    get: () => request<ExcludedProvidersResponse>("/excluded-providers"),
    update: (excluded: string[]) =>
      request<ExcludedProvidersResponse>("/excluded-providers", {
        method: "PUT",
        body: JSON.stringify({ excluded }),
      }),
  },
  routingPreferences: {
    get: () => request<RoutingPreferencesResponse>("/routing-preferences"),
    update: (body: { quality: number; price: number }) =>
      request<RoutingPreferencesResponse>("/routing-preferences", {
        method: "PUT",
        body: JSON.stringify(body),
      }),
    reset: () =>
      request<RoutingPreferencesResponse>("/routing-preferences", {
        method: "PUT",
        body: JSON.stringify({ reset: true }),
      }),
  },
};

export interface PeopleResponse {
  people: {
    display_name: string;
    email: string;
    id: string;
    last_request_at: string | null;
    linked: boolean;
  }[];
}

interface ActivityPoint {
  time: number;
  value: number;
}

export interface IndividualsResponse {
  individuals: {
    id: string;
    linked: boolean;
    display_name: string;
    email: string;
    last_request_at: string | null;
    requests: number;
    cost_usd: number;
    input_tokens: number;
    output_tokens: number;
    cache_read_tokens: number;
    cache_creation_tokens: number;
    passthrough_requests: number;
    request_activity: ActivityPoint[];
    cost_activity: ActivityPoint[];
    passthrough_activity: ActivityPoint[];
    models: { model: string; requests: number }[];
    other_requests: number;
  }[];
}

export interface DrillDownResponse {
  comparison_model: string;
  people: {
    display_name: string;
    email: string;
    id: string;
    linked: boolean;
    session_count: number;
    sessions: {
      client_app: string;
      finished_at: string;
      models: {
        catalog_cost_usd: number;
        comparison_cost_usd: number;
        decision_model: string;
        providers: string[] | null;
        requested_model: string;
        requests: number;
        subscription_requests: number;
      }[];
      session_id: string;
      started_at: string;
    }[];
  }[];
}

export interface ProviderAccountUsage {
  requests: number;
  tokens: number;
  estimated_cost: number;
  share_of_total: number;
}

export interface ProviderAccountHealth {
  result: string;
  checked_at: string | null;
  error_class?: string;
}

export interface ProviderAccountCredits {
  status: string;
  remaining?: number;
  currency?: string;
  allowance_remaining_percent?: number;
  error_class?: string;
}

export interface ProviderAccount {
  provider: string;
  base_host: string;
  configured: boolean;
  health: ProviderAccountHealth;
  credits: ProviderAccountCredits;
  usage_24h: ProviderAccountUsage;
  usage_7d: ProviderAccountUsage;
}

export interface ProviderAccountTurn {
  timestamp: string;
  request_id: string;
  requested_model: string;
  model: string;
  provider: string;
}

export interface ProviderAccountsResponse {
  accounts: ProviderAccount[];
  recent_turns: ProviderAccountTurn[];
}

export interface SubscriptionPoolResponse {
  enabled: boolean;
  seats: {
    cooldown_until: string | null;
    display_name: string | null;
    enabled: boolean;
    id: string;
    limit_windows: { resets_at: string | null; used_fraction: number; window_minutes: number }[];
    limits_observed_at: string | null;
    owner_name: string | null;
    provider: RouterSubscriptionProvider;
    served_requests: number;
    state: RouterSubscriptionSeatState;
  }[];
}

export interface ReportSummaryResponse {
  comparison_cost_usd: number;
  comparison_model: string;
  last_request_at: string | null;
  request_count: number;
  savings_usd: number;
  total_cost_usd: number;
  total_tokens: number;
}

/** Grid positions of the quality dial the projection is sampled at. */
export const DEFAULT_DISTRIBUTION_GRID = 21;

/** One dial position: the projected Auto model mix at a quality bias. */
export interface RoutingDistributionPoint {
  quality_bias: number;
  models: { model: string; share: number }[];
  projected_cost_per_1k_input_usd: number;
}

export interface RoutingDistributionResponse {
  points: RoutingDistributionPoint[];
  /**
   * The single-model share cap the projection is judged against, when the
   * router reports one it can stand behind. Absent on routers that have no
   * authoritative source for it: the cap is then unknown, never a borrowed
   * constant.
   */
  anti_collapse_max_share?: number | null;
}

export interface HealthServedProvider {
  provider: string;
  requests: number;
}

/**
 * Answered user-facing requests attributed to the provider whose attempt
 * actually served them. `sample_size` is the sum of `providers[].requests` and
 * equals the user-request `answered` count for the same window.
 */
export interface HealthServedByProvider {
  sample_size: number;
  providers: HealthServedProvider[];
}

export interface HealthOutcomeBreakdown {
  recorded: number;
  answered: number;
  rescued: number;
  confirmed_exhausted: number;
  cancelled: number;
  predispatch_failed: number;
  incomplete: number;
}

export interface HealthOverview {
  generated_at: string;
  snapshot_time?: string;
  release: {
    display: string;
    commit_short: string;
    build_time: string;
    serving_policy_release_id: string;
    serving_policy_sha256: string;
    schema_version: number | null;
    serving_source: { target: string; activation_id: string; selection_set_sha256: string } | null;
    last_policy_refresh: string | null;
    policy_polling: boolean;
    pool_revision?: string;
  };
  readiness: { status: string; checked_at: string };
  catalog: {
    model_count: number;
    binding_count: number;
    catalog_providers: string[];
    configured_providers: string[];
    unconfigured_providers: string[];
    models: {
      model: string;
      provider: string;
      providers: string[];
      image_input: string;
      tool_quality: string;
      bindings: {
        provider: string;
        upstream_id: string;
        priced: boolean;
        alias: boolean;
        configured: boolean;
        /** Endpoint plan: included_subscription, metered or unknown. Absent on older builds. */
        plan?: string;
      }[];
    }[];
  };
  endpoints: {
    status: string;
    configured: number;
    by_provider: Record<string, number>;
    alias_count: number;
    custom_hosts: number;
  };
  outcomes: {
    status: string;
    from: string;
    to: string;
    recorded_operations: number;
    answered: number;
    rescued: number;
    unanswered: number;
    user_requests?: HealthOutcomeBreakdown;
    ancillary_operations?: HealthOutcomeBreakdown;
    served_by_provider?: HealthServedByProvider | null;
  };
  refresh_checklist?: {
    status: string;
    as_of?: string;
    max_age_hours?: number;
    overall?: string;
  };
  steps: {
    id: string;
    label: string;
    status: string;
    state?: string;
    reason?: string;
    age_hours?: number | null;
    next_action?: string;
    runbook_url?: string;
  }[];
}
