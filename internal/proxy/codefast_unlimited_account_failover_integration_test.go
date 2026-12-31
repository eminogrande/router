package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
)

// #568: a proven account-level 429 on one CodeFast Unlimited protocol binding is
// shared by the other protocol binding of the same deployment credential, so the
// walk must try the independently funded sibling account before that duplicate.
// The deferred binding stays in the walk: it is attempted when every earlier route
// refuses.
//
// accountRefusalBody is the shape production telemetry recorded for the refusal
// (429 rate_limit_error); rateLimitedBody is a bare 429.
const (
	accountRefusalBody = `{"error":{"message":"Rate limit reached","type":"rate_limit_error","code":"rate_limit_exceeded"}}`
	rateLimitedBody    = `{"error":{"message":"synthetic unavailable"}}`
)

// codeFastAccountLog records, in call order, which provider every synthetic
// CodeFast Unlimited endpoint was asked to serve.
type codeFastAccountLog struct {
	mu    sync.Mutex
	order []string
	auths []string
}

func (l *codeFastAccountLog) add(provider, auth, apiKey string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.order = append(l.order, provider)
	if auth != "" {
		l.auths = append(l.auths, auth)
		return
	}
	l.auths = append(l.auths, apiKey)
}

func (l *codeFastAccountLog) snapshot() ([]string, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.order...), append([]string(nil), l.auths...)
}

// codeFastAccountUpstream is a synthetic CodeFast Unlimited endpoint answering one
// fixed status; status 0 serves a small success.
func codeFastAccountUpstream(t *testing.T, log *codeFastAccountLog, provider string, status int, body string) *httptest.Server {
	t.Helper()
	family := providers.FamilyFor(provider)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("read synthetic request body: %v", err)
			http.Error(w, "unreadable request", http.StatusBadRequest)
			return
		}
		log.add(provider, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return
		}
		if family == providers.FamilyAnthropic {
			_, _ = io.WriteString(w, `{"id":"msg_synthetic","type":"message","role":"assistant","model":"qwen4-max","content":[{"type":"text","text":"route-ok"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":3}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chat_synthetic","object":"chat.completion","model":"qwen4-max","choices":[{"index":0,"message":{"role":"assistant","content":"route-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3}}`)
	}))
	t.Cleanup(server.Close)
	return server
}

func codeFastAccountClient(provider string, server *httptest.Server, key string) providers.Client {
	if providers.FamilyFor(provider) == providers.FamilyAnthropic {
		return anthropic.NewClient(key, server.URL, anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey)).
			WithModelIDMap(map[string]string{secondKeyModel: "qwen4-max"})
	}
	return openaicompat.NewClientWithModelIDMap(key, server.URL, map[string]string{secondKeyModel: "qwen4-max"})
}

// codeFastAccountRoutes builds one synthetic endpoint per provider and registers a
// client for each provider named in clients. refusalBody answers every refusal.
func codeFastAccountRoutes(t *testing.T, log *codeFastAccountLog, statuses map[string]int, clients map[string]struct{}, refusalBody string) map[string]providers.Client {
	t.Helper()
	out := make(map[string]providers.Client, len(clients))
	for provider := range clients {
		server := codeFastAccountUpstream(t, log, provider, statuses[provider], refusalBody)
		key := "synthetic-primary-key"
		if provider == providers.ProviderCodeFastUnlimitedOpenAI2 || provider == providers.ProviderCodeFastUnlimitedAnthropic2 {
			key = "synthetic-second-key"
		}
		out[provider] = codeFastAccountClient(provider, server, key)
	}
	return out
}

func codeFastAccountKeyed(second bool) map[string]struct{} {
	keyed := map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:    {},
		providers.ProviderCodeFastUnlimitedAnthropic: {},
	}
	if second {
		keyed[providers.ProviderCodeFastUnlimitedOpenAI2] = struct{}{}
		keyed[providers.ProviderCodeFastUnlimitedAnthropic2] = struct{}{}
	}
	return keyed
}

func codeFastAccountTurn(t *testing.T, svc *proxy.Service, ctx context.Context) (*httptest.ResponseRecorder, error) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(`{"model":"auto","max_tokens":64,"messages":[{"role":"user","content":"Name a tree."}]}`)
	err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
	return rec, err
}

// TestCodeFastUnlimitedAccountRefusalPrefersTheSiblingAccount pins #568: after the
// primary account's OpenAI binding answers 429, the walk must ask the independently
// funded second account next instead of the primary account's Anthropic binding,
// which draws on the budget that just refused. Before the change the order was
// openai(429) -> anthropic(429) -> openai_2(200).
func TestCodeFastUnlimitedAccountRefusalPrefersTheSiblingAccount(t *testing.T) {
	for name, refusalBody := range map[string]string{"bare-429": rateLimitedBody, "rate-limit-error-429": accountRefusalBody} {
		t.Run(name, func(t *testing.T) {
			log := &codeFastAccountLog{}
			statuses := map[string]int{
				providers.ProviderCodeFastUnlimitedOpenAI:     http.StatusTooManyRequests,
				providers.ProviderCodeFastUnlimitedAnthropic:  http.StatusTooManyRequests,
				providers.ProviderCodeFastUnlimitedOpenAI2:    0,
				providers.ProviderCodeFastUnlimitedAnthropic2: 0,
			}
			clients := codeFastAccountRoutes(t, log, statuses, map[string]struct{}{
				providers.ProviderCodeFastUnlimitedOpenAI:     {},
				providers.ProviderCodeFastUnlimitedAnthropic:  {},
				providers.ProviderCodeFastUnlimitedOpenAI2:    {},
				providers.ProviderCodeFastUnlimitedAnthropic2: {},
			}, refusalBody)
			svc, ctx, repo, _ := newSecondKeyService(t, clients, codeFastAccountKeyed(true))

			rec, err := codeFastAccountTurn(t, svc, ctx)

			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), "route-ok")
			order, auths := log.snapshot()
			assert.Equal(t, []string{
				providers.ProviderCodeFastUnlimitedOpenAI,
				providers.ProviderCodeFastUnlimitedOpenAI2,
			}, order, "the sibling account answers before the refused account's other protocol")
			assert.Equal(t, []string{"Bearer synthetic-primary-key", "Bearer synthetic-second-key"}, auths,
				"each route keeps its own credential")
			repo.mu.Lock()
			defer repo.mu.Unlock()
			require.Len(t, repo.debits, 1, "the served turn is billed once")
		})
	}
}

// TestCodeFastUnlimitedAccountRefusalStillTriesTheDeferredProtocol pins #568 on an
// all-down turn: the deferred binding is only moved behind the sibling account, it
// is never dropped. Every callable route is still asked, and the turn's capacity
// classification is the one #573 gives the refusal: a bare 429 is a transient
// capacity refusal, an upstream typed as a plan or usage limit keeps its own
// permanent outcome.
func TestCodeFastUnlimitedAccountRefusalStillTriesTheDeferredProtocol(t *testing.T) {
	for name, refusal := range map[string]struct {
		body    string
		outcome dispatch.ExhaustionOutcome
	}{
		"bare-429":             {body: rateLimitedBody, outcome: dispatch.ExhaustionTransient},
		"rate-limit-error-429": {body: accountRefusalBody, outcome: dispatch.ExhaustionPermanent},
	} {
		t.Run(name, func(t *testing.T) {
			log := &codeFastAccountLog{}
			statuses := map[string]int{
				providers.ProviderCodeFastUnlimitedOpenAI:     http.StatusTooManyRequests,
				providers.ProviderCodeFastUnlimitedAnthropic:  http.StatusTooManyRequests,
				providers.ProviderCodeFastUnlimitedOpenAI2:    http.StatusTooManyRequests,
				providers.ProviderCodeFastUnlimitedAnthropic2: http.StatusTooManyRequests,
			}
			clients := codeFastAccountRoutes(t, log, statuses, map[string]struct{}{
				providers.ProviderCodeFastUnlimitedOpenAI:     {},
				providers.ProviderCodeFastUnlimitedAnthropic:  {},
				providers.ProviderCodeFastUnlimitedOpenAI2:    {},
				providers.ProviderCodeFastUnlimitedAnthropic2: {},
			}, refusal.body)
			svc, ctx, repo, _ := newSecondKeyService(t, clients, codeFastAccountKeyed(true))

			_, err := codeFastAccountTurn(t, svc, ctx)

			require.Error(t, err, "every route refused")
			order, _ := log.snapshot()
			assert.Equal(t, []string{
				providers.ProviderCodeFastUnlimitedOpenAI,
				providers.ProviderCodeFastUnlimitedOpenAI2,
				providers.ProviderCodeFastUnlimitedAnthropic,
				providers.ProviderCodeFastUnlimitedAnthropic2,
			}, order, "the deferred binding is still attempted after the sibling account")
			assert.Equal(t, refusal.outcome, dispatch.ExhaustionOutcomeOf(err))
			repo.mu.Lock()
			defer repo.mu.Unlock()
			require.Empty(t, repo.debits, "an unserved turn is not billed")
		})
	}
}

// TestCodeFastUnlimitedSoleAccountKeepsTheBindingOrder pins #568 when no second
// account is configured: nothing is deferred, so the walk keeps asking both
// protocol bindings of the one account in binding order.
func TestCodeFastUnlimitedSoleAccountKeepsTheBindingOrder(t *testing.T) {
	log := &codeFastAccountLog{}
	statuses := map[string]int{
		providers.ProviderCodeFastUnlimitedOpenAI:    http.StatusTooManyRequests,
		providers.ProviderCodeFastUnlimitedAnthropic: http.StatusTooManyRequests,
	}
	clients := codeFastAccountRoutes(t, log, statuses, map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:    {},
		providers.ProviderCodeFastUnlimitedAnthropic: {},
	}, rateLimitedBody)
	svc, ctx, _, _ := newSecondKeyService(t, clients, codeFastAccountKeyed(false))

	_, err := codeFastAccountTurn(t, svc, ctx)

	require.Error(t, err)
	order, auths := log.snapshot()
	assert.Equal(t, []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
	}, order, "a sole account is tried in binding order")
	assert.Equal(t, []string{"Bearer synthetic-primary-key", "synthetic-primary-key"}, auths)
}

// TestCodeFastUnlimitedUncallableSiblingKeepsTheBindingOrder pins #568 when the
// sibling account cannot be called: a route without a client is skipped, so it is
// not a callable alternative and the refused account's other protocol stays next.
func TestCodeFastUnlimitedUncallableSiblingKeepsTheBindingOrder(t *testing.T) {
	log := &codeFastAccountLog{}
	statuses := map[string]int{
		providers.ProviderCodeFastUnlimitedOpenAI:    http.StatusTooManyRequests,
		providers.ProviderCodeFastUnlimitedAnthropic: http.StatusTooManyRequests,
	}
	clients := codeFastAccountRoutes(t, log, statuses, map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:    {},
		providers.ProviderCodeFastUnlimitedAnthropic: {},
	}, rateLimitedBody)
	svc, ctx, _, _ := newSecondKeyService(t, clients, codeFastAccountKeyed(true))

	_, err := codeFastAccountTurn(t, svc, ctx)

	require.Error(t, err)
	order, _ := log.snapshot()
	assert.Equal(t, []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
	}, order, "an uncallable sibling account buys no reordering")
}
