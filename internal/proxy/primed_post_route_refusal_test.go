package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

func (w *lateWriteRecorder) writtenBody() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

// A transient pre-dispatch route hold starts a stream prime during routeTurn.
// When a post-route check refuses the turn after routeTurn returned, the
// entrypoint must end the already-primed stream with the protocol's own
// terminal error frame. Returning the error alone leaves the caller with a
// silent EOF, because the prime already wrote the response head.
func TestProxy_PrimedStreamPostRouteProviderRefusalEmitsTerminalError(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]

	for _, tc := range []struct {
		surface  string
		ping     string
		terminal string
	}{
		{surface: "chat", ping: ": keepalive", terminal: `data: {"error":`},
		{surface: "messages", ping: "event: ping", terminal: "event: error\ndata: "},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			scorer := &blipRouteScorer{
				inner:    fixedRosterScorer{choices: pool},
				refusals: 2,
				err:      sidecarDeadlineErr(),
			}
			// The routed provider has no client, so checkProviderOrAutoRescue
			// refuses after routeTurn handed back a started prime.
			upstream := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
			clients := map[string]providers.Client{pool[1].Provider: upstream}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			formats := ingress.New(50 * time.Millisecond)
			formats.PrimeDelay = 300 * time.Millisecond
			h := newAuthoritativeHoldHarness(t, scorer, clients, keyed, formats)

			baseline := primeLoopGoroutines()
			rec := newLateWriteRecorder()
			err := callHoldSurfaceWithWriter(h.ctx, h.svc, tc.surface, rec)
			rec.markReturned()

			require.Error(t, err)
			require.ErrorIs(t, err, dispatch.ErrProviderNotConfigured,
				"the turn must fail after routeTurn returned, not inside it")
			require.Equal(t, 3, scorer.routeCalls(),
				"the hold must have waited out the transient refusal, so routeTurn started a prime")

			time.Sleep(formats.PrimeDelay + 10*formats.Keepalive)
			body := rec.writtenBody()
			ping := strings.Index(body, tc.ping)
			require.GreaterOrEqual(t, ping, 0, "the held prime must have written keepalives: %q", body)
			terminal := strings.Index(body, tc.terminal)
			require.GreaterOrEqual(t, terminal, 0,
				"a post-route refusal after keepalives must not end in a silent EOF: %q", body)
			assert.Less(t, ping, terminal, "the keepalive must precede the terminal error frame: %q", body)
			assert.Equal(t, 1, strings.Count(body, tc.terminal),
				"exactly one protocol-native terminal error frame: %q", body)

			lateBytes, lateHeaders := rec.late()
			assert.Zero(t, lateBytes, "no byte may reach the caller after the handler returned")
			assert.Zero(t, lateHeaders, "no header may be written after the handler returned")
			assert.Equal(t, baseline, primeLoopGoroutines(), "no prime goroutine may leak")
			assert.Zero(t, upstream.callCount(), "a turn that never reached dispatch calls no upstream")
			assert.Empty(t, h.repo.recordedDebits())
		})
	}
}

// A streaming Auto turn whose post-route codex endpoint check refuses the turn
// after a transient hold primed the stream must also end with exactly one
// protocol-native terminal error frame, not a silent EOF.
func TestProxy_PrimedStreamAvoidCodexRefusalEmitsTerminalError(t *testing.T) {
	const model = "gpt-6-astra"
	choices := []router.Decision{{Provider: providers.ProviderOpenAI, Model: model, Reason: "auto"}}
	scorer := &blipRouteScorer{
		inner:    fixedRosterScorer{choices: choices},
		refusals: 2,
		err:      sidecarDeadlineErr(),
	}
	upstream := &scriptedAutoProvider{last: succeedChatSSE(model)}
	clients := map[string]providers.Client{providers.ProviderOpenAI: upstream}
	// No deployment OpenAI fallback key, so avoidCodexOnChatEndpoint refuses a
	// subscription-only OpenAI chat turn after the hold primed the stream.
	keyed := map[string]struct{}{}
	formats := ingress.New(50 * time.Millisecond)
	formats.PrimeDelay = 300 * time.Millisecond
	h := newAuthoritativeHoldHarness(t, scorer, clients, keyed, formats)

	ctx := context.WithValue(h.ctx, credentials.OpenAISubscriptionContextKey{}, "synthetic-codex-subscription-token")
	ctx = context.WithValue(ctx, credentials.OpenAIAccountIDContextKey{}, "acct_test_codex")
	// "seed" is a chat-completions-only parameter, so the turn stays on the
	// chat endpoint and the codex endpoint check applies.
	body := []byte(`{"model":"auto","stream":true,"max_tokens":1024,"seed":1,` +
		`"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object","properties":{}}}}],` +
		`"messages":[{"role":"user","content":"Explain a tree."},{"role":"assistant","content":"A tree."},` +
		`{"role":"user","content":"Explain a leaf."},{"role":"user","content":"Explain a root."}]}`)

	baseline := primeLoopGoroutines()
	rec := newLateWriteRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	err := h.svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
	rec.markReturned()

	require.Error(t, err)
	require.ErrorIs(t, err, credentials.ErrSubscriptionUnavailableForTurn,
		"avoidCodexOnChatEndpoint refuses a subscription-only chat turn with no paid fallback key")
	require.Equal(t, 3, scorer.routeCalls(),
		"the hold must have waited out the transient refusal, so routeTurn started a prime")

	time.Sleep(formats.PrimeDelay + 10*formats.Keepalive)
	written := rec.writtenBody()
	ping := strings.Index(written, ": keepalive")
	require.GreaterOrEqual(t, ping, 0, "the held prime must have written keepalives: %q", written)
	terminal := strings.Index(written, `data: {"error":`)
	require.GreaterOrEqual(t, terminal, 0,
		"the avoidCodexOnChatEndpoint refusal after keepalives must not end in a silent EOF: %q", written)
	assert.Less(t, ping, terminal, "the keepalive must precede the terminal error frame: %q", written)
	assert.Equal(t, 1, strings.Count(written, `data: {"error":`),
		"exactly one protocol-native terminal error frame: %q", written)

	lateBytes, lateHeaders := rec.late()
	assert.Zero(t, lateBytes, "no byte may reach the caller after the handler returned")
	assert.Zero(t, lateHeaders, "no header may be written after the handler returned")
	assert.Equal(t, baseline, primeLoopGoroutines(), "no prime goroutine may leak")
	assert.Zero(t, upstream.callCount(), "a turn that never reached dispatch calls no upstream")
	assert.Empty(t, h.repo.recordedDebits())
}
