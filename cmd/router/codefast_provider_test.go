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
			{providers.ProviderCodeFastPAYGOpenAI, "https://api.codefast.app/open-source-api/v1", providers.FamilyOpenAICompat},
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
	}
}

// TestCodeFastPAYGBaseURLsArePublishedPerAPIBases pins #527 Part 2: the metered
// (PAYG) CodeFast route uses the published per-API base instead of the retired
// aggregate-catalog /v1 and bare-host URLs, while keeping the PAYG pool untouched.
// #625 removed the proprietary PAYG Anthropic route, so the open-source base is
// the fork's only metered CodeFast lane.
func TestCodeFastPAYGBaseURLsArePublishedPerAPIBases(t *testing.T) {
	for provider, want := range map[string]string{
		providers.ProviderCodeFastPAYGOpenAI: "https://api.codefast.app/open-source-api/v1",
	} {
		require.Equal(t, want, providers.CodeFastBaseURL(provider), provider)
		require.Equal(t, providers.CodeFastPoolPAYG, providers.CodeFastBillingPool(provider), provider)
	}
	require.Empty(t, providers.CodeFastBaseURL("codefast_payg_anthropic"),
		"the retired proprietary PAYG route has no pinned base")
	require.Empty(t, providers.CodeFastBillingPool("codefast_payg_anthropic"),
		"the retired proprietary PAYG route has no billing pool")
	require.Error(t, providers.ValidateCodeFastBaseURL("codefast_payg_anthropic", "https://api.codefast.app/claude-vertex-api"),
		"the retired proprietary PAYG base is no longer accepted")
}

func TestCodeFastBaseURLsAreExactPinnedHTTPSRoutes(t *testing.T) {
	for _, provider := range []string{
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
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
			"https://api.codefast.app/v1",
			"https://api.codefast.app",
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

// TestCodeFastSecondUnlimitedKeyIsSeparateAndOptional pins #527: the second
// Unlimited account uses CODEFAST_API_KEY_2, not the primary key, keeps the primary
// pinned endpoint and family, and is not deployment-keyed while that variable is
// unset, so the sibling routes stay inert.
func TestCodeFastSecondUnlimitedKeyIsSeparateAndOptional(t *testing.T) {
	t.Setenv("CODEFAST_CODEX_API_KEY", "")
	t.Setenv("CODEFAST_NOVA_API_KEY", "")
	t.Setenv("OPENAI_GATEWAY_TOKEN", "")
	t.Setenv("CODEFAST_API_KEY", "synthetic-primary-secret")

	for _, secondKey := range []string{"", "synthetic-second-secret"} {
		name := "unset"
		if secondKey != "" {
			name = "set"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("CODEFAST_API_KEY_2", secondKey)
			clients := map[string]providers.Client{}
			keyed := map[string]struct{}{}
			registerExtraProviders(clients, keyed, slog.New(slog.NewTextHandler(io.Discard, nil)), false, nil)
			for primary, sibling := range map[string]string{
				providers.ProviderCodeFastUnlimitedOpenAI:    providers.ProviderCodeFastUnlimitedOpenAI2,
				providers.ProviderCodeFastUnlimitedAnthropic: providers.ProviderCodeFastUnlimitedAnthropic2,
			} {
				require.Contains(t, clients, sibling)
				require.Equal(t, "CODEFAST_API_KEY", providers.APIKeyEnvVar(primary))
				require.Equal(t, "CODEFAST_API_KEY_2", providers.APIKeyEnvVar(sibling))
				require.Equal(t, providers.CodeFastBaseURL(primary), providers.CodeFastBaseURL(sibling))
				require.Equal(t, providers.FamilyFor(primary), providers.FamilyFor(sibling))
				require.NotSame(t, clients[primary], clients[sibling], "the second account is its own client")
				primaryClient, ok := clients[primary].(interface{ BaseURL() string })
				require.True(t, ok)
				siblingClient, ok := clients[sibling].(interface{ BaseURL() string })
				require.True(t, ok)
				require.Equal(t, primaryClient.BaseURL(), siblingClient.BaseURL())
				_, primaryKeyed := keyed[primary]
				require.True(t, primaryKeyed, "the primary key keeps working")
				_, siblingKeyed := keyed[sibling]
				require.Equal(t, secondKey != "", siblingKeyed, "the sibling is keyed only by its own variable")
			}
			require.Equal(t,
				catalog.RoutingTargetSet(map[string]struct{}{providers.ProviderCodeFastUnlimitedOpenAI: {}}),
				catalog.RoutingTargetSet(map[string]struct{}{providers.ProviderCodeFastUnlimitedOpenAI2: {}}),
				"the second account serves exactly the primary's canonical models")
		})
	}
}
