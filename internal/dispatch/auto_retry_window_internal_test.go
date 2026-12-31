package dispatch

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"syscall"
	"testing"
	"time"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/translate"
)

// autoRetryClock advances virtual time on sleep, so the retry budget is spent
// by the fixture's own waits rather than by the wall clock. When advance is
// negative, time stays frozen; when advance is zero, time advances by the
// requested sleep duration plus jitter.
type autoRetryClock struct {
	now     time.Time
	advance time.Duration
	jitter  time.Duration
	slept   []time.Duration
}

func (c *autoRetryClock) Now() time.Time { return c.now }

func (c *autoRetryClock) Sleep(ctx context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	switch {
	case c.advance < 0:
	case c.advance > 0:
		c.now = c.now.Add(c.advance)
	default:
		c.now = c.now.Add(d + c.jitter)
	}
	return ctx.Err()
}

type autoRetryPool struct {
	rounds [][]router.Decision
}

func (p *autoRetryPool) More(_ context.Context, tried map[string]struct{}, _ map[string]string) ([]router.Decision, bool) {
	for _, round := range p.rounds {
		var fresh []router.Decision
		for _, d := range round {
			if _, done := tried[d.Model]; !done {
				fresh = append(fresh, d)
			}
		}
		if len(fresh) > 0 {
			return fresh, false
		}
	}
	return nil, true
}

type autoRetryPorts struct {
	RescueCredentials
	RescueRouting
	RescueFunding
	RescueAttempts
	RescueMarkers
	RescueOverflow
	byokProvider string
	subPoolErr   bool
	realPoolErr  bool
}

func (autoRetryPorts) AutoRescueAllowed(context.Context) bool { return true }

func (autoRetryPorts) SiblingRescueAllowed(context.Context, bool) bool { return true }

func (autoRetryPorts) ShouldFailover(context.Context) bool { return true }

func (p autoRetryPorts) ResolveCredentials(ctx context.Context, provider, _ string, _ http.Header) context.Context {
	if p.byokProvider != "" && provider == p.byokProvider {
		return requestcontext.WithCredentials(ctx, &requestcontext.Credentials{Source: requestcontext.SourceBYOK})
	}
	return ctx
}

func (autoRetryPorts) ServedOnSubscription(context.Context) bool { return false }

func (p autoRetryPorts) IsSubscriptionPoolError(err error) bool {
	if p.realPoolErr {
		return credentials.IsSubscriptionPoolError(err)
	}
	return p.subPoolErr && err != nil
}

func (autoRetryPorts) SubscriptionOnlySiblingAllowed(context.Context) bool { return false }

func (autoRetryPorts) ResolveBindingsForDispatch(_ context.Context, d router.Decision) []catalog.ProviderBinding {
	return []catalog.ProviderBinding{{Provider: d.Provider}}
}

func (autoRetryPorts) SwitchedOptions(_ context.Context, base translate.EmitOptions, _ router.Decision, _ bool) (translate.EmitOptions, EffortResolution) {
	return base, EffortResolution{}
}

func (autoRetryPorts) FastMode(context.Context, string, string) bool { return false }

func (autoRetryPorts) Sibling(context.Context, string, string) string { return "" }

func (autoRetryPorts) WithFailureDetail(_ context.Context, marker string) string { return marker }

func (autoRetryPorts) PaidRescueContext(ctx context.Context, _ string) context.Context { return ctx }

func (autoRetryPorts) SiblingFundingAllowedAfterPrimary(context.Context) bool { return true }

func (autoRetryPorts) RescueCredentialContext(ctx context.Context, _ string) context.Context {
	return ctx
}

func (autoRetryPorts) PaidFallbackForbiddenOnProvider(context.Context, string, string) bool {
	return false
}

func (autoRetryPorts) RecordSubscriptionUnavailable(context.Context, string, string, error) {}

func (autoRetryPorts) SubscriptionPoolUnavailable(context.Context, string, string) bool { return false }

func (autoRetryPorts) IsContextOverflow(error) bool { return false }

func (autoRetryPorts) RecordTurnFailure(context.Context, string) {}

func (autoRetryPorts) NoteRescueReadmission(context.Context, router.Decision, router.Decision) {}

type autoRetryWalk struct {
	chain *RescueChain
	clock *autoRetryClock
	pool  *autoRetryPool
	ports *autoRetryPorts
	calls []string
}

type autoRetryWalkOptions struct {
	failure     error
	dispatch    func(model string, callIndex int) error
	rounds      [][]router.Decision
	siblings    []router.Decision
	disableAuto bool
	advance     time.Duration
	jitter      time.Duration
}

func newAutoRetryWalk(t *testing.T, opts autoRetryWalkOptions) *autoRetryWalk {
	t.Helper()
	w := &autoRetryWalk{
		clock: &autoRetryClock{now: time.Unix(1000, 0), advance: opts.advance, jitter: opts.jitter},
		pool:  &autoRetryPool{rounds: opts.rounds},
		ports: &autoRetryPorts{},
	}
	var auto *AutoRecovery
	if !opts.disableAuto {
		auto = &AutoRecovery{
			Providers: func() map[string]string { return map[string]string{providers.ProviderOpenRouter: "k"} },
			Allowed:   func(context.Context, router.Decision) bool { return true },
			More:      w.pool.More,
		}
	}
	summary := translate.ResponseSummary{}
	w.chain = &RescueChain{
		RescuePorts: RescuePorts{
			Credentials: w.ports,
			Routing:     w.ports,
			Funding:     w.ports,
			Attempts:    w.ports,
			Overflow:    w.ports,
			Dispatch: func(_ context.Context, in FailoverInputs) (int, error) {
				callIdx := len(w.calls)
				w.calls = append(w.calls, in.InitialDecision.Model)
				if opts.dispatch == nil {
					return 0, nil
				}
				err := opts.dispatch(in.InitialDecision.Model, callIdx)
				if err != nil && in.onAttemptError != nil {
					in.onAttemptError(err)
				}
				return 0, err
			},
		},
		Markers:     w.ports,
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		HTTPRequest: httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil),
		PreludeBuf:  NewPreludeBuffer(httptest.NewRecorder()),
		BuildAttempt: func(router.Decision, translate.EmitOptions, string, context.Context) (UpstreamAttempt, error) {
			return func(context.Context, router.Decision, Upstream) error { return nil }, nil
		},
		RespSummary:      &summary,
		Auto:             auto,
		AutoRetry:        AutoRetryWindow{Enabled: true, Now: w.clock.Now, Sleep: w.clock.Sleep},
		SiblingDecisions: opts.siblings,
		SiblingViable:    len(opts.siblings) > 0 || !opts.disableAuto,
		RescueArmed:      true,
		Decision:         router.Decision{Model: "primary", Provider: providers.ProviderOpenAI},
		ProxyErr:         opts.failure,
	}
	w.chain.HoldPrimary()
	w.chain.PrimaryFailureErr = opts.failure
	w.chain.noteAttemptError(opts.failure)
	return w
}

func (w *autoRetryWalk) run(ctx context.Context) {
	w.chain.SiblingRescue(ctx)
}

func transientFailures() error {
	return &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
}

func permanentFailure() error {
	return &providers.UpstreamErrorResponse{Status: http.StatusBadRequest}
}

func route(model string) router.Decision {
	return router.Decision{Model: model, Provider: providers.ProviderOpenRouter}
}

func TestAutoWalkRetriesTransientExhaustionUntilARoundServes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"upstream 5xx", &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}},
		{"upstream 429", &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}},
		{"real net op error", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}},
		{"real net deadline", &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}},
		{"eof", io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newAutoRetryWalk(t, autoRetryWalkOptions{
				failure:  tc.failure,
				siblings: []router.Decision{route("first"), route("second")},
				rounds:   [][]router.Decision{{route("first"), route("second")}},
				dispatch: func(model string, callIndex int) error {
					if callIndex < 2 {
						return tc.failure
					}
					if model == "second" {
						return nil
					}
					return tc.failure
				},
			})

			w.run(context.Background())

			if want := []string{"first", "second", "first", "second"}; !slices.Equal(w.calls, want) {
				t.Fatalf("dispatched = %v, want %v", w.calls, want)
			}
			if w.chain.ProxyErr != nil {
				t.Fatalf("proxyErr = %v, want the retried round to serve", w.chain.ProxyErr)
			}
			if len(w.clock.slept) != 1 || w.clock.slept[0] != autoRetryBackoff {
				t.Fatalf("slept = %v, want [%v]", w.clock.slept, autoRetryBackoff)
			}
		})
	}
}

func TestAutoWalkRetriesWalkWideTransientWhenLastRouteIsPermanent(t *testing.T) {
	t.Run("recovers after earlier route failed transiently and last returned 400", func(t *testing.T) {
		w := newAutoRetryWalk(t, autoRetryWalkOptions{
			failure:  transientFailures(),
			siblings: []router.Decision{route("first"), route("second")},
			rounds:   [][]router.Decision{{route("first"), route("second")}},
			dispatch: func(model string, callIndex int) error {
				if callIndex == 0 {
					return &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}
				}
				if callIndex == 1 {
					return permanentFailure()
				}
				if model == "first" {
					return nil
				}
				return permanentFailure()
			},
		})

		w.run(context.Background())

		if want := []string{"first", "second", "first"}; !slices.Equal(w.calls, want) {
			t.Fatalf("dispatched = %v, want %v", w.calls, want)
		}
		if w.chain.ProxyErr != nil {
			t.Fatalf("proxyErr = %v, want recovered round", w.chain.ProxyErr)
		}
		if len(w.clock.slept) != 1 {
			t.Fatalf("slept = %v, want 1 wait", w.clock.slept)
		}
	})

	t.Run("primary transient and sibling permanent still retries round 2 and stops if round 2 is permanent-only", func(t *testing.T) {
		w := newAutoRetryWalk(t, autoRetryWalkOptions{
			failure:  &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET},
			siblings: []router.Decision{route("sib")},
			rounds:   [][]router.Decision{{route("primary"), route("sib")}},
			dispatch: func(string, int) error {
				return &providers.UpstreamErrorResponse{Status: http.StatusForbidden}
			},
		})
		w.chain.Auto.mark("primary")

		w.run(context.Background())

		if want := []string{"sib", "primary", "sib"}; !slices.Equal(w.calls, want) {
			t.Fatalf("dispatched = %v, want %v", w.calls, want)
		}
		if len(w.clock.slept) != 1 {
			t.Fatalf("slept = %v, want 1 wait before permanent-only round 2 stops", w.clock.slept)
		}
		if upstreamStatus(w.chain.ProxyErr) != http.StatusForbidden {
			t.Fatalf("proxyErr = %v, want 403 preserved", w.chain.ProxyErr)
		}
	})
}

func TestAutoWalkDoesNotRetryPermanentOnlyExhaustion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"upstream 400", &providers.UpstreamErrorResponse{Status: http.StatusBadRequest}},
		{"upstream 403", &providers.UpstreamErrorResponse{Status: http.StatusForbidden}},
		{"upstream 404", &providers.UpstreamErrorResponse{Status: http.StatusNotFound}},
		{"billing blocked", &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired}},
		{"caller cancelled", context.Canceled},
		{"unbound exhausted", exhaustedError{cause: &providers.UpstreamStatusError{Status: http.StatusServiceUnavailable}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newAutoRetryWalk(t, autoRetryWalkOptions{
				failure:  tc.failure,
				siblings: []router.Decision{route("first")},
				rounds:   [][]router.Decision{{route("first")}},
				dispatch: func(string, int) error {
					return tc.failure
				},
			})

			w.run(context.Background())

			if want := []string{"first"}; !slices.Equal(w.calls, want) {
				t.Fatalf("dispatched = %v, want %v", w.calls, want)
			}
			if len(w.clock.slept) != 0 {
				t.Fatalf("slept = %v, want no wait on a permanent-only failure", w.clock.slept)
			}
		})
	}
}

func assertClampedRetryAfterSpendsBudget(t *testing.T, slept []time.Duration) {
	t.Helper()
	var spent time.Duration
	for _, waited := range slept {
		spent += waited
		if waited > 2*time.Minute {
			t.Fatalf("slept %v, must never exceed the 120s Retry-After", waited)
		}
	}
	if spent != AutoRetryBudget() {
		t.Fatalf("slept %v, want the whole %v budget spent across clamped waits", slept, AutoRetryBudget())
	}
}

func TestAutoWalkRespectsRetryAfterClampedToBudget(t *testing.T) {
	t.Run("honours Retry-After above backoff", func(t *testing.T) {
		rateLimited := &providers.UpstreamErrorResponse{
			Status:  http.StatusTooManyRequests,
			Headers: http.Header{"Retry-After": []string{"5"}},
		}
		w := newAutoRetryWalk(t, autoRetryWalkOptions{
			failure:  rateLimited,
			siblings: []router.Decision{route("first"), route("second")},
			rounds:   [][]router.Decision{{route("first"), route("second")}},
			dispatch: func(_ string, callIndex int) error {
				if callIndex == 0 {
					return rateLimited
				}
				if callIndex == 1 {
					return permanentFailure()
				}
				return nil
			},
		})

		w.run(context.Background())

		if w.chain.ProxyErr != nil {
			t.Fatalf("proxyErr = %v, want round 2 to succeed", w.chain.ProxyErr)
		}
		if want := []time.Duration{5 * time.Second}; !slices.Equal(w.clock.slept, want) {
			t.Fatalf("slept = %v, want %v (even when last route in round 1 returned 400)", w.clock.slept, want)
		}
	})

	t.Run("clamps oversized Retry-After to the remaining budget", func(t *testing.T) {
		rateLimited := &providers.UpstreamErrorResponse{
			Status:  http.StatusTooManyRequests,
			Headers: http.Header{"Retry-After": []string{"120"}},
		}
		w := newAutoRetryWalk(t, autoRetryWalkOptions{
			failure:  rateLimited,
			siblings: []router.Decision{route("first")},
			rounds:   [][]router.Decision{{route("first")}},
			dispatch: func(string, int) error {
				return rateLimited
			},
		})

		w.run(context.Background())

		assertClampedRetryAfterSpendsBudget(t, w.clock.slept)
		if w.chain.ProxyErr == nil {
			t.Fatal("terminal error must survive")
		}
	})

	t.Run("Retry-After zero falls back to backoff", func(t *testing.T) {
		rateLimited := &providers.UpstreamErrorResponse{
			Status:  http.StatusTooManyRequests,
			Headers: http.Header{"Retry-After": []string{"0"}},
		}
		w := newAutoRetryWalk(t, autoRetryWalkOptions{
			failure:  rateLimited,
			siblings: []router.Decision{route("first")},
			rounds:   [][]router.Decision{{route("first")}},
			dispatch: func(_ string, callIndex int) error {
				if callIndex == 0 {
					return rateLimited
				}
				return nil
			},
		})

		w.run(context.Background())

		if w.chain.ProxyErr != nil {
			t.Fatalf("proxyErr = %v, want round 2 to serve", w.chain.ProxyErr)
		}
		if want := []time.Duration{autoRetryBackoff}; !slices.Equal(w.clock.slept, want) {
			t.Fatalf("slept = %v, want %v", w.clock.slept, want)
		}
	})
}

func TestAutoWalkToleratesRealOSTimerJitter(t *testing.T) {
	w := newAutoRetryWalk(t, autoRetryWalkOptions{
		failure:  transientFailures(),
		siblings: []router.Decision{route("first")},
		rounds:   [][]router.Decision{{route("first")}},
		jitter:   -time.Microsecond,
		dispatch: func(_ string, callIndex int) error {
			if callIndex < 3 {
				return transientFailures()
			}
			return nil
		},
	})

	w.run(context.Background())

	if w.chain.ProxyErr != nil {
		t.Fatalf("proxyErr = %v, want recovery despite 1us early timer wakeups", w.chain.ProxyErr)
	}
	if len(w.clock.slept) != 3 {
		t.Fatalf("slept = %v, want 3 waits across jittery sleeps", w.clock.slept)
	}
}

func TestAutoWalkStopsRetryingAfterTheBudget(t *testing.T) {
	w := newAutoRetryWalk(t, autoRetryWalkOptions{
		failure:  transientFailures(),
		siblings: []router.Decision{route("first")},
		rounds:   [][]router.Decision{{route("first")}},
		dispatch: func(string, int) error {
			return transientFailures()
		},
	})

	w.run(context.Background())

	if w.chain.ProxyErr == nil {
		t.Fatal("the terminal error must survive the retry window")
	}
	var spent time.Duration
	for _, d := range w.clock.slept {
		spent += d
	}
	if spent != AutoRetryBudget() {
		t.Fatalf("waited %v, want exact %v budget", spent, AutoRetryBudget())
	}
}

func TestAutoWalkStopsRetryingWhenTheSleepDoesNotAdvanceTheClock(t *testing.T) {
	for _, tc := range []struct {
		name    string
		advance time.Duration
	}{
		{"frozen clock", -1},
		{"sub-millisecond no-op sleep", time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newAutoRetryWalk(t, autoRetryWalkOptions{
				failure:  transientFailures(),
				siblings: []router.Decision{route("first")},
				rounds:   [][]router.Decision{{route("first")}},
				advance:  tc.advance,
				dispatch: func(string, int) error {
					return transientFailures()
				},
			})

			done := make(chan struct{})
			go func() {
				defer close(done)
				w.run(context.Background())
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("a sleep hook that does not advance the clock must not spin the retry loop")
			}
			if len(w.clock.slept) != 1 {
				t.Fatalf("slept %d times, want the retry abandoned after one non-advancing wait", len(w.clock.slept))
			}
			if w.chain.ProxyErr == nil {
				t.Fatal("the terminal error must survive an abandoned retry")
			}
		})
	}
}

func TestAutoWalkRetriesStopWhenTheCallerDisconnects(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w := newAutoRetryWalk(t, autoRetryWalkOptions{
		failure:  transientFailures(),
		siblings: []router.Decision{route("first")},
		rounds:   [][]router.Decision{{route("first")}},
		dispatch: func(string, int) error {
			return transientFailures()
		},
	})
	w.chain.HTTPRequest = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	w.chain.AutoRetry.Sleep = func(sleepCtx context.Context, d time.Duration) error {
		cancel()
		return w.clock.Sleep(sleepCtx, d)
	}

	w.run(ctx)

	if w.chain.ProxyErr == nil {
		t.Fatal("a disconnected caller must end the retry window with the terminal error")
	}
	if len(w.clock.slept) != 1 {
		t.Fatalf("slept = %v, want stop after disconnect", w.clock.slept)
	}
}

func TestAutoWalkRetriesStopOnceAnswerBytesReachedTheCaller(t *testing.T) {
	w := newAutoRetryWalk(t, autoRetryWalkOptions{
		failure:  transientFailures(),
		siblings: []router.Decision{route("first")},
		rounds:   [][]router.Decision{{route("first")}},
		dispatch: func(string, int) error {
			return transientFailures()
		},
	})
	w.chain.AutoRetry.Sleep = func(sleepCtx context.Context, d time.Duration) error {
		w.chain.PreludeBuf.committed.Store(true)
		return w.clock.Sleep(sleepCtx, d)
	}

	w.run(context.Background())

	if len(w.clock.slept) != 1 {
		t.Fatalf("slept = %v, want the retry abandoned after the answer committed", w.clock.slept)
	}
	if len(w.calls) != 1 {
		t.Fatalf("dispatched = %v, want no retry round after answer bytes committed", w.calls)
	}
}

func TestAutoWalkRewalksFixedOrder(t *testing.T) {
	w := newAutoRetryWalk(t, autoRetryWalkOptions{
		failure:     transientFailures(),
		disableAuto: true,
		siblings:    []router.Decision{route("sib")},
		dispatch: func(model string, callIndex int) error {
			if callIndex < 1 || model != "primary" {
				return transientFailures()
			}
			return nil
		},
	})

	w.run(context.Background())

	if want := []string{"sib", "primary"}; !slices.Equal(w.calls, want) {
		t.Fatalf("dispatched = %v, want %v", w.calls, want)
	}
	if w.chain.ProxyErr != nil {
		t.Fatalf("proxyErr = %v, want primary to succeed on round 2", w.chain.ProxyErr)
	}
}

func mixedSavedDeployAuto(savedRoute, deployRoute router.Decision) *AutoRecovery {
	nextUntried := func(tried map[string]struct{}, candidate router.Decision) ([]router.Decision, bool) {
		if _, done := tried[candidate.Model]; done {
			return nil, true
		}
		return []router.Decision{candidate}, false
	}
	return &AutoRecovery{
		SavedKeys:   true,
		Providers:   func() map[string]string { return map[string]string{providers.ProviderFireworks: "saved-key"} },
		Deployments: func() map[string]string { return map[string]string{providers.ProviderOpenRouter: "deploy-key"} },
		Allowed:     func(context.Context, router.Decision) bool { return true },
		More: func(_ context.Context, tried map[string]struct{}, available map[string]string) ([]router.Decision, bool) {
			if _, ok := available[providers.ProviderFireworks]; ok {
				return nextUntried(tried, savedRoute)
			}
			if _, ok := available[providers.ProviderOpenRouter]; ok {
				return nextUntried(tried, deployRoute)
			}
			return nil, true
		},
	}
}

func TestAutoWalkRestoresMixedSavedKeysAndDeployments(t *testing.T) {
	savedRoute := router.Decision{Model: "saved-m", Provider: providers.ProviderFireworks}
	deployRoute := router.Decision{Model: "deploy-m", Provider: providers.ProviderOpenRouter}
	w := newAutoRetryWalk(t, autoRetryWalkOptions{
		failure:  transientFailures(),
		siblings: []router.Decision{savedRoute},
		dispatch: func(_ string, callIndex int) error {
			if callIndex < 3 {
				return transientFailures()
			}
			return nil
		},
	})
	w.ports.byokProvider = providers.ProviderFireworks
	w.chain.customerKeyOnly = true
	w.chain.Auto = mixedSavedDeployAuto(savedRoute, deployRoute)

	w.run(context.Background())

	if want := []string{"saved-m", "deploy-m", "saved-m", "deploy-m"}; !slices.Equal(w.calls, want) {
		t.Fatalf("dispatched = %v, want %v", w.calls, want)
	}
}

func TestTransientAutoFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"5xx", &providers.UpstreamErrorResponse{Status: http.StatusBadGateway}, true},
		{"429", &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}, true},
		{"529", &providers.UpstreamErrorResponse{Status: 529}, true},
		{"real net op reset", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, true},
		{"real net op deadline", &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, true},
		{"idle timeout", providers.ErrUpstreamIdleTimeout, true},
		{"eof", io.EOF, true},
		{"400", &providers.UpstreamErrorResponse{Status: http.StatusBadRequest}, false},
		{"403", &providers.UpstreamErrorResponse{Status: http.StatusForbidden}, false},
		{"404", &providers.UpstreamErrorResponse{Status: http.StatusNotFound}, false},
		{"billing", &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired}, false},
		{"cancelled", context.Canceled, false},
		{"bare deadline", context.DeadlineExceeded, false},
		{"unbound exhausted", exhaustedError{cause: &providers.UpstreamStatusError{Status: http.StatusServiceUnavailable}}, false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := transientAutoFailure(tc.err); got != tc.want {
				t.Fatalf("transientAutoFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// Production classifies seat throttling as a subscription pool error because the
// throttled sentinel wraps the pool-unavailable sentinel. The walk must still
// hold the turn open for it, while every other pool refusal ends the window.
func TestAutoWalkRetriesThrottledSeatsButNoOtherSubscriptionPoolRefusal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		retry   bool
	}{
		{"seat throttled", credentials.ErrSubscriptionPoolThrottled, true},
		{"caller plan throttled", credentials.ErrCallerPlanThrottled, true},
		{"pool unavailable", credentials.ErrSubscriptionPoolUnavailable, false},
		{"pool exhausted", credentials.ErrSubscriptionPoolExhausted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newAutoRetryWalk(t, autoRetryWalkOptions{
				failure:  tc.failure,
				siblings: []router.Decision{route("first")},
				rounds:   [][]router.Decision{{route("first")}},
				dispatch: func(string, int) error {
					return tc.failure
				},
			})
			w.ports.realPoolErr = true
			if !w.ports.IsSubscriptionPoolError(tc.failure) {
				t.Fatal("fixture must be a subscription pool error in production classification")
			}

			w.run(context.Background())

			if tc.retry {
				if len(w.calls) < 2 || len(w.clock.slept) == 0 {
					t.Fatalf("dispatched = %v, slept = %v, want the throttled turn held open across rounds", w.calls, w.clock.slept)
				}
				return
			}
			if want := []string{"first"}; !slices.Equal(w.calls, want) || len(w.clock.slept) != 0 {
				t.Fatalf("dispatched = %v, slept = %v, want %v and no wait on a final pool refusal", w.calls, w.clock.slept, want)
			}
		})
	}
}

func TestAutoWalkSkipsRetryOnSubscriptionPoolRefusal(t *testing.T) {
	w := newAutoRetryWalk(t, autoRetryWalkOptions{
		failure:     &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded},
		disableAuto: true,
		dispatch: func(string, int) error {
			return transientFailures()
		},
	})
	w.ports.subPoolErr = true

	w.run(context.Background())

	if len(w.clock.slept) != 0 {
		t.Fatalf("slept = %v, want zero retries on subscription pool refusal", w.clock.slept)
	}
}
