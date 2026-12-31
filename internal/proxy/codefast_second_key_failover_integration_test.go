package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

const secondKeyModel = "qwen/qwen4-max"

// secondKeyUpstream is a synthetic CodeFast Unlimited endpoint that records the
// credential it was called with and answers with a fixed status or a small success.
type secondKeyUpstream struct {
	server *httptest.Server
	hits   atomic.Int32
	mu     sync.Mutex
	auths  []string
	keys   []string
}

func newSecondKeyUpstream(t *testing.T, family providers.TranslationFamily, status int) *secondKeyUpstream {
	t.Helper()
	u := &secondKeyUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("read synthetic request body: %v", err)
			http.Error(w, "unreadable request", http.StatusBadRequest)
			return
		}
		u.hits.Add(1)
		u.mu.Lock()
		u.auths = append(u.auths, r.Header.Get("Authorization"))
		u.keys = append(u.keys, r.Header.Get("X-Api-Key"))
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"synthetic unavailable"}}`)
			return
		}
		if family == providers.FamilyAnthropic {
			_, _ = io.WriteString(w, `{"id":"msg_synthetic","type":"message","role":"assistant","model":"qwen4-max","content":[{"type":"text","text":"route-ok"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":3}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chat_synthetic","object":"chat.completion","model":"qwen4-max","choices":[{"index":0,"message":{"role":"assistant","content":"route-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3}}`)
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *secondKeyUpstream) credential() (auth, apiKey string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.auths) == 0 {
		return "", ""
	}
	return u.auths[len(u.auths)-1], u.keys[len(u.keys)-1]
}

func secondKeyClient(provider string, u *secondKeyUpstream, key string) providers.Client {
	if providers.FamilyFor(provider) == providers.FamilyAnthropic {
		return anthropic.NewClient(key, u.server.URL, anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey)).
			WithModelIDMap(map[string]string{secondKeyModel: "qwen4-max"})
	}
	return openaicompat.NewClientWithModelIDMap(key, u.server.URL, map[string]string{secondKeyModel: "qwen4-max"})
}

func newSecondKeyService(t *testing.T, clients map[string]providers.Client, keyed map[string]struct{}) (*proxy.Service, context.Context, *capturingBillingRepo, *captureTelemetry) {
	t.Helper()
	const strategy router.Strategy = "codefast-second-key-test"
	decision := router.Decision{Provider: providers.ProviderCodeFastUnlimitedOpenAI, Model: secondKeyModel, Reason: "auto"}
	tel := newCaptureTelemetry()
	repo := &capturingBillingRepo{}
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(clients), nil, newFakePinStore(), false, "", "", tel), hmm.ServingPorts())
	svc = proxy.WithDeps(svc, proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
	}).WithRetrySleep(noRetrySleep)
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: &channelPicker{first: decision, second: decision}})
	ctx := router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, "synthetic-external-id")
	return svc, ctx, repo, tel
}

func secondKeyRequest(t *testing.T, svc *proxy.Service, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(`{"model":"auto","max_tokens":64,"messages":[{"role":"user","content":"Name a tree."}]}`)
	require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
	return rec
}

func secondKeyKeyed(second bool) map[string]struct{} {
	keyed := map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:    {},
		providers.ProviderCodeFastUnlimitedAnthropic: {},
		providers.ProviderCodeFastPAYGOpenAI:         {},
	}
	if second {
		keyed[providers.ProviderCodeFastUnlimitedOpenAI2] = struct{}{}
		keyed[providers.ProviderCodeFastUnlimitedAnthropic2] = struct{}{}
	}
	return keyed
}

// TestCodeFastSecondUnlimitedKeyServesAndBillsAfterPrimaryRefusal pins #527: a 403
// package refusal or a 429 rate limit on both primary Unlimited routes is rescued by
// the second account inside the included pool, with the second credential, one
// served turn billed exactly once, and no PAYG or metered route called.
func TestCodeFastSecondUnlimitedKeyServesAndBillsAfterPrimaryRefusal(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			primaryOpenAI := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, status)
			primaryAnthropic := newSecondKeyUpstream(t, providers.FamilyAnthropic, status)
			secondOpenAI := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, 0)
			secondAnthropic := newSecondKeyUpstream(t, providers.FamilyAnthropic, 0)
			payg := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, 0)
			clients := map[string]providers.Client{
				providers.ProviderCodeFastUnlimitedOpenAI:     secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI, primaryOpenAI, "synthetic-primary-key"),
				providers.ProviderCodeFastUnlimitedAnthropic:  secondKeyClient(providers.ProviderCodeFastUnlimitedAnthropic, primaryAnthropic, "synthetic-primary-key"),
				providers.ProviderCodeFastUnlimitedOpenAI2:    secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI2, secondOpenAI, "synthetic-second-key"),
				providers.ProviderCodeFastUnlimitedAnthropic2: secondKeyClient(providers.ProviderCodeFastUnlimitedAnthropic2, secondAnthropic, "synthetic-second-key"),
				providers.ProviderCodeFastPAYGOpenAI:          secondKeyClient(providers.ProviderCodeFastPAYGOpenAI, payg, "synthetic-payg-key"),
			}
			svc, ctx, repo, tel := newSecondKeyService(t, clients, secondKeyKeyed(true))
			rec := secondKeyRequest(t, svc, ctx)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), "route-ok")
			require.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Positive(t, primaryOpenAI.hits.Load())
			require.EqualValues(t, 1, secondOpenAI.hits.Load())
			require.Zero(t, secondAnthropic.hits.Load(), "the first healthy included route ends the walk")
			require.Zero(t, payg.hits.Load(), "the rescue never leaves the included pool for PAYG")

			auth, apiKey := secondOpenAI.credential()
			require.Equal(t, "Bearer synthetic-second-key", auth, "the sibling is called with its own credential")
			require.Empty(t, apiKey)
			primaryAuth, _ := primaryOpenAI.credential()
			require.Equal(t, "Bearer synthetic-primary-key", primaryAuth, "the second credential never widens to the primary route")

			row := tel.firstRow(t)
			assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, row.DecisionProvider)
			assert.Equal(t, secondKeyModel, row.DecisionModel)
			assert.Equal(t, int32(11), row.InputTokens)
			assert.Equal(t, int32(3), row.OutputTokens)
			tel.mu.Lock()
			assert.Len(t, tel.rows, 1, "one served turn records one telemetry row")
			tel.mu.Unlock()
			repo.mu.Lock()
			defer repo.mu.Unlock()
			require.Len(t, repo.debits, 1, "the refused attempts add no debit; the served turn is billed once")
			assert.Equal(t, secondKeyModel, repo.debits[0].RouterModel)
		})
	}
}

// TestCodeFastSecondUnlimitedAnthropicKeyIsTheLastIncludedRoute pins #527 on the
// Anthropic sibling: when every earlier included route refuses, the walk still ends
// on the second account's Anthropic route and bills that turn once.
func TestCodeFastSecondUnlimitedAnthropicKeyIsTheLastIncludedRoute(t *testing.T) {
	primaryOpenAI := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, http.StatusForbidden)
	primaryAnthropic := newSecondKeyUpstream(t, providers.FamilyAnthropic, http.StatusForbidden)
	secondOpenAI := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, http.StatusForbidden)
	secondAnthropic := newSecondKeyUpstream(t, providers.FamilyAnthropic, 0)
	clients := map[string]providers.Client{
		providers.ProviderCodeFastUnlimitedOpenAI:     secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI, primaryOpenAI, "synthetic-primary-key"),
		providers.ProviderCodeFastUnlimitedAnthropic:  secondKeyClient(providers.ProviderCodeFastUnlimitedAnthropic, primaryAnthropic, "synthetic-primary-key"),
		providers.ProviderCodeFastUnlimitedOpenAI2:    secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI2, secondOpenAI, "synthetic-second-key"),
		providers.ProviderCodeFastUnlimitedAnthropic2: secondKeyClient(providers.ProviderCodeFastUnlimitedAnthropic2, secondAnthropic, "synthetic-second-key"),
	}
	svc, ctx, repo, tel := newSecondKeyService(t, clients, secondKeyKeyed(true))
	rec := secondKeyRequest(t, svc, ctx)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "route-ok")
	require.Equal(t, providers.ProviderCodeFastUnlimitedAnthropic2, rec.Header().Get(requestcontext.HeaderRouterProvider))
	require.EqualValues(t, 1, secondAnthropic.hits.Load())
	auth, apiKey := secondAnthropic.credential()
	require.Empty(t, auth)
	require.Equal(t, "synthetic-second-key", apiKey)
	row := tel.firstRow(t)
	assert.Equal(t, providers.ProviderCodeFastUnlimitedAnthropic2, row.DecisionProvider)
	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Len(t, repo.debits, 1)
	assert.Equal(t, secondKeyModel, repo.debits[0].RouterModel)
}

// TestCodeFastSecondUnlimitedKeyUnsetLeavesTheWalkInert pins #527: with
// CODEFAST_API_KEY_2 unset the sibling has a registered client but is not
// deployment-keyed, so it is never called and the turn fails as before.
func TestCodeFastSecondUnlimitedKeyUnsetLeavesTheWalkInert(t *testing.T) {
	primaryOpenAI := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, http.StatusForbidden)
	secondOpenAI := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, 0)
	secondAnthropic := newSecondKeyUpstream(t, providers.FamilyAnthropic, 0)
	clients := map[string]providers.Client{
		providers.ProviderCodeFastUnlimitedOpenAI:     secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI, primaryOpenAI, "synthetic-primary-key"),
		providers.ProviderCodeFastUnlimitedOpenAI2:    secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI2, secondOpenAI, "synthetic-second-key"),
		providers.ProviderCodeFastUnlimitedAnthropic2: secondKeyClient(providers.ProviderCodeFastUnlimitedAnthropic2, secondAnthropic, "synthetic-second-key"),
	}
	keyed := map[string]struct{}{providers.ProviderCodeFastUnlimitedOpenAI: {}}
	svc, ctx, repo, _ := newSecondKeyService(t, clients, keyed)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(`{"model":"auto","max_tokens":64,"messages":[{"role":"user","content":"Name a tree."}]}`)
	err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)

	require.Error(t, err, "no keyed included route can serve, so the turn still fails")
	require.Positive(t, primaryOpenAI.hits.Load())
	require.Zero(t, secondOpenAI.hits.Load(), "an unset second key is never called")
	require.Zero(t, secondAnthropic.hits.Load())
	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Empty(t, repo.debits, "an unserved turn is not billed")
}
