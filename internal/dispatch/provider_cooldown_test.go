package dispatch_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

func TestThrottledProviderLeavesAvailabilityForTheCooldownWindow(t *testing.T) {
	now := time.Date(2026, 12, 11, 22, 17, 0, 0, time.UTC)
	cooldowns := dispatch.NewProviderCooldowns(dispatch.DefaultProviderCooldownSeconds)
	gateway := &fakeUpstream{name: providers.ProviderOpenAIGateway, errs: []error{rateLimited("")}}
	openRouter := &fakeUpstream{name: providers.ProviderOpenRouter}
	exec := newExecutor(t, map[string]providers.Client{
		providers.ProviderOpenAIGateway: gateway,
		providers.ProviderOpenRouter:    openRouter,
	}, &recorder{})

	gatewayTarget := inference.Target{CatalogID: "moonshotai/kimi-k3.1", Provider: providers.ProviderOpenAIGateway, UpstreamID: "kimi-k3.1-pro"}
	gatewaySibling := inference.Target{CatalogID: "qwen/qwen4-max", Provider: providers.ProviderOpenAIGateway, UpstreamID: "qwen4-max"}
	openRouterTarget := inference.Target{CatalogID: "moonshotai/kimi-k3.1", Provider: providers.ProviderOpenRouter, UpstreamID: "moonshotai/kimi-k3.1-pro"}
	plan := fakePlan{selected: gatewayTarget, alternatives: []inference.Target{gatewaySibling, openRouterTarget}}

	var slept []time.Duration
	transport := dispatch.Transport{
		Attempt: func(ctx context.Context, attempt dispatch.Attempt, client providers.Client) error {
			err := client.Proxy(ctx, router.Decision{Model: attempt.Target.CatalogID, Provider: attempt.Target.Provider}, providers.PreparedRequest{}, nil, nil)
			if providers.IsUpstreamRateLimited(err) {
				cooldowns.Record(attempt.Target.Provider, now)
			}
			return err
		},
		Cooling: func(provider string) bool { return cooldowns.Cooling(provider, now) },
		RetryDelay: func(attempt dispatch.Attempt, _ error, backoff time.Duration) (time.Duration, bool) {
			if cooldowns.Cooling(attempt.Target.Provider, now) {
				return 0, false
			}
			slept = append(slept, backoff)
			return backoff, true
		},
	}

	result, err := exec.Run(context.Background(), inference.InvocationRequest{}, plan, transport)
	require.NoError(t, err)
	assert.Equal(t, []string{"moonshotai/kimi-k3.1"}, gateway.models,
		"exactly one gateway attempt: no same-binding retry and no sibling on the throttled provider")
	assert.Equal(t, []string{"moonshotai/kimi-k3.1"}, openRouter.models, "the other provider serves the turn")
	assert.Equal(t, openRouterTarget, result.Summary.ServedTarget)
	assert.Empty(t, slept, "a withdrawn provider is not slept on and retried")

	result, err = exec.Run(context.Background(), inference.InvocationRequest{}, plan, transport)
	require.NoError(t, err)
	assert.Len(t, gateway.models, 1, "the next turn never offers the cooling provider")
	assert.Equal(t, openRouterTarget, result.Summary.ServedTarget)

	_, err = exec.Run(context.Background(), inference.InvocationRequest{},
		fakePlan{selected: gatewayTarget, alternatives: []inference.Target{gatewaySibling}}, transport)
	require.ErrorIs(t, err, dispatch.ErrProviderCooling)
	assert.Len(t, gateway.models, 1, "a plan with no other provider fails without touching the cooling provider")

	now = now.Add(dispatch.DefaultProviderCooldownSeconds * time.Second)
	result, err = exec.Run(context.Background(), inference.InvocationRequest{}, plan, transport)
	require.NoError(t, err)
	assert.Len(t, gateway.models, 2, "the provider becomes a candidate again once the window expires")
	assert.Equal(t, gatewayTarget, result.Summary.ServedTarget)
}

func TestProviderCooldownWindow(t *testing.T) {
	now := time.Date(2026, 12, 11, 22, 17, 0, 0, time.UTC)
	cooldowns := dispatch.NewProviderCooldowns(5)

	require.Equal(t, 5*time.Second, cooldowns.Window())
	require.True(t, cooldowns.Record(providers.ProviderOpenAIGateway, now))
	assert.True(t, cooldowns.Cooling(providers.ProviderOpenAIGateway, now.Add(4*time.Second)))
	assert.False(t, cooldowns.Cooling(providers.ProviderOpenAIGateway, now.Add(5*time.Second)))
}

func TestProviderCooldownDisabledWindowKeepsAvailability(t *testing.T) {
	cooldowns := dispatch.NewProviderCooldowns(0)
	now := time.Date(2026, 12, 11, 22, 17, 0, 0, time.UTC)
	assert.False(t, cooldowns.Record(providers.ProviderOpenAIGateway, now))
	assert.False(t, cooldowns.Cooling(providers.ProviderOpenAIGateway, now))
	assert.Empty(t, cooldowns.Active(now))

	var nilCooldowns *dispatch.ProviderCooldowns
	assert.Zero(t, nilCooldowns.Window())
	assert.False(t, nilCooldowns.Record(providers.ProviderOpenAIGateway, now))
	assert.False(t, nilCooldowns.Cooling(providers.ProviderOpenAIGateway, now))
	assert.Empty(t, nilCooldowns.Active(now))
}
