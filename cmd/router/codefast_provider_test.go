package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"
)

func TestCodeFastBillingRoutesUseSharedKeyWithoutSharingPools(t *testing.T) {
	t.Setenv("CODEFAST_API_KEY", "synthetic-shared-secret")
	t.Setenv("CODEFAST_CODEX_API_KEY", "")
	t.Setenv("CODEFAST_NOVA_API_KEY", "")
	t.Setenv("OPENAI_GATEWAY_TOKEN", "")

	for _, byokOnly := range []bool{false, true} {
		clients := map[string]providers.Client{}
		keyed := map[string]struct{}{}
		registerExtraProviders(clients, keyed, slog.New(slog.NewTextHandler(io.Discard, nil)), byokOnly, nil)
		for _, route := range []struct {
			provider, baseURL string
			family            providers.TranslationFamily
		}{
			{providers.ProviderCodeFastPAYGOpenAI, "https://api.codefast.app/v1", providers.FamilyOpenAICompat},
			{providers.ProviderCodeFastPAYGAnthropic, "https://api.codefast.app", providers.FamilyAnthropic},
			{providers.ProviderCodeFastUnlimitedOpenAI, "https://api.codefast.app/core/packages/unlimited/v1", providers.FamilyOpenAICompat},
			{providers.ProviderCodeFastUnlimitedAnthropic, "https://api.codefast.app/core/packages/unlimited", providers.FamilyAnthropic},
		} {
			t.Run(route.provider, func(t *testing.T) {
				require.Contains(t, clients, route.provider)
				client, ok := clients[route.provider].(interface{ BaseURL() string })
				require.True(t, ok)
				require.Equal(t, route.baseURL, client.BaseURL())
				require.Equal(t, route.family, providers.FamilyFor(route.provider))
				require.Equal(t, "CODEFAST_API_KEY", providers.APIKeyEnvVar(route.provider))
				_, enabled := keyed[route.provider]
				require.Equal(t, !byokOnly, enabled)
			})
		}
		require.NotSame(t, clients[providers.ProviderCodeFastUnlimitedOpenAI], clients[providers.ProviderCodeFastPAYGOpenAI])
		require.NotSame(t, clients[providers.ProviderCodeFastUnlimitedAnthropic], clients[providers.ProviderCodeFastPAYGAnthropic])
	}
}

func TestCodeFastBaseURLsAreExactPinnedHTTPSRoutes(t *testing.T) {
	for _, provider := range []string{
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastPAYGAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
	} {
		require.NoError(t, providers.ValidateCodeFastBaseURL(provider, providers.CodeFastBaseURL(provider)))
		for _, invalid := range []string{
			"http://api.codefast.app/v1",
			"https://example.com/v1",
			"https://api.codefast.app.evil.example/v1",
			"https://user:secret@api.codefast.app/v1",
			"https://api.codefast.app/v1?billing=payg",
			"https://api.codefast.app/v1#override",
			"https://api.codefast.app/wrong/v1",
		} {
			require.Error(t, providers.ValidateCodeFastBaseURL(provider, invalid), invalid)
		}
	}
}

func TestCodeFastChannelsAreSeparateAutoTargets(t *testing.T) {
	for _, ch := range []struct {
		provider, model, key, url string
		family                    providers.TranslationFamily
	}{
		{"codefast_codex", "gpt-6.3-astra", "CODEFAST_CODEX_API_KEY", "https://api.codefast.app/codex-api/v1", providers.FamilyOpenAICompat},
		{"codefast_nova", "claude-fable-5-2", "CODEFAST_NOVA_API_KEY", "https://api.codefast.app/claude-vertex-api/mode/nova-channel", providers.FamilyAnthropic},
	} {
		t.Run(ch.provider, func(t *testing.T) {
			t.Setenv("CODEFAST_CODEX_API_KEY", "")
			t.Setenv("CODEFAST_NOVA_API_KEY", "")
			t.Setenv("OPENAI_GATEWAY_TOKEN", "synthetic-gateway")
			t.Setenv(ch.key, "synthetic-deployment")
			for _, byokOnly := range []bool{false, true} {
				clients := map[string]providers.Client{}
				keyed := map[string]struct{}{}
				registerExtraProviders(clients, keyed, slog.New(slog.NewTextHandler(io.Discard, nil)), byokOnly, nil)
				require.Contains(t, clients, ch.provider)
				client, ok := clients[ch.provider].(interface{ BaseURL() string })
				require.True(t, ok)
				require.Equal(t, ch.url, client.BaseURL())
				require.Equal(t, ch.key, providers.APIKeyEnvVar(ch.provider))
				require.Equal(t, ch.family, providers.FamilyFor(ch.provider))
				require.False(t, providers.AcceptsInboundCredentials(ch.provider))
				if auth, ok := clients[ch.provider].(providers.SubscriptionTransport); ok {
					require.False(t, auth.SupportsSubscriptions())
				}
				for _, id := range []string{"codefast_codex", "codefast_nova"} {
					_, enabled := keyed[id]
					require.Equal(t, !byokOnly && id == ch.provider, enabled)
				}
			}
			only := map[string]struct{}{ch.provider: {}}
			require.Equal(t, map[string]struct{}{ch.model: {}}, catalog.RoutingTargetSet(only))
			binding, ok := catalog.ResolveBinding(ch.model, only)
			require.True(t, ok)
			require.Equal(t, ch.model, catalog.UpstreamIDFor(ch.model, binding.UpstreamID))
			require.False(t, binding.CodeFastIncluded)
			require.NotContains(t, catalog.CodeFastModels(), ch.model)
		})
	}
}
