package policy_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

// Regression for issue #328: a media request whose only window-excluded model
// cannot accept its images used to be told the context window was the cause,
// so the client compacted a request that still could not be served afterwards.
// The image limit is the exclusion compaction cannot fix, so it must win.
func TestSidecarRouterReportsImageLimitWhenWindowExcludedModelCannotAcceptImages(t *testing.T) {
	const (
		textOnly     = "deepseek/deepseek-v4-flash"
		cappedImages = "xiaomi/mimo-v2.6-pro"
		gateway      = providers.ProviderAnthropicGateway
	)
	require.False(t, catalog.AcceptsImages(textOnly), "test premise: %s is text-only", textOnly)
	require.True(t, catalog.AcceptsImageCount(cappedImages, 1, set(providers.ProviderDeepInfra)),
		"test premise: %s reads one image on %s", cappedImages, providers.ProviderDeepInfra)
	require.False(t, catalog.AcceptsImageCount(cappedImages, 17, set(providers.ProviderDeepInfra)),
		"test premise: %s on %s caps images per request", cappedImages, providers.ProviderDeepInfra)

	// Each case is a media request whose only deployed model is too small for
	// the request and, separately, cannot accept the images.
	oversized := func(id string) int { return catalog.ContextWindowFor(id) + 1 }
	viaGateway := func(deployed string, images int) router.Request {
		return router.Request{
			EnabledProviders:     set(gateway),
			GatewayProviders:     set(gateway),
			CustomBindings:       map[string][]string{deployed: {gateway}},
			ImageCount:           images,
			EstimatedInputTokens: oversized(deployed),
		}
	}
	viaProvider := func(deployed, provider string, images int) router.Request {
		return router.Request{
			EnabledProviders:     set(provider),
			ImageCount:           images,
			EstimatedInputTokens: oversized(deployed),
		}
	}

	tests := []struct {
		name      string
		deployed  string
		available []string
		media     router.Request
		control   router.Request
	}{
		{
			name:      "text-only model, estimated size",
			deployed:  textOnly,
			available: []string{providers.ProviderWafer},
			media:     viaProvider(textOnly, providers.ProviderWafer, 1),
			control:   viaProvider(textOnly, providers.ProviderWafer, 0),
		},
		{
			name:      "text-only model, prefiltered size",
			deployed:  textOnly,
			available: []string{providers.ProviderWafer},
			media: router.Request{
				EnabledProviders: set(providers.ProviderWafer),
				ImageCount:       1,
				Candidates: router.Candidates{
					ExcludedModels:              set(textOnly),
					ContextWindowExcludedModels: set(textOnly),
				},
			},
			control: router.Request{EnabledProviders: set(providers.ProviderWafer), Candidates: router.Candidates{
				ExcludedModels:              set(textOnly),
				ContextWindowExcludedModels: set(textOnly),
			}},
		},
		{
			name:      "image-capped model, images above the binding cap",
			deployed:  cappedImages,
			available: []string{providers.ProviderDeepInfra},
			media:     viaProvider(cappedImages, providers.ProviderDeepInfra, 17),
			control:   viaProvider(cappedImages, providers.ProviderDeepInfra, 1),
		},
		{
			name:      "text-only model behind a BYOK gateway alias",
			deployed:  textOnly,
			available: []string{gateway},
			media:     viaGateway(textOnly, 1),
			control:   viaGateway(textOnly, 0),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resolver := policy.NewResolver(set(tc.deployed), set(tc.available...), catalogRosterID, policy.ProviderPolicy{})
			adapter := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: router.StrategyHMM}, &recordingPolicy{}, resolver)

			resolved := resolver.Resolve(tc.media)
			require.Empty(t, resolved.Candidates)
			require.Contains(t, resolved.Diagnostics, policy.Diagnostic{
				CatalogID: tc.deployed, RosterID: tc.deployed, Reason: policy.ExclusionImageLimit,
			}, "the images alone exclude the model")
			require.NotContains(t, resolved.Diagnostics, policy.Diagnostic{
				CatalogID: tc.deployed, RosterID: tc.deployed, Reason: policy.ExclusionContextWindow,
			}, "the size exclusion must not be named when the images already exclude the model")
			require.False(t, resolved.WindowDecisive, "compaction cannot make the model accept the images")

			_, err := adapter.Route(context.Background(), tc.media)
			require.ErrorIs(t, err, policy.ErrImageLimitExceeded,
				"the model refuses the images regardless of size, so compaction cannot help")
			require.NotErrorIs(t, err, policy.ErrContextWindowExceeded,
				"the context window must not be named when the images alone already exclude the model")

			_, err = adapter.Route(context.Background(), tc.control)
			require.ErrorIs(t, err, policy.ErrContextWindowExceeded,
				"once the images are within the model's reach only the size excludes it")
			require.NotErrorIs(t, err, policy.ErrImageLimitExceeded)
		})
	}
}

// Positive control: an oversized model that does accept the request's images is
// still excluded for the context window alone, which compaction can fix.
func TestSidecarRouterKeepsContextWindowWhenWindowExcludedModelAcceptsImages(t *testing.T) {
	const vision = "claude-opus-4-8"
	adapter := windowEligibilityRouter(t, []string{vision}, providers.ProviderAnthropic)

	_, err := adapter.Route(context.Background(), router.Request{
		EstimatedInputTokens: catalog.ContextWindowFor(vision) + 1,
		ImageCount:           1,
	})

	require.ErrorIs(t, err, policy.ErrContextWindowExceeded,
		"the model reads the image and only the size excludes it")
	require.NotErrorIs(t, err, policy.ErrImageLimitExceeded)
	require.NotErrorIs(t, err, policy.ErrNoRoutableModels)
}

// Counter-case: with no binding at all, no binding is to blame for the images,
// so the size exclusion keeps its context-window reason and the missing
// provider stays the cause (see TestSidecarRouterReportsMissingProviderWhenNoWindowExcludedModelHadABinding).
func TestSidecarRouterKeepsWindowReasonWhenWindowExcludedModelHasNoBinding(t *testing.T) {
	const textOnly = "deepseek/deepseek-v4-flash"
	resolver := policy.NewResolver(set(textOnly), set(providers.ProviderAnthropic), catalogRosterID, policy.ProviderPolicy{})
	adapter := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: router.StrategyHMM}, &recordingPolicy{}, resolver)

	resolved := resolver.Resolve(router.Request{
		EnabledProviders:     set(providers.ProviderAnthropic),
		ImageCount:           1,
		EstimatedInputTokens: catalog.ContextWindowFor(textOnly) + 1,
	})
	require.Contains(t, resolved.Diagnostics, policy.Diagnostic{
		CatalogID: textOnly, RosterID: textOnly, Reason: policy.ExclusionContextWindow,
	})
	require.NotContains(t, resolved.Diagnostics, policy.Diagnostic{
		CatalogID: textOnly, RosterID: textOnly, Reason: policy.ExclusionImageLimit,
	})

	_, err := adapter.Route(context.Background(), router.Request{
		EnabledProviders:     set(providers.ProviderAnthropic),
		ImageCount:           1,
		EstimatedInputTokens: catalog.ContextWindowFor(textOnly) + 1,
	})
	require.NotErrorIs(t, err, policy.ErrContextWindowExceeded)
	require.NotErrorIs(t, err, policy.ErrImageLimitExceeded)
	require.ErrorIs(t, err, policy.ErrNoRoutableModels)
}
