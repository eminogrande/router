package proxy_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

// blipRouteScorer refuses the first `refusals` route selections with a transient
// policy-sidecar error and then serves a fixed roster. It models the pre-dispatch
// gap: the turn has no decision yet, so no upstream has been called and the
// rescue walk has nothing to walk.
type blipRouteScorer struct {
	mu       sync.Mutex
	inner    router.Router
	refusals int
	err      error
	calls    int
}

func (s *blipRouteScorer) Route(ctx context.Context, req router.Request) (router.Decision, error) {
	s.mu.Lock()
	idx := s.calls
	s.calls++
	s.mu.Unlock()
	if idx < s.refusals {
		return router.Decision{}, s.err
	}
	return s.inner.Route(ctx, req)
}

func (s *blipRouteScorer) routeCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// sidecarDeadlineErr is the shape a policy sidecar that missed its deadline
// leaves behind: the strategy's unavailable sentinel wrapping the deadline.
func sidecarDeadlineErr() error {
	return fmt.Errorf("policy sidecar missed its deadline: %w: %w", router.ErrHMMUnavailable, context.DeadlineExceeded)
}

// TestProxy_StreamingAutoHoldsThroughTransientPreDispatchRouteRefusal is the
// gap-1 regression: a streaming Auto turn whose *route selection* refuses
// transiently before any dispatch must keep the caller connected with
// keepalives and re-run route selection inside the existing bounded Auto retry
// budget, instead of answering 503 immediately with no wait.
func TestProxy_StreamingAutoHoldsThroughTransientPreDispatchRouteRefusal(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]

	for _, tc := range []struct {
		surface   string
		pingFrame string
		answerKey string
	}{
		{surface: "chat", pingFrame: ": keepalive", answerKey: `"content":"hi"`},
		{surface: "messages", pingFrame: "event: ping", answerKey: "event: message_start"},
		{surface: "responses", pingFrame: ": keepalive", answerKey: `"delta":"hi"`},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			scorer := &blipRouteScorer{
				inner:    fixedRosterScorer{choices: pool},
				refusals: 2,
				err:      sidecarDeadlineErr(),
			}
			a := &scriptedAutoProvider{last: succeedChatSSE(pool[0].Model)}
			b := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAuthoritativeHoldHarness(t, scorer, clients, keyed, authoritativeHoldFormats())

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAuthoritativeSurface(h.ctx, h.svc, tc.surface)
				require.NoError(t, err, "a transient pre-dispatch route refusal must be waited out, not returned")
				assertAutoSurfaceServed(t, tc.surface, true, rec, pool[0].Model)
				assert.GreaterOrEqual(t, time.Since(start), time.Second,
					"the turn must wait before re-running route selection")
				got := rec.Body.String()
				assert.Contains(t, got, tc.pingFrame, "the held stream must keep the caller connected")
				assert.Less(t, strings.Index(got, tc.pingFrame), strings.Index(got, tc.answerKey),
					"keepalives emitted during the pre-dispatch wait must precede answer bytes")
				assert.GreaterOrEqual(t, scorer.routeCalls(), 3, "route selection must have been re-run")
				require.Len(t, h.repo.recordedDebits(), 1)
			})
		})
	}
}

// A transient refusal that never recovers must end the held stream with the
// protocol's own terminal error inside the bounded budget: no silent EOF, no
// raw JSON appended after the stream started, and nothing debited.
func TestProxy_StreamingAutoExhaustsPreDispatchHoldCleanly(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]

	for _, tc := range []struct {
		surface   string
		pingFrame string
		terminal  string
	}{
		{surface: "chat", pingFrame: ": keepalive", terminal: `data: {"error":`},
		{surface: "messages", pingFrame: "event: ping", terminal: "event: error"},
		{surface: "responses", pingFrame: ": keepalive", terminal: "event: response.failed"},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			scorer := &blipRouteScorer{
				inner:    fixedRosterScorer{choices: pool},
				refusals: 1 << 30,
				err:      sidecarDeadlineErr(),
			}
			a := &scriptedAutoProvider{last: succeedChatSSE(pool[0].Model)}
			b := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAuthoritativeHoldHarness(t, scorer, clients, keyed, authoritativeHoldFormats())

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAuthoritativeSurface(h.ctx, h.svc, tc.surface)
				require.Error(t, err)
				require.ErrorIs(t, err, router.ErrHMMUnavailable)
				assert.GreaterOrEqual(t, time.Since(start), dispatch.AutoRetryBudget(),
					"a keepalive-held stream gets the configured budget")
				assert.Less(t, time.Since(start), dispatch.AutoRetryBudget()+30*time.Second,
					"the pre-dispatch hold stays inside the bounded budget")
				got := rec.Body.String()
				assert.Equal(t, http.StatusOK, rec.Code, "the stream was primed, so the turn cannot answer with an HTTP error status")
				assert.Contains(t, got, tc.pingFrame)
				assert.Equal(t, 1, strings.Count(got, tc.terminal), "exactly one protocol-native terminal error: %q", got)
				assert.Less(t, strings.Index(got, tc.pingFrame), strings.Index(got, tc.terminal))
				assert.Zero(t, a.callCount(), "a turn that never reached a route never calls an upstream")
				assert.Zero(t, b.callCount())
				assert.Empty(t, h.repo.recordedDebits())
			})
		})
	}
}

// The counter-case: a permanent route refusal keeps failing fast. No wait, no
// stream bytes, and the ingress handler still owns the single terminal error.
func TestProxy_StreamingAutoFailsFastOnPermanentPreDispatchRouteRefusal(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]

	for _, tc := range []struct {
		surface string
		err     error
	}{
		{surface: "chat", err: policy.ErrNoRoutableModels},
		{surface: "messages", err: policy.ErrNoRoutableModels},
		{surface: "chat", err: policy.ErrNoEligibleArm},
		{surface: "messages", err: policy.ErrNoEligibleArm},
	} {
		t.Run(tc.surface+"/"+tc.err.Error(), func(t *testing.T) {
			scorer := &blipRouteScorer{
				inner:    fixedRosterScorer{choices: pool},
				refusals: 1 << 30,
				err:      tc.err,
			}
			a := &scriptedAutoProvider{last: succeedChatSSE(pool[0].Model)}
			b := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAuthoritativeHoldHarness(t, scorer, clients, keyed, authoritativeHoldFormats())

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAuthoritativeSurface(h.ctx, h.svc, tc.surface)
				require.Error(t, err)
				require.ErrorIs(t, err, tc.err)
				assert.Less(t, time.Since(start), dispatch.SilentAutoRetryBudget(),
					"a permanent route refusal spends no retry window")
				assert.Empty(t, rec.Body.String(), "nothing reaches the stream: the handler writes the terminal error")
				assert.Equal(t, 1, scorer.routeCalls(), "a permanent route refusal is not re-run")
				assert.Zero(t, a.callCount())
				assert.Zero(t, b.callCount())
				assert.Empty(t, h.repo.recordedDebits())
			})
		})
	}
}

// A non-streaming Auto turn keeps its immediate JSON error: there is no stream
// to hold open, so the pre-dispatch hold must not delay it.
func TestProxy_NonStreamingAutoFailsFastOnTransientPreDispatchRouteRefusal(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	scorer := &blipRouteScorer{
		inner:    fixedRosterScorer{choices: pool},
		refusals: 1 << 30,
		err:      sidecarDeadlineErr(),
	}
	a := &scriptedAutoProvider{last: succeedChatSSE(pool[0].Model)}
	b := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
	clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
	keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
	h := newAuthoritativeHoldHarness(t, scorer, clients, keyed, authoritativeHoldFormats())

	synctest.Test(t, func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(h.ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(`{"model":"auto","stream":false,"max_tokens":1024,"messages":[{"role":"user","content":"Explain a tree."}]}`)

		start := time.Now()
		err := h.svc.ProxyOpenAIChatCompletion(h.ctx, body, rec, req)
		require.Error(t, err)
		require.ErrorIs(t, err, router.ErrHMMUnavailable)
		assert.Less(t, time.Since(start), dispatch.SilentAutoRetryBudget(),
			"an unprimed turn has no keepalive to hold the caller, so it fails fast")
		assert.Equal(t, 1, scorer.routeCalls())
		assert.Empty(t, h.repo.recordedDebits())
	})
}
