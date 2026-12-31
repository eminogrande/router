package proxy

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/translate"
)

// The caller's own output cap (max_tokens, max_completion_tokens or
// maxOutputTokens) is the only hard bound on the reply length Go may expect
// for a turn (#533). It must reach the router layer unchanged.
func TestPreRouteRequestCarriesCallerOutputCap(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
		want int
	}{
		{
			name: "anthropic max_tokens",
			body: `{"model":"weave-auto","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`,
			want: 256,
		},
		{
			name: "openai max_tokens",
			body: `{"model":"weave-auto","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`,
			want: 1024,
		},
		{
			name: "openai max_completion_tokens",
			body: `{"model":"weave-auto","max_completion_tokens":2048,"messages":[{"role":"user","content":"hi"}]}`,
			want: 2048,
		},
		{
			name: "a request without a cap states none",
			body: `{"model":"weave-auto","messages":[{"role":"user","content":"hi"}]}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env, err := translate.ParseOpenAI([]byte(tc.body))
			require.NoError(t, err)
			feats := env.RoutingFeatures()
			require.Equal(t, tc.want, feats.MaxTokens)

			svc := newEvictionTestService(&evictionStubPinStore{})
			ctx := context.Background()
			eligibility, err := requestEligibility(ctx, svc, providers.ProviderOpenAI, http.Header{})
			require.NoError(t, err)
			promptText, messages := routingInputForRequest(ctx, env, feats.PromptText)

			req := preRouteRequest(ctx, svc, preRouteRequestInput{
				env: env, feats: feats, endpoint: router.EndpointOpenAIChat,
				promptText: promptText, messages: messages, eligibility: eligibility,
				gatewayProviders: svc.gatewayProvidersForRequest(ctx), header: http.Header{},
				prefiltered: candidates.Prefiltered{Excluded: map[string]struct{}{}},
			})
			assert.Equal(t, tc.want, req.RequestedMaxTokens)
		})
	}
}

func TestGeminiRouteRequestCarriesCallerOutputCap(t *testing.T) {
	t.Parallel()

	env, err := translate.ParseGemini([]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":512}}`))
	require.NoError(t, err)
	feats := env.RoutingFeatures()
	require.Equal(t, 512, feats.MaxTokens)

	svc := newEvictionTestService(&evictionStubPinStore{})
	ctx := context.Background()
	eligibility, err := requestEligibility(ctx, svc, providers.ProviderGoogle, http.Header{})
	require.NoError(t, err)

	req := geminiRouteRequest(ctx, svc, http.Header{}, geminiRouteInput{
		env: env, feats: feats, promptText: feats.PromptText, eligibility: eligibility,
		prefiltered: candidates.Prefiltered{Excluded: map[string]struct{}{}},
	})
	assert.Equal(t, 512, req.RequestedMaxTokens)
}
