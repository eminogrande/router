package proxy_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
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
//
// Committed streams and cancellation stay governed by the existing gates,
// covered by TestDispatchWithFallback_NoRetryAfterBytesFlushed,
// TestDispatchPlanned_CancellationBeforeProviderSkipsFailover and the
// "committed stream is never rescued" case in
// subscription_failover_parity_internal_test.go.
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

type recordedAttempt struct {
	provider string
	creds    *requestcontext.Credentials
	body     []byte
}

func (h *buildFailureHarness) recordedAttempts() []recordedAttempt {
	var out []recordedAttempt
	for provider, client := range h.clients {
		probe, ok := client.(*orderProbe)
		if !ok {
			continue
		}
		for i, creds := range probe.proxyCreds {
			attempt := recordedAttempt{provider: provider, creds: creds}
			if i < len(probe.proxyBodies) {
				attempt.body = probe.proxyBodies[i]
			}
			out = append(out, attempt)
		}
	}
	return out
}

func (h *buildFailureHarness) servedBody(t *testing.T) []byte {
	t.Helper()
	attempts := h.recordedAttempts()
	require.Len(t, attempts, 1, "exactly one upstream attempt served the turn")
	return attempts[0].body
}

func chatResponder(model string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(openAIChatSSE(model)))
	}
}

const (
	// The primary route cannot represent an Auto reasoning intent.
	autoReasoningChatBody = `{"model":"auto","max_tokens":64,"stream":true,"reasoning_effort":"auto","messages":[{"role":"user","content":"hi"}]}`
	// One Gemini route cannot represent the intent and another cannot sign
	// the tool history: the walk must pass both before it serves.
	twoIncompatibleRoutesBody = `{"model":"auto","max_tokens":64,"stream":true,"reasoning_effort":"auto",` +
		`"messages":[{"role":"user","content":"hi"},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"ok"}],` +
		`"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`
	// A schema Gemini cannot represent: the primary route would have to drop
	// it, a capable sibling must receive it intact.
	oneOfTool = `"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object",` +
		`"properties":{"x":{"oneOf":[{"type":"string"},{"type":"number"}]}}}}}]`
	// Responses tool round: a call and its output, both with their call id.
	responsesToolRoundBody = `{"model":"auto","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
		`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"ok"}],` +
		`"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"x":{"oneOf":[{"type":"string"},{"type":"number"}]}}}}]}`
)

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
		require.NoError(t, h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(autoReasoningChatBody), rec, req))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, []string{h.served}, h.attempted(), "only the callable sibling reaches an upstream")
		debits := h.repo.recordedDebits()
		require.Len(t, debits, 1, "exactly one debit for the turn")
		require.Equal(t, h.served, debits[0].RouterModel, "the debit names the model that served")
		require.Contains(t, rec.Body.String(), h.served, "the served model is the sibling")
	})

	t.Run("responses rescues to the sibling and debits once", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{unsignedHistory, pool[1]}, chatResponder(pool[1].Model))
		ctx := context.WithValue(h.ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppCodex})
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
		require.NoError(t, h.svc.ProxyOpenAIResponses(ctx, []byte(responsesToolRoundBody), rec, req))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, []string{h.served}, h.attempted(), "only the callable sibling reaches an upstream")
		debits := h.repo.recordedDebits()
		require.Len(t, debits, 1, "exactly one debit for the turn")
		require.Equal(t, h.served, debits[0].RouterModel, "the debit names the model that served")
	})

	t.Run("no sibling surfaces the incompatibility without spending", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless}, chatResponder(reasoningless.Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		err := h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(autoReasoningChatBody), rec, req)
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

	t.Run("every incompatible route is passed before the turn serves", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, unsignedHistory, pool[1]}, chatResponder(pool[1].Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		require.NoError(t, h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(twoIncompatibleRoutesBody), rec, req))
		require.Equal(t, []string{h.served}, h.attempted(), "neither incompatible route may reach an upstream")
		debits := h.repo.recordedDebits()
		require.Len(t, debits, 1, "exactly one debit for the turn")
		require.Equal(t, h.served, debits[0].RouterModel)
	})

	t.Run("a cancelled turn reaches no upstream and spends nothing", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, pool[1]}, chatResponder(pool[1].Model))
		ctx, cancel := context.WithCancel(h.ctx)
		cancel()
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		err := h.svc.ProxyOpenAIChatCompletion(ctx, []byte(autoReasoningChatBody), rec, req)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, h.attempted())
		require.Empty(t, h.repo.recordedDebits())
	})
}

// The route that serves must receive the request the primary could not carry:
// the tool schema a Gemini route would have to drop, the Responses tool
// history with its call ids, and the reasoning intent when the serving model
// supports one.
func TestBuildFailureRescueKeepsTheRequestIntact(t *testing.T) {
	pool := backupPool(t, 3).choices
	reasoningless := router.Decision{Provider: providers.ProviderGoogle, Model: incompatiblePrimary}
	unsignedHistory := router.Decision{Provider: providers.ProviderGoogle, Model: "gemini-3.5-flash"}
	// pool[0] is the only pool model with reasoning levels, so it is the
	// route that must keep the reasoning intent.
	reasoningCapable := pool[0]
	require.NotEmpty(t, router.Lookup(reasoningCapable.Model).Reasoning().Levels, "the sibling must support reasoning")

	t.Run("chat keeps the schema and the reasoning intent", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, reasoningCapable}, chatResponder(reasoningCapable.Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := `{"model":"auto","max_tokens":64,"stream":true,"reasoning_effort":"auto",` +
			`"messages":[{"role":"user","content":"hi"}],` + oneOfTool + `}`
		require.NoError(t, h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(body), rec, req))
		require.Equal(t, []string{reasoningCapable.Model}, h.attempted())
		served := string(h.servedBody(t))
		require.Contains(t, served, `"oneOf"`, "the sibling must receive the schema the Gemini route would drop")
		require.Contains(t, served, `"name":"lookup"`)
		require.Contains(t, served, `"reasoning_effort":"auto"`, "a reasoning-capable route keeps the intent")
	})

	t.Run("chat drops the reasoning intent a route cannot represent", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, pool[1]}, chatResponder(pool[1].Model))
		require.Empty(t, router.Lookup(pool[1].Model).Reasoning().Levels, "the sibling must not support reasoning")
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		require.NoError(t, h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(autoReasoningChatBody), rec, req))
		require.NotContains(t, string(h.servedBody(t)), "reasoning_effort")
	})

	t.Run("responses keeps the tool history, call ids and schema", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{unsignedHistory, pool[1]}, chatResponder(pool[1].Model))
		ctx := context.WithValue(h.ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppCodex})
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
		require.NoError(t, h.svc.ProxyOpenAIResponses(ctx, []byte(responsesToolRoundBody), rec, req))
		require.Equal(t, []string{pool[1].Model}, h.attempted())
		served := string(h.servedBody(t))
		require.Contains(t, served, `"call_1"`, "the tool call id survives the route change")
		require.Contains(t, served, `"content":"ok"`, "the tool output survives the route change")
		require.Contains(t, served, `"name":"lookup"`)
		require.Contains(t, served, `"oneOf"`, "the sibling must receive the schema the Gemini route would drop")
	})
}

func TestBuildFailureRescueCredentialScoping(t *testing.T) {
	pool := backupPool(t, 3).choices
	reasoningless := router.Decision{Provider: providers.ProviderGoogle, Model: incompatiblePrimary}
	sibling := pool[1]
	primarySecret := []byte("synthetic-primary-provider-key")
	siblingSecret := []byte("synthetic-sibling-provider-key")

	t.Run("the serving attempt uses its own provider key only", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, sibling}, chatResponder(sibling.Model))
		keys := []*auth.ExternalAPIKey{
			{ID: "synthetic-ext-" + reasoningless.Provider, Provider: reasoningless.Provider, Plaintext: primarySecret},
			{ID: "synthetic-ext-" + sibling.Provider, Provider: sibling.Provider, Plaintext: siblingSecret},
		}
		ctx := credentials.WithExternalKeys(h.ctx, keys, nil)
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		require.NoError(t, h.svc.ProxyOpenAIChatCompletion(ctx, []byte(autoReasoningChatBody), rec, req))
		require.Equal(t, []string{sibling.Model}, h.attempted())

		attempts := h.recordedAttempts()
		require.Len(t, attempts, 1, "only the sibling attempt reached an upstream")
		creds := attempts[0].creds
		require.NotNil(t, creds, "a provider-scoped key must reach the attempt it funds")
		require.Equal(t, sibling.Provider, creds.Provider, "the attempt carries its own provider's credential")
		require.Equal(t, requestcontext.SourceBYOK, creds.Source)
		require.True(t, bytes.Equal(siblingSecret, creds.APIKey), "the attempt must use the key saved for its own provider")
		require.False(t, bytes.Equal(primarySecret, creds.APIKey), "no other provider's key may fund this attempt")
	})

	t.Run("deployment key leaves the attempt credential unset", func(t *testing.T) {
		h := newBuildFailureHarness(t, []router.Decision{reasoningless, sibling}, chatResponder(sibling.Model))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		require.NoError(t, h.svc.ProxyOpenAIChatCompletion(h.ctx, []byte(autoReasoningChatBody), rec, req))
		require.Equal(t, []string{sibling.Model}, h.attempted())

		attempts := h.recordedAttempts()
		require.Len(t, attempts, 1)
		require.Nil(t, attempts[0].creds, "a deployment-keyed attempt carries no per-request credential")
	})

	t.Run("no credential crosses providers", func(t *testing.T) {
		cases := map[string][]*auth.ExternalAPIKey{
			"primary provider key only": {{ID: "synthetic-ext-primary", Provider: reasoningless.Provider, Plaintext: primarySecret}},
			"sibling provider key only": {{ID: "synthetic-ext-sibling", Provider: sibling.Provider, Plaintext: siblingSecret}},
		}
		for name, keys := range cases {
			t.Run(name, func(t *testing.T) {
				h := newBuildFailureHarness(t, []router.Decision{reasoningless, sibling}, chatResponder(sibling.Model))
				ctx := credentials.WithExternalKeys(h.ctx, keys, nil)
				rec := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
				require.NoError(t, h.svc.ProxyOpenAIChatCompletion(ctx, []byte(autoReasoningChatBody), rec, req))
				for _, attempt := range h.recordedAttempts() {
					if attempt.creds == nil {
						continue
					}
					require.Equal(t, attempt.provider, attempt.creds.Provider, "no credential may cross providers")
					require.False(t, bytes.Equal(primarySecret, attempt.creds.APIKey) && attempt.provider != reasoningless.Provider,
						"a key saved for another provider must never fund this attempt")
				}
			})
		}
	})
}
