package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

const (
	unconfiguredAnthropicModel = "claude-sonnet-4-6"
	unconfiguredOpenAIModel    = "gpt-5"
)

// unconfiguredProviderService builds a router whose only deployment-keyed
// provider is openrouter while the requested model's primary provider has a
// transport registered with no deployment credential. That is the production
// shape: main registers every provider transport, but only providers with a
// configured key enter the deployment keyed set.
func unconfiguredProviderService(t *testing.T, model, primaryProvider string, upstreamURL string, passthrough map[string]struct{}) *proxy.Service {
	t.Helper()
	clients := map[string]providers.Client{}
	switch primaryProvider {
	case providers.ProviderAnthropic:
		clients[providers.ProviderAnthropic] = anthropic.NewClient("", upstreamURL)
	case providers.ProviderOpenAI:
		clients[providers.ProviderOpenAI] = openai.NewClient("", upstreamURL)
	}
	return proxy.WithDeps(
		proxy.WithStrategyPorts(proxy.NewService(
			&fakeRouter{decision: router.Decision{Provider: primaryProvider, Model: model}},
			dispatch.NewClients(clients), nil, nil, false, primaryProvider, "claude-haiku-4-5", nil), hmm.ServingPorts()),
		proxy.Deps{
			DeploymentKeyedProviders: map[string]struct{}{providers.ProviderOpenRouter: {}},
			Credentials:              &credentials.Brokerage{PassthroughEligible: passthrough},
		}).WithRetrySleep(noRetrySleep)
}

func failingProviderUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`))
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

func TestProxyMessages_UnconfiguredProviderNamesProvider(t *testing.T) {
	svc := unconfiguredProviderService(t, unconfiguredAnthropicModel, providers.ProviderAnthropic,
		failingProviderUpstream(t).URL,
		map[string]struct{}{providers.ProviderAnthropic: {}})

	for _, stream := range []bool{false, true} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
		body := []byte(`{"model":"` + unconfiguredAnthropicModel + `","stream":` + map[bool]string{false: "false", true: "true"}[stream] + `,"messages":[{"role":"user","content":"hi"}]}`)

		err := svc.ProxyMessages(context.Background(), body, rec, req)

		require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Contains(t, rec.Body.String(), "Anthropic", "the answer names the unconfigured provider")
		assert.NotContains(t, rec.Body.String(), "All models are busy right now")
		cls, classified := proxy.ClassifyDispatchError(err)
		require.True(t, classified)
		assert.Equal(t, proxy.TerminalErrorMessage(err), cls.Message)
		assert.Contains(t, proxy.TerminalErrorMessage(err), "Anthropic")
	}
}

func TestProxyMessages_UnconfiguredProviderForcedPathNamesProvider(t *testing.T) {
	svc := unconfiguredProviderService(t, unconfiguredAnthropicModel, providers.ProviderAnthropic,
		failingProviderUpstream(t).URL,
		map[string]struct{}{providers.ProviderAnthropic: {}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	req.Header.Set(requestcontext.ForceModelHeader, unconfiguredAnthropicModel)
	body := []byte(`{"model":"` + unconfiguredAnthropicModel + `","stream":false,"messages":[{"role":"user","content":"hi"}]}`)

	err := svc.ProxyMessages(context.Background(), body, rec, req)

	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "Anthropic")
	assert.NotContains(t, rec.Body.String(), "All models are busy right now")
}

func TestProxyMessages_UnconfiguredProviderPassthroughPathNamesProvider(t *testing.T) {
	svc := unconfiguredProviderService(t, unconfiguredAnthropicModel, providers.ProviderAnthropic,
		failingProviderUpstream(t).URL,
		map[string]struct{}{providers.ProviderAnthropic: {}})
	ctx := auth.WithRoutingPolicy(context.Background(), auth.RoutingPolicy{Mode: auth.RoutingPolicyPassthrough})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	body := []byte(`{"model":"` + unconfiguredAnthropicModel + `","stream":false,"messages":[{"role":"user","content":"hi"}]}`)

	err := svc.ProxyMessages(ctx, body, rec, req)

	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	assert.Contains(t, rec.Body.String(), "Anthropic")
	assert.NotContains(t, rec.Body.String(), "All models are busy right now")
}

func TestProxyChatCompletions_UnconfiguredProviderForcedPathNamesProvider(t *testing.T) {
	svc := unconfiguredProviderService(t, unconfiguredOpenAIModel, providers.ProviderOpenAI,
		failingProviderUpstream(t).URL,
		map[string]struct{}{providers.ProviderOpenAI: {}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Header.Set(requestcontext.ForceModelHeader, unconfiguredOpenAIModel)
	body := []byte(`{"model":"` + unconfiguredOpenAIModel + `","stream":false,"messages":[{"role":"user","content":"hi"}]}`)

	err := svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, req)

	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "OpenAI")
	assert.NotContains(t, rec.Body.String(), "All models are busy right now")
}

func TestProxyMessages_RoutedToConfiguredProviderKeepsBusyWording(t *testing.T) {
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-haiku-4-5"}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderAnthropic: anthropic.NewClient("test-key", failingProviderUpstream(t).URL),
		}), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}}).
		WithRetrySleep(noRetrySleep)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	body := []byte(`{"model":"` + unconfiguredOpenAIModel + `","stream":false,"messages":[{"role":"user","content":"hi"}]}`)

	err := svc.ProxyMessages(context.Background(), body, rec, req)

	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "All models are busy right now")
	assert.NotContains(t, rec.Body.String(), "no credential configured")
}

func TestProxyMessages_ConfiguredProviderFailureStaysBusy(t *testing.T) {
	upstream := failingProviderUpstream(t)
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: unconfiguredAnthropicModel}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderAnthropic: anthropic.NewClient("test-key", upstream.URL),
		}), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}}).
		WithRetrySleep(noRetrySleep)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	body := []byte(`{"model":"` + unconfiguredAnthropicModel + `","stream":false,"messages":[{"role":"user","content":"hi"}]}`)

	err := svc.ProxyMessages(context.Background(), body, rec, req)

	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "All models are busy right now", "a configured provider that failed keeps the busy wording")
	assert.NotContains(t, rec.Body.String(), "unconfigured")
}
