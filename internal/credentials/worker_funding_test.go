package credentials_test

import (
	"context"
	"testing"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strictWorkerCtx() context.Context {
	return flags.WithOverrides(context.Background(), flags.Overrides{
		Bools: map[flags.Key]bool{flags.KeyWorkerIncludedSubscriptionOnly: true},
	})
}

func TestAuthorizeFunding_DefaultsAreUnchangedWithoutTheWorkerFlag(t *testing.T) {
	for _, target := range []inference.Target{
		{Provider: providers.ProviderCodeFastUnlimitedOpenAI, CatalogID: "moonshotai/kimi-k3.1"},
		{Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"},
		{Provider: providers.ProviderAnthropic, CatalogID: catalog.ModelIDClaudeOpus48.String()},
	} {
		require.NoError(t, (&credentials.Brokerage{}).AuthorizeFunding(context.Background(), context.Background(), nil, target, "", ""), target)
	}
}

func TestAuthorizeFunding_StrictWorkerModeRefusesEveryNonIncludedEndpoint(t *testing.T) {
	ctx := strictWorkerCtx()
	included := inference.Target{Provider: providers.ProviderCodeFastUnlimitedOpenAI, CatalogID: "moonshotai/kimi-k3.1"}
	require.NoError(t, (&credentials.Brokerage{}).AuthorizeFunding(ctx, ctx, nil, included, "", ""))

	for name, target := range map[string]inference.Target{
		"payg":               {Provider: providers.ProviderCodeFastPAYGOpenAI, CatalogID: "moonshotai/kimi-k3.1"},
		"payg anthropic":     {Provider: providers.ProviderCodeFastPAYGAnthropic, CatalogID: "moonshotai/kimi-k3.1"},
		"metered provider":   {Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"},
		"credit gateway":     {Provider: providers.ProviderOpenAIGateway, CatalogID: "moonshotai/kimi-k3.1"},
		"compatible gateway": {Provider: providers.ProviderWaferAnthropic, CatalogID: "moonshotai/kimi-k3.1"},
		"codex endpoint":     {Provider: providers.ProviderCodeFastCodex, CatalogID: "moonshotai/kimi-k3.1"},
		"unknown endpoint":   {Provider: providers.ProviderOpenRouter, CatalogID: "not/a-catalog-model"},
		"closed model":       {Provider: providers.ProviderAnthropic, CatalogID: catalog.ModelIDClaudeOpus48.String()},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&credentials.Brokerage{}).AuthorizeFunding(ctx, ctx, nil, target, "", "")
			require.ErrorIs(t, err, credentials.ErrWorkerIncludedSubscriptionOnly)
		})
	}
}

func TestAuthorizeWorkerIncludedAttempt_StoredGuardSurvivesARelaxedRequestOverlay(t *testing.T) {
	stored := flags.Overrides{Bools: map[flags.Key]bool{flags.KeyWorkerIncludedSubscriptionOnly: true}}
	relaxed := flags.WithRequestOverlay(context.Background(), stored, flags.Overrides{Bools: map[flags.Key]bool{flags.KeyWorkerIncludedSubscriptionOnly: false}})

	require.ErrorIs(t, credentials.AuthorizeWorkerIncludedAttempt(relaxed, inference.Target{Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"}),
		credentials.ErrWorkerIncludedSubscriptionOnly, "the stored opt-in must survive a request overlay that names the flag as off")
	assert.True(t, credentials.WorkerIncludedSubscriptionOnly(relaxed))

	requestOnly := flags.WithRequestOverlay(context.Background(), flags.Overrides{}, flags.Overrides{Bools: map[flags.Key]bool{flags.KeyWorkerIncludedSubscriptionOnly: false}})
	require.NoError(t, credentials.AuthorizeWorkerIncludedAttempt(requestOnly, inference.Target{Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"}),
		"with nothing stored the request keeps today's default")
}

func TestAuthorizeWorkerIncludedAttempt_IsOffByDefault(t *testing.T) {
	assert.False(t, credentials.WorkerIncludedSubscriptionOnly(context.Background()))
	assert.True(t, credentials.WorkerIncludedSubscriptionOnly(strictWorkerCtx()))
	require.NoError(t, credentials.AuthorizeWorkerIncludedAttempt(context.Background(), inference.Target{Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"}))
	require.ErrorIs(t, credentials.AuthorizeWorkerIncludedAttempt(strictWorkerCtx(), inference.Target{Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"}),
		credentials.ErrWorkerIncludedSubscriptionOnly)
}
