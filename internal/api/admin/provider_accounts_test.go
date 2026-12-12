package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/provideraccounts"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type providerAccountsSource struct {
	usage24 []turnrecord.ProviderUsage
	usage7  []turnrecord.ProviderUsage
	recent  []turnrecord.ProviderRecentTurn
	seats   []turnrecord.TelemetrySubscriptionSeat
}

func (s providerAccountsSource) ProviderAccountUsage(_ context.Context, from, to time.Time) ([]turnrecord.ProviderUsage, error) {
	if to.Sub(from) <= 24*time.Hour {
		return s.usage24, nil
	}
	return s.usage7, nil
}

func (s providerAccountsSource) ProviderAccountRecentTurns(context.Context, time.Time, time.Time, int32) ([]turnrecord.ProviderRecentTurn, error) {
	return s.recent, nil
}

func (s providerAccountsSource) MetricsSubscriptionPool(context.Context, string, time.Time, time.Time) ([]turnrecord.TelemetrySubscriptionSeat, error) {
	return s.seats, nil
}

type providerHostTransport struct {
	target *url.URL
}

func (t providerHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme = t.target.Scheme
	req.URL.Host = t.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

func providerAccountsEngine(t *testing.T, source provideraccounts.Source, configs []provideraccounts.Config, upstream http.Handler, now time.Time) (*gin.Engine, *int32) {
	t.Helper()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		upstream.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	settings := provideraccounts.Settings{Accounts: configs, SubscriptionProvider: "openai"}
	service := provideraccounts.New(source, settings, &http.Client{Transport: providerHostTransport{target: target}}, func() time.Time { return now })
	engine := gin.New()
	engine.GET("/admin/v1/provider-accounts", admin.ProviderAccountsHandler(service))
	return engine, &calls
}

func readProviderAccounts(t *testing.T, engine *gin.Engine) provideraccounts.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/provider-accounts", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var response provideraccounts.Response
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	return response
}

func accountByProvider(t *testing.T, response provideraccounts.Response, provider string) provideraccounts.Account {
	t.Helper()
	for _, account := range response.Accounts {
		if account.Provider == provider {
			return account
		}
	}
	t.Fatalf("no account for %s", provider)
	return provideraccounts.Account{}
}

func TestProviderAccountsHandlerReportsCreditsUsageAndAttribution(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	source := providerAccountsSource{
		usage24: []turnrecord.ProviderUsage{
			{Provider: "openrouter", Requests: 10, Tokens: 1000, EstimatedCostUSD: 2},
			{Provider: "minimax", Requests: 30, Tokens: 3000, EstimatedCostUSD: 6},
		},
		usage7: []turnrecord.ProviderUsage{
			{Provider: "openrouter", Requests: 70, Tokens: 7000, EstimatedCostUSD: 14},
			{Provider: "minimax", Requests: 30, Tokens: 3000, EstimatedCostUSD: 6},
		},
		recent: []turnrecord.ProviderRecentTurn{
			{Timestamp: now.Add(-time.Minute), RequestID: "req-1", RequestedModel: "auto", Model: "minimax/minimax-m4", Provider: "minimax"},
		},
	}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/models":
			w.WriteHeader(http.StatusOK)
		case "/api/v1/credits":
			_, _ = w.Write([]byte(`{"data":{"total_credits":100,"total_usage":37.5}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	configs := []provideraccounts.Config{
		{Provider: "openrouter", BaseURL: "https://openrouter.test/api/v1", APIKey: "sk-test", CreditPath: "credits"},
		{Provider: "minimax", BaseURL: "https://minimax.test/v1", APIKey: "sk-test"},
	}
	engine, _ := providerAccountsEngine(t, source, configs, upstream, now)

	response := readProviderAccounts(t, engine)

	require.Len(t, response.Accounts, 2)
	openRouter := accountByProvider(t, response, "openrouter")
	assert.Equal(t, "openrouter.test", openRouter.BaseHost)
	assert.True(t, openRouter.Configured)
	assert.Equal(t, "ok", openRouter.Health.Result)
	require.NotNil(t, openRouter.Health.CheckedAt)
	assert.Equal(t, "known", openRouter.Credits.Status)
	require.NotNil(t, openRouter.Credits.Remaining)
	assert.InDelta(t, 62.5, *openRouter.Credits.Remaining, 0.001)
	assert.Equal(t, "USD", openRouter.Credits.Currency)
	assert.Equal(t, int64(10), openRouter.Usage24H.Requests)
	assert.Equal(t, int64(1000), openRouter.Usage24H.Tokens)
	assert.InDelta(t, 2, openRouter.Usage24H.EstimatedCost, 0.001)
	assert.InDelta(t, 0.25, openRouter.Usage24H.ShareOfTotal, 0.001)
	assert.Equal(t, int64(70), openRouter.Usage7D.Requests)
	assert.InDelta(t, 0.7, openRouter.Usage7D.ShareOfTotal, 0.001)

	miniMax := accountByProvider(t, response, "minimax")
	assert.Equal(t, "unknown", miniMax.Credits.Status)
	assert.Equal(t, "not_exposed", miniMax.Credits.ErrorClass)
	assert.Nil(t, miniMax.Credits.Remaining)

	require.Len(t, response.RecentTurns, 1)
	assert.Equal(t, "minimax/minimax-m4", response.RecentTurns[0].Model)
	assert.Equal(t, "minimax", response.RecentTurns[0].Provider)
	assert.NotContains(t, mustJSON(t, response), "sk-test")
}

func TestProviderAccountsHandlerReportsUnknownWhenAProviderErrors(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	configs := []provideraccounts.Config{
		{Provider: "openrouter", BaseURL: "https://openrouter.test/api/v1", APIKey: "sk-test", CreditPath: "credits"},
		{Provider: "orcarouter", BaseURL: "https://orcarouter.test/v1", APIKey: "", CreditPath: "credits"},
	}
	engine, _ := providerAccountsEngine(t, providerAccountsSource{}, configs, upstream, now)

	response := readProviderAccounts(t, engine)

	openRouter := accountByProvider(t, response, "openrouter")
	assert.Equal(t, "error", openRouter.Health.Result)
	assert.Equal(t, "http_500", openRouter.Health.ErrorClass)
	assert.Equal(t, "unknown", openRouter.Credits.Status)
	assert.Equal(t, "http_500", openRouter.Credits.ErrorClass)
	assert.Nil(t, openRouter.Credits.Remaining)

	orca := accountByProvider(t, response, "orcarouter")
	assert.False(t, orca.Configured)
	assert.Equal(t, "unknown", orca.Health.Result)
	assert.Equal(t, "not_configured", orca.Health.ErrorClass)
	assert.Equal(t, "unknown", orca.Credits.Status)
	assert.Equal(t, "not_configured", orca.Credits.ErrorClass)
}

func TestProviderAccountsHandlerCachesProviderCallsForFiveMinutes(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/credits" {
			_, _ = w.Write([]byte(`{"data":{"total_credits":10,"total_usage":4}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	configs := []provideraccounts.Config{{Provider: "openrouter", BaseURL: "https://openrouter.test/api/v1", APIKey: "sk-test", CreditPath: "credits"}}
	engine, calls := providerAccountsEngine(t, providerAccountsSource{}, configs, upstream, now)

	readProviderAccounts(t, engine)
	afterFirst := atomic.LoadInt32(calls)
	readProviderAccounts(t, engine)

	assert.Equal(t, afterFirst, atomic.LoadInt32(calls), "a cached provider status must not call the provider again")
	assert.Positive(t, afterFirst)
}

func TestProviderAccountsHandlerReportsSubscriptionAllowance(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	observed := now.Add(-time.Hour)
	source := providerAccountsSource{
		usage24: []turnrecord.ProviderUsage{{Provider: "openai", SubscriptionServed: true, Requests: 4, Tokens: 400, EstimatedCostUSD: 1}},
		seats: []turnrecord.TelemetrySubscriptionSeat{{
			ID:               "seat-1",
			Provider:         "codex",
			Enabled:          true,
			State:            "active",
			LimitsObservedAt: &observed,
			CodexLimitHeaders: map[string]string{
				"x-codex-primary-used-percent":   "28",
				"x-codex-secondary-used-percent": "0",
			},
		}},
	}
	engine, _ := providerAccountsEngine(t, source, nil, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), now)

	response := readProviderAccounts(t, engine)

	codex := accountByProvider(t, response, "codex_subscription")
	assert.True(t, codex.Configured)
	assert.Equal(t, "active", codex.Health.Result)
	assert.Equal(t, "known", codex.Credits.Status)
	require.NotNil(t, codex.Credits.AllowanceRemaining)
	assert.InDelta(t, 72, *codex.Credits.AllowanceRemaining, 0.001)
	assert.Equal(t, int64(4), codex.Usage24H.Requests)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}
