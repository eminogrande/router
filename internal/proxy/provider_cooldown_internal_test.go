package proxy

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

func TestAutoCreditRescueDoesNotReadmitExcludedSibling(t *testing.T) {
	ctx := requestcontext.WithTurnFailures(t.Context())
	primary := router.Decision{Model: "qwen/qwen4-35b-a3b", Provider: providers.ProviderOpenRouter}
	alternate := router.Decision{Model: "deepseek/deepseek-v4-pro", Provider: providers.ProviderFireworks}
	requestcontext.RecordTurnCreditBlock(ctx, primary.Provider)
	req := router.Request{EnabledProviders: map[string]struct{}{primary.Provider: {}, alternate.Provider: {}}}
	svc := NewService(nil, dispatch.NewClients(nil), nil, nil, false, "", "", nil)
	svc.credentials.KeyedProviders = req.EnabledProviders
	port := rescueRoutingPort{svc}
	targets := []router.Decision{alternate}
	require.Equal(t, targets, port.CreditRescue(ctx, "", req, primary, targets))
	req.Candidates.AutomaticExcludedModels = map[string]struct{}{alternate.Model: {}}
	require.Empty(t, port.CreditRescue(ctx, "", req, primary, targets))
	require.Contains(t, req.EnabledProviders, primary.Provider)
}

func TestProviderCooldownWithdrawsProviderFromCandidates(t *testing.T) {
	now := time.Date(2026, 12, 11, 22, 17, 0, 0, time.UTC)
	svc := &Service{
		strategyServing: hmmPorts(),
		engine: dispatch.NewEngine(dispatch.NewClients(map[string]providers.Client{
			providers.ProviderOpenAIGateway: nil,
			providers.ProviderOpenRouter:    nil,
		})),
		throttling: dispatch.Throttling{Providers: dispatch.NewProviderCooldowns(dispatch.DefaultProviderCooldownSeconds)},
		clock:      auth.Clock(func() time.Time { return now }),
		credentials: credentials.Brokerage{
			KeyedProviders: map[string]struct{}{
				providers.ProviderOpenAIGateway: {},
				providers.ProviderOpenRouter:    {},
			},
			PassthroughEligible: map[string]struct{}{},
		},
	}
	ctx := context.Background()
	enabled := func() map[string]struct{} {
		eligibility, err := requestEligibility(ctx, svc, providers.ProviderOpenAI, http.Header{})
		require.NoError(t, err)
		return eligibility.EnabledProviders
	}
	assert.Contains(t, enabled(), providers.ProviderOpenAIGateway, "before any 429 the gateway is a candidate")

	throttled := &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}
	require.True(t, fallbackDiagnostics{s: svc}.RecordProviderFailure(ctx, providers.ProviderOpenAIGateway, throttled))

	assert.NotContains(t, enabled(), providers.ProviderOpenAIGateway,
		"a 429 removes the provider from scorer candidates immediately")
	assert.Contains(t, svc.enabledProvidersForRequest(ctx, providers.ProviderOpenAI, http.Header{}), providers.ProviderOpenAIGateway,
		"post-turn accounting still recognizes the provider that actually served")
	assert.Contains(t, enabled(), providers.ProviderOpenRouter,
		"the OpenRouter binding stays available so the model can fail over")
	assert.Contains(t, svc.excludedProvidersForRequest(ctx), providers.ProviderOpenAIGateway,
		"the rescue and dispatch binding sets skip the cooling provider too")

	delete(svc.credentials.KeyedProviders, providers.ProviderOpenRouter)
	assert.Contains(t, enabled(), providers.ProviderOpenAIGateway,
		"the last cooling provider remains a routing placeholder; dispatch skips it without contact")

	now = now.Add(dispatch.DefaultProviderCooldownSeconds * time.Second)
	assert.Contains(t, enabled(), providers.ProviderOpenAIGateway, "the window expiry readmits the provider")

	byok := context.WithValue(context.Background(), requestcontext.CredentialsContextKey{}, &requestcontext.Credentials{
		APIKey: []byte("sk-test"), Source: requestcontext.SourceBYOK,
	})
	assert.False(t, fallbackDiagnostics{s: svc}.RecordProviderFailure(byok, providers.ProviderOpenAIGateway, throttled),
		"a throttled customer key cools nothing on the deployment account")
	assert.False(t, fallbackDiagnostics{s: svc}.RecordProviderFailure(ctx, providers.ProviderOpenAIGateway, nil),
		"a successful attempt is not failure evidence")

	blocked := &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired}
	diagnostics := fallbackDiagnostics{s: svc}
	require.False(t, diagnostics.RecordProviderFailure(byok, providers.ProviderOpenAIGateway, blocked))
	require.True(t, diagnostics.RecordProviderFailure(ctx, providers.ProviderOpenAIGateway, blocked))
	require.True(t, diagnostics.ProviderCooling(ctx, providers.ProviderOpenAIGateway))
	require.False(t, diagnostics.ProviderCooling(byok, providers.ProviderOpenAIGateway), "a deployment refusal cannot withdraw an unrelated customer key")

	serverFailure := &providers.UpstreamErrorResponse{Status: http.StatusBadGateway}
	require.True(t, fallbackDiagnostics{s: svc}.RecordProviderFailure(ctx, providers.ProviderOpenRouter, serverFailure))
	assert.True(t, svc.throttling.Providers.Cooling(providers.ProviderOpenRouter, now),
		"a 5xx cools the provider for the same window")
}
