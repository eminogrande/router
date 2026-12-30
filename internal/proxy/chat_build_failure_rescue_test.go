package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

// The primary route here cannot carry the request (no reasoning support, or
// tool history the routed model cannot sign), so its attempt build fails
// before any upstream call. The turn must still reach the callable sibling,
// debit once for the model that actually served, and keep ordinary build
// failures, user-forced routes and credential handling exactly as before.
type buildFailureHarness struct {
	svc     *proxy.Service
	ctx     context.Context
	repo    *capturingBillingRepo
	mu      *sync.Mutex
	tried   *[]string
	served  string
	clients map[string]providers.Client
}

func newBuildFailureHarness(t *testing.T, choices []router.Decision, respond func(http.ResponseWriter)) *buildFailureHarness {
	t.Helper()
	const strategy router.Strategy = "test-build-failure"
	scores := map[string]float32{}
	order := make([]string, 0, len(choices))
	for i, d := range choices {
		scores[d.Model] = float32(len(choices) - i)
		order = append(order, d.Model)
		choices[i] = d
	}
	repo := &capturingBillingRepo{}
	var mu sync.Mutex
	var tried []string
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	for _, d := range choices {
		clients[d.Provider] = &orderProbe{fakeProvider: fakeProvider{proxyResponse: respond}, mu: &mu, tried: &tried}
		keyed[d.Provider] = struct{}{}
	}
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: &rankingProbe{choices: choices, scores: scores, order: order}})
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	return &buildFailureHarness{svc: svc, ctx: ctx, repo: repo, mu: &mu, tried: &tried, served: choices[len(choices)-1].Model, clients: clients}
}

func (h *buildFailureHarness) attempted() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), *h.tried...)
}

func chatResponder(model string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(openAIChatSSE(model)))
	}
}

func TestChatPrimaryBuildFailureRescuesOnce(t *testing.T) {
	pool := backupPool(t, 3).choices
	// No reasoning levels in the catalog: an Auto reasoning intent cannot be
	// carried by this model.
	reasoningless := router.Decision{Provider: providers.ProviderGoogle, Model: incompatiblePrimary}
	// Gemini 3 contract: every historical function call must carry a
	// thought signature, which a request from another vendor cannot provide.
	unsignedHistory := router.Decision{Provider: providers.ProviderGoogle, Model: "gemini-3.5-flash"}

	t.Run("chat completions rescues to the sibling and debits once", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, pool[1]}, chatResponder(pool[1].Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := `{"model":"auto","max_tokens":64,"stream":true,"reasoning_effort":"auto","messages":[{"role":"user","content":"hi"}]}`
		require.NoError(t, h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(body), rec, req))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, []string{h.served}, h.attempted(), "only the callable sibling reaches an upstream")
		debits := h.repo.recordedDebits()
		require.Len(t, debits, 1, "exactly one debit for the turn")
		require.Equal(t, h.served, debits[0].RouterModel, "the debit names the model that served")
		require.Contains(t, rec.Body.String(), h.served, "the served model is the sibling")
		requireCredentialsMatchProvider(t, h, pool[1].Provider)
	})

	t.Run("responses rescues to the sibling and debits once", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{unsignedHistory, pool[1]}, chatResponder(pool[1].Model))
		ctx := context.WithValue(h.ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppCodex})
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
		body := `{"model":"auto","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
			`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},` +
			`{"type":"function_call_output","call_id":"call_1","output":"ok"}],` +
			`"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}]}`
		require.NoError(t, h.svc.ProxyOpenAIResponses(ctx, []byte(body), rec, req))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, []string{h.served}, h.attempted(), "only the callable sibling reaches an upstream")
		debits := h.repo.recordedDebits()
		require.Len(t, debits, 1, "exactly one debit for the turn")
		require.Equal(t, h.served, debits[0].RouterModel, "the debit names the model that served")
		requireCredentialsMatchProvider(t, h, pool[1].Provider)
	})

	t.Run("no sibling surfaces the incompatibility without spending", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless}, chatResponder(reasoningless.Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := `{"model":"auto","max_tokens":64,"stream":true,"reasoning_effort":"auto","messages":[{"role":"user","content":"hi"}]}`
		err := h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(body), rec, req)
		require.ErrorIs(t, err, translate.ErrReasoningIncompatible)
		require.Empty(t, h.attempted(), "no route was callable")
		require.Empty(t, h.repo.recordedDebits(), "nothing served, nothing debited")
	})

	t.Run("ordinary build failure still ends the turn", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, pool[1]}, chatResponder(pool[1].Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		// Duplicate declarations that differ are a request defect, not a
		// routed-model incompatibility: no rescue, no sibling call.
		body := `{"model":"auto","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}],` +
			`"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"a":{"type":"string"}}}}},` +
			`{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"b":{"type":"string"}}}}}]}`
		err := h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(body), rec, req)
		require.ErrorIs(t, err, translate.ErrGeminiToolDeclarationConflict)
		require.Empty(t, h.attempted())
		require.Empty(t, h.repo.recordedDebits())
	})

	t.Run("user forced model does not fail over", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, pool[1]}, chatResponder(pool[1].Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := `{"model":"` + incompatiblePrimary + `","max_tokens":64,"stream":true,"reasoning_effort":"auto","messages":[{"role":"user","content":"hi"}]}`
		err := h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(body), rec, req)
		require.ErrorIs(t, err, translate.ErrReasoningIncompatible)
		require.Empty(t, h.attempted(), "a user-forced route is never displaced")
		require.Empty(t, h.repo.recordedDebits())
	})
}

// requireCredentialsMatchProvider checks that the attempt that served used a
// credential for its own provider, never another provider's key.
func requireCredentialsMatchProvider(t *testing.T, h *buildFailureHarness, provider string) {
	t.Helper()
	client, ok := h.clients[provider].(*orderProbe)
	require.True(t, ok)
	for _, creds := range client.fakeProvider.proxyCreds {
		if creds == nil {
			continue
		}
		require.Equal(t, provider, creds.Provider, "an attempt may only use its own provider's credential")
	}
}
