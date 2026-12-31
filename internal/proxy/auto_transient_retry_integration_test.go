package proxy_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

type scriptedAutoProvider struct {
	mu     sync.Mutex
	calls  int
	bodies [][]byte
	steps  []func(w http.ResponseWriter) error
	last   func(w http.ResponseWriter) error
}

func (p *scriptedAutoProvider) SupportsSubscriptions() bool { return true }

func (p *scriptedAutoProvider) Proxy(_ context.Context, _ router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	p.mu.Lock()
	idx := p.calls
	p.calls++
	p.bodies = append(p.bodies, append([]byte(nil), prep.Body...))
	var fn func(http.ResponseWriter) error
	if idx < len(p.steps) {
		fn = p.steps[idx]
	} else {
		fn = p.last
	}
	p.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(w)
}

func (p *scriptedAutoProvider) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return providers.ErrNotImplemented
}

func (p *scriptedAutoProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *scriptedAutoProvider) lastBody() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.bodies) == 0 {
		return nil
	}
	return p.bodies[len(p.bodies)-1]
}

func failStep(err error) func(http.ResponseWriter) error {
	return func(http.ResponseWriter) error { return err }
}

func succeedChatSSE(model string) func(http.ResponseWriter) error {
	return func(w http.ResponseWriter) error {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, err := io.WriteString(w, openAIChatSSE(model))
		return err
	}
}

func succeedChatJSON(model string) func(http.ResponseWriter) error {
	return func(w http.ResponseWriter) error {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, err := io.WriteString(w, `{"id":"c1","object":"chat.completion","created":1,"model":"`+model+`","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`)
		return err
	}
}

type autoTransientHarness struct {
	svc  *proxy.Service
	repo *capturingBillingRepo
	ctx  context.Context
}

func newAutoTransientHarness(t *testing.T, r router.Router, clients map[string]providers.Client, keyed map[string]struct{}, formats ingress.Formats) *autoTransientHarness {
	t.Helper()
	const strategy router.Strategy = "test-auto-retry"
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(
		proxy.WithStrategyPorts(
			proxy.NewService(r, dispatch.NewClients(clients), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil),
			hmm.ServingPorts(),
		),
		proxy.Deps{
			DeploymentKeyedProviders: keyed,
			Ingress:                  &formats,
			Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
		},
	).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: r})
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	return &autoTransientHarness{svc: svc, repo: repo, ctx: ctx}
}

func callAutoSurface(ctx context.Context, svc *proxy.Service, surface, model string, stream bool, headers ...http.Header) (*httptest.ResponseRecorder, error) {
	rec := httptest.NewRecorder()
	setHeaders := func(req *http.Request) {
		for _, h := range headers {
			for k, vs := range h {
				for _, v := range vs {
					req.Header.Add(k, v)
				}
			}
		}
	}
	switch surface {
	case "chat":
		body := []byte(`{"model":"` + model + `","stream":` + boolWord(stream) + `,"messages":[{"role":"user","content":"Explain a tree."}]}`)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		setHeaders(req)
		return rec, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
	case "messages":
		body := []byte(`{"model":"` + model + `","max_tokens":64,"stream":` + boolWord(stream) + `,"messages":[{"role":"user","content":"Explain a tree."}]}`)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
		setHeaders(req)
		return rec, svc.ProxyMessages(ctx, body, rec, req)
	case "responses":
		body := []byte(`{"model":"` + model + `","stream":` + boolWord(stream) + `,"input":"Explain a tree."}`)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
		setHeaders(req)
		return rec, svc.ProxyOpenAIResponses(ctx, body, rec, req)
	default:
		panic("unknown surface: " + surface)
	}
}

func boolWord(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func assertAutoSurfaceServed(t *testing.T, surface string, stream bool, rec *httptest.ResponseRecorder, wantModel string) {
	t.Helper()
	assert.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	switch surface {
	case "chat":
		assert.Equal(t, 1, strings.Count(body, `"content":"hi"`))
		assert.Equal(t, 1, strings.Count(body, "data: [DONE]"))
		assert.NotContains(t, body, `"error"`)
	case "messages":
		assert.Equal(t, 1, strings.Count(body, "event: message_start"))
		assert.Equal(t, 1, strings.Count(body, "event: message_stop"))
		assert.Contains(t, body, `"text":"hi"`)
		assert.NotContains(t, body, "event: error")
	case "responses":
		if stream {
			assert.Contains(t, body, "event: response.completed")
			assert.NotContains(t, body, "event: response.failed")
			assert.Contains(t, body, wantModel)
		} else {
			assert.Equal(t, "completed", gjson.Get(body, "status").String())
			assert.Equal(t, wantModel, gjson.Get(body, "model").String())
		}
	}
}

type fixedRosterScorer struct {
	choices []router.Decision
	roster  bool
}

func (f fixedRosterScorer) Route(context.Context, router.Request) (router.Decision, error) {
	d := f.choices[0]
	md := &router.RoutingMetadata{
		CandidateModels:    make([]string, len(f.choices)),
		CandidateProviders: make(map[string]string, len(f.choices)),
		RosterFailover:     f.roster,
	}
	for i, c := range f.choices {
		md.CandidateModels[i] = c.Model
		md.CandidateProviders[c.Model] = c.Provider
	}
	if f.roster {
		md.RescueModels = slices.Clone(md.CandidateModels)
	}
	d.Metadata = md
	return d, nil
}

type autoTransientRecoveryCase struct {
	name    string
	surface string
	stream  bool
	roster  bool
	sole    bool
	errKind string
}

func scriptedAutoRecoveryProviders(choices []router.Decision, err error, tc autoTransientRecoveryCase) (map[string]providers.Client, map[string]struct{}) {
	clients := make(map[string]providers.Client, len(choices))
	keyed := make(map[string]struct{}, len(choices))
	round1Calls := 1
	if tc.sole || tc.roster || tc.surface == "responses" {
		round1Calls = 1 + dispatch.MaxSameBindingRetries
	}
	for i, d := range choices {
		keyed[d.Provider] = struct{}{}
		success := succeedChatJSON(d.Model)
		if tc.stream {
			success = succeedChatSSE(d.Model)
		}
		if i > 0 {
			clients[d.Provider] = &scriptedAutoProvider{last: failStep(err)}
			continue
		}
		steps := make([]func(http.ResponseWriter) error, round1Calls)
		for k := range steps {
			steps[k] = failStep(err)
		}
		clients[d.Provider] = &scriptedAutoProvider{steps: steps, last: success}
	}
	return clients, keyed
}

func runAutoTransientRecoveryCase(t *testing.T, pool []router.Decision, err error, tc autoTransientRecoveryCase) {
	t.Helper()
	choices := pool
	if tc.sole {
		choices = pool[:1]
	}
	clients, keyed := scriptedAutoRecoveryProviders(choices, err, tc)
	var r router.Router = fixedRosterScorer{choices: choices, roster: tc.roster}
	if !tc.roster && !tc.sole {
		r = &backupScorer{choices: choices}
	}
	h := newAutoTransientHarness(t, r, clients, keyed, responsesBroadFormats(true))
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rec, callErr := callAutoSurface(h.ctx, h.svc, tc.surface, router.ModelAutomaticAlias, tc.stream)
		require.NoError(t, callErr)
		assertAutoSurfaceServed(t, tc.surface, tc.stream, rec, choices[0].Model)
		require.GreaterOrEqual(t, time.Since(start), time.Second, "must sleep backoff before Round 2 recovers")
		debits := h.repo.recordedDebits()
		require.Len(t, debits, 1)
		assert.Equal(t, choices[0].Model, debits[0].RouterModel)
	})
}

func TestProxyAutoTransientExhaustionRecoversOnLaterRound(t *testing.T) {
	pool := newBackupScorer(t).choices[:3]
	transientErrs := map[string]error{
		"503":     &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable},
		"429":     &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests},
		"network": &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET},
	}

	for _, tc := range []autoTransientRecoveryCase{
		{name: "chat_stream_503", surface: "chat", stream: true, errKind: "503"},
		{name: "messages_stream_429", surface: "messages", stream: true, errKind: "429"},
		{name: "responses_stream_network", surface: "responses", stream: true, errKind: "network"},
		{name: "responses_nonstream_503", surface: "responses", stream: false, errKind: "503"},
		{name: "chat_roster_failover_503", surface: "chat", stream: true, roster: true, errKind: "503"},
		{name: "responses_sole_route_503", surface: "responses", stream: false, sole: true, errKind: "503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runAutoTransientRecoveryCase(t, pool, transientErrs[tc.errKind], tc)
		})
	}
}

func TestProxyAutoWalkWideTransientWithFinalPermanentRecovers(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	first, last := pool[0], pool[1]
	a := &scriptedAutoProvider{
		steps: []func(http.ResponseWriter) error{
			failStep(&providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}),
		},
		last: succeedChatSSE(first.Model),
	}
	b := &scriptedAutoProvider{
		last: failStep(&providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"permanent 400"}}`)}),
	}
	clients := map[string]providers.Client{first.Provider: a, last.Provider: b}
	keyed := map[string]struct{}{first.Provider: {}, last.Provider: {}}
	h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, ingress.New(0))

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rec, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, true)
		require.NoError(t, err)
		assertAutoSurfaceServed(t, "chat", true, rec, first.Model)
		assert.GreaterOrEqual(t, time.Since(start), time.Second)
		assert.Equal(t, 2, a.callCount())
		assert.Equal(t, 1, b.callCount())
		require.Len(t, h.repo.recordedDebits(), 1)
	})
}

func TestProxyAutoPermanentOnlyReturnsImmediately(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	for _, tc := range []struct {
		name    string
		surface string
		model   string
		forced  bool
		status  int
	}{
		{name: "chat_400", surface: "chat", model: router.ModelAutomaticAlias, status: http.StatusBadRequest},
		{name: "messages_403", surface: "messages", model: router.ModelAutomaticAlias, status: http.StatusForbidden},
		{name: "responses_404", surface: "responses", model: router.ModelAutomaticAlias, status: http.StatusNotFound},
		{name: "explicit_model_503", surface: "chat", model: pool[0].Model, status: http.StatusServiceUnavailable},
		{name: "user_forced_503", surface: "chat", model: router.ModelAutomaticAlias, forced: true, status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			permErr := &providers.UpstreamErrorResponse{
				Status: tc.status,
				Body:   []byte(`{"error":{"message":"private-permanent-detail"}}`),
			}
			a := &scriptedAutoProvider{last: failStep(permErr)}
			b := &scriptedAutoProvider{last: failStep(permErr)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, responsesBroadFormats(true))

			var headers http.Header
			if tc.forced {
				headers = http.Header{requestcontext.ForceModelHeader: {pool[0].Model}}
			}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAutoSurface(h.ctx, h.svc, tc.surface, tc.model, false, headers)
				elapsed := time.Since(start)
				require.Error(t, err)
				assert.Less(t, elapsed, 2*time.Second, "permanent-only and non-Auto turns must not enter the retry window")
				if tc.status < 500 {
					assert.Zero(t, elapsed, "permanent-only exhaustion must return with zero retry sleep")
				}
				assert.Empty(t, h.repo.recordedDebits())
				assert.NotContains(t, rec.Body.String(), "private-permanent-detail")
			})
		})
	}
}

func TestProxyAutoTransientExhaustionStopsAfterBudgetWithUnchangedError(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	for _, surface := range []string{"chat", "messages", "responses"} {
		t.Run(surface, func(t *testing.T) {
			outageErr := &providers.UpstreamErrorResponse{
				Status: http.StatusServiceUnavailable,
				Body:   []byte(`{"error":{"message":"private-upstream-503"}}`),
			}
			a := &scriptedAutoProvider{last: failStep(outageErr)}
			b := &scriptedAutoProvider{last: failStep(outageErr)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, responsesBroadFormats(true))

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAutoSurface(h.ctx, h.svc, surface, router.ModelAutomaticAlias, false)
				elapsed := time.Since(start)

				require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
				assert.GreaterOrEqual(t, elapsed, dispatch.SilentAutoRetryBudget())
				assert.LessOrEqual(t, elapsed, dispatch.SilentAutoRetryBudget()+10*time.Second)
				assert.Greater(t, a.callCount(), 2, "must run multiple rounds across the retry window")
				assert.Contains(t, proxy.TerminalErrorMessage(err), "All models are busy right now")
				if surface == "responses" {
					cls, ok := proxy.ClassifyDispatchError(err)
					require.True(t, ok)
					assert.Equal(t, http.StatusServiceUnavailable, cls.Status)
					assert.Contains(t, cls.Message, "All models are busy right now")
					assert.Empty(t, rec.Body.String())
				} else {
					assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
					assert.Contains(t, rec.Body.String(), "All models are busy right now")
				}
				assert.NotContains(t, rec.Body.String(), "private-upstream-503")
				assert.Empty(t, h.repo.recordedDebits())
			})
		})
	}
}

func TestProxyAutoRetryAfterRespectedAndClampedToBudget(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	t.Run("honours_5s_retry_after", func(t *testing.T) {
		rateErr := &providers.UpstreamErrorResponse{
			Status:  http.StatusTooManyRequests,
			Headers: http.Header{"Retry-After": []string{"5"}},
		}
		a := &scriptedAutoProvider{steps: []func(http.ResponseWriter) error{failStep(rateErr)}, last: succeedChatSSE(pool[0].Model)}
		b := &scriptedAutoProvider{last: failStep(&providers.UpstreamErrorResponse{Status: http.StatusBadRequest})}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, ingress.New(0))

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			rec, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, true)
			require.NoError(t, err)
			assertAutoSurfaceServed(t, "chat", true, rec, pool[0].Model)
			assert.GreaterOrEqual(t, time.Since(start), 5*time.Second)
			assert.Less(t, time.Since(start), 10*time.Second)
		})
	})

	t.Run("clamps_oversized_retry_after", func(t *testing.T) {
		rateErr := &providers.UpstreamErrorResponse{
			Status:  http.StatusTooManyRequests,
			Headers: http.Header{"Retry-After": []string{"120"}},
		}
		a := &scriptedAutoProvider{last: failStep(rateErr)}
		b := &scriptedAutoProvider{last: failStep(rateErr)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, ingress.New(0))
		dispatch.SetAutoRetryBudget(30 * time.Second)
		t.Cleanup(func() { dispatch.SetAutoRetryBudget(dispatch.DefaultKeepaliveAutoRetryBudget) })

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, false)
			elapsed := time.Since(start)
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			assert.GreaterOrEqual(t, elapsed, 30*time.Second)
			assert.Less(t, elapsed, 60*time.Second, "Retry-After 120s must be clamped to the 30s budget")
			assert.Equal(t, 2, a.callCount(), "the boundary attempt is granted once, then the budget ends")
		})
	})
}

func TestProxyAutoRetryStopsOnDisconnectAndAnswerBytes(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	t.Run("client_disconnect_stops_sleep", func(t *testing.T) {
		err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
		a := &scriptedAutoProvider{last: failStep(err503)}
		b := &scriptedAutoProvider{last: failStep(err503)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, ingress.New(0))

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(h.ctx)
			time.AfterFunc(200*time.Millisecond, cancel)
			start := time.Now()
			_, err := callAutoSurface(ctx, h.svc, "chat", router.ModelAutomaticAlias, true)
			require.Error(t, err)
			assert.Less(t, time.Since(start), time.Second)
			assert.Equal(t, 1, a.callCount(), "must not start round 2 after client disconnect")
			assert.Empty(t, h.repo.recordedDebits())
		})
	})

	t.Run("answer_bytes_committed_stops_retries", func(t *testing.T) {
		a := &scriptedAutoProvider{last: func(w http.ResponseWriter) error {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"`+pool[0].Model+`","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}`+"\n\n")
			return io.ErrUnexpectedEOF
		}}
		b := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, ingress.New(0))

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			rec, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, true)
			require.Error(t, err)
			assert.Zero(t, time.Since(start))
			assert.Equal(t, 1, a.callCount())
			assert.Zero(t, b.callCount())
			assert.Contains(t, rec.Body.String(), "partial")
			assert.Empty(t, h.repo.recordedDebits())
		})
	})
}

func TestProxyAutoStreamingKeepalivesDuringRetryWait(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	formats := ingress.New(500 * time.Millisecond)
	formats.PrimeDelay = 200 * time.Millisecond

	for _, tc := range []struct {
		name      string
		surface   string
		pingFrame string
		answerKey string
	}{
		{name: "chat", surface: "chat", pingFrame: ": keepalive", answerKey: `"content":"hi"`},
		{name: "messages", surface: "messages", pingFrame: "event: ping", answerKey: "event: message_start"},
		{name: "responses", surface: "responses", pingFrame: ": keepalive", answerKey: `"delta":"hi"`},
	} {
		t.Run(tc.name+"/recovers_after_keepalives", func(t *testing.T) {
			err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
			a := &scriptedAutoProvider{
				steps: []func(http.ResponseWriter) error{failStep(err503), failStep(err503)},
				last:  succeedChatSSE(pool[0].Model),
			}
			b := &scriptedAutoProvider{last: failStep(err503)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, formats)

			synctest.Test(t, func(t *testing.T) {
				rec, err := callAutoSurface(h.ctx, h.svc, tc.surface, router.ModelAutomaticAlias, true)
				require.NoError(t, err)
				assertAutoSurfaceServed(t, tc.surface, true, rec, pool[0].Model)
				got := rec.Body.String()
				assert.Contains(t, got, tc.pingFrame)
				assert.Less(t, strings.Index(got, tc.pingFrame), strings.Index(got, tc.answerKey),
					"keepalives emitted during AutoRetry sleep must precede answer bytes")
				require.Len(t, h.repo.recordedDebits(), 1)
			})
		})

		t.Run(tc.name+"/exhausts_cleanly_after_primed_keepalives", func(t *testing.T) {
			err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
			a := &scriptedAutoProvider{last: failStep(err503)}
			b := &scriptedAutoProvider{last: failStep(err503)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, formats)

			synctest.Test(t, func(t *testing.T) {
				rec, err := callAutoSurface(h.ctx, h.svc, tc.surface, router.ModelAutomaticAlias, true)
				require.Error(t, err)
				got := rec.Body.String()
				assert.Equal(t, http.StatusOK, rec.Code)
				assert.Contains(t, got, tc.pingFrame)
				assert.Contains(t, got, "All models are busy right now")
				assert.Empty(t, h.repo.recordedDebits())
			})
		})
	}
}

// A silent turn keeps the short retry budget; only a stream whose keepalive
// writer holds the connection open gets the longer configured budget.
func TestProxyAutoRetryBudgetScopedToKeepaliveStreams(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	outageErr := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	formats := ingress.New(500 * time.Millisecond)
	formats.PrimeDelay = 200 * time.Millisecond
	if dispatch.AutoRetryBudget() <= dispatch.SilentAutoRetryBudget() {
		t.Fatal("fixture needs a stream budget longer than the silent budget")
	}

	t.Run("silent_nonstream_keeps_short_budget", func(t *testing.T) {
		a := &scriptedAutoProvider{last: failStep(outageErr)}
		b := &scriptedAutoProvider{last: failStep(outageErr)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, formats)

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, false)
			elapsed := time.Since(start)
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			assert.GreaterOrEqual(t, elapsed, dispatch.SilentAutoRetryBudget())
			assert.Less(t, elapsed, dispatch.AutoRetryBudget(), "a silent non-streaming turn must not be held for the stream budget")
		})
	})

	t.Run("stream_without_keepalive_keeps_short_budget", func(t *testing.T) {
		a := &scriptedAutoProvider{last: failStep(outageErr)}
		b := &scriptedAutoProvider{last: failStep(outageErr)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, ingress.New(0))

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, true)
			elapsed := time.Since(start)
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			assert.GreaterOrEqual(t, elapsed, dispatch.SilentAutoRetryBudget())
			assert.Less(t, elapsed, dispatch.AutoRetryBudget(), "a stream with keepalives disabled is silent and keeps the short budget")
		})
	})

	for _, tc := range []struct{ surface, pingFrame string }{
		{"chat", ": keepalive"}, {"messages", "event: ping"}, {"responses", ": keepalive"},
	} {
		t.Run(tc.surface+"_keepalive_stream_gets_long_budget", func(t *testing.T) {
			a := &scriptedAutoProvider{last: failStep(outageErr)}
			b := &scriptedAutoProvider{last: failStep(outageErr)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, formats)

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAutoSurface(h.ctx, h.svc, tc.surface, router.ModelAutomaticAlias, true)
				elapsed := time.Since(start)
				require.Error(t, err)
				assert.GreaterOrEqual(t, elapsed, dispatch.AutoRetryBudget(), "a keepalive-held stream gets the configured budget")
				assert.Contains(t, rec.Body.String(), tc.pingFrame)
				assert.Empty(t, h.repo.recordedDebits())
			})
		})
	}
}

// Without a routing marker a multi-binding Responses turn emits no prelude, so
// nothing reaches the caller before the answer. The stream must still be primed
// so the caller sees keepalives while the retry window holds the turn open.
func TestProxyAutoResponsesMarkerlessMultibindingPrimesKeepaliveBeforeAnswer(t *testing.T) {
	decision := router.Decision{Model: "deepseek/deepseek-v4-pro", Provider: providers.ProviderFireworks}
	err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	formats := ingress.New(500 * time.Millisecond)
	formats.PrimeDelay = 200 * time.Millisecond
	a := &scriptedAutoProvider{steps: []func(http.ResponseWriter) error{failStep(err503)}, last: succeedChatSSE(decision.Model)}
	b := &scriptedAutoProvider{last: failStep(err503)}
	clients := map[string]providers.Client{decision.Provider: a, providers.ProviderOpenRouter: b}
	keyed := map[string]struct{}{decision.Provider: {}, providers.ProviderOpenRouter: {}}
	h := newAutoTransientHarness(t, fixedRosterScorer{choices: []router.Decision{decision}}, clients, keyed, formats)
	off := http.Header{"X-Weave-Routing-Marker": {"off"}}

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rec, err := callAutoSurface(h.ctx, h.svc, "responses", router.ModelAutomaticAlias, true, off)
		require.NoError(t, err)
		assertAutoSurfaceServed(t, "responses", true, rec, decision.Model)
		got := rec.Body.String()
		assert.GreaterOrEqual(t, time.Since(start), time.Second, "must sleep backoff before Round 2 recovers")
		assert.Contains(t, got, ": keepalive", "the suppressed prelude must not suppress keepalives")
		assert.Less(t, strings.Index(got, ": keepalive"), strings.Index(got, `"delta":"hi"`),
			"keepalives emitted during AutoRetry sleep must precede answer bytes")
		assert.Equal(t, b.callCount()+1, a.callCount(), "both bindings fail once before the retried primary serves")
		require.Len(t, h.repo.recordedDebits(), 1)
	})
}

func slowFailStep(delay time.Duration, err error) func(http.ResponseWriter) error {
	return func(http.ResponseWriter) error {
		time.Sleep(delay)
		return err
	}
}

func assertOnlySSEFrames(t *testing.T, body string) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if line == "" || strings.HasPrefix(line, "event: ") || strings.HasPrefix(line, "data: ") || strings.HasPrefix(line, ": ") {
			continue
		}
		t.Fatalf("raw non-SSE line after the stream started: %q", line)
	}
}

// A keepalive writer only pings after a first write reaches it, so with priming
// disabled and no emitted prelude the caller sees nothing until the answer.
func TestProxyAutoRetryBudgetNeedsGuaranteedOrActivePings(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	outageErr := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	unprimed := ingress.New(500 * time.Millisecond)
	if unprimed.PrimeDelay != 0 {
		t.Fatal("fixture needs priming disabled")
	}

	assertSilentShortBudget := func(t *testing.T, elapsed time.Duration, body string) {
		t.Helper()
		assert.GreaterOrEqual(t, elapsed, dispatch.SilentAutoRetryBudget())
		assert.Less(t, elapsed, dispatch.AutoRetryBudget(), "a turn that cannot ping must not be held for the stream budget")
		assert.NotContains(t, body, ": keepalive")
		assert.NotContains(t, body, "event: ping")
	}

	t.Run("chat_priming_disabled_is_silent", func(t *testing.T) {
		a := &scriptedAutoProvider{last: failStep(outageErr)}
		b := &scriptedAutoProvider{last: failStep(outageErr)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, unprimed)

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			rec, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, true)
			require.Error(t, err)
			assertSilentShortBudget(t, time.Since(start), rec.Body.String())
		})
	})

	t.Run("messages_priming_disabled_is_silent", func(t *testing.T) {
		a := &scriptedAutoProvider{last: failStep(outageErr)}
		b := &scriptedAutoProvider{last: failStep(outageErr)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, unprimed)

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			rec, err := callAutoSurface(h.ctx, h.svc, "messages", router.ModelAutomaticAlias, true)
			require.Error(t, err)
			assertSilentShortBudget(t, time.Since(start), rec.Body.String())
		})
	})

	t.Run("responses_markerless_multibinding_priming_disabled_is_silent", func(t *testing.T) {
		decision := router.Decision{Model: "deepseek/deepseek-v4-pro", Provider: providers.ProviderFireworks}
		a := &scriptedAutoProvider{last: failStep(outageErr)}
		b := &scriptedAutoProvider{last: failStep(outageErr)}
		clients := map[string]providers.Client{decision.Provider: a, providers.ProviderOpenRouter: b}
		keyed := map[string]struct{}{decision.Provider: {}, providers.ProviderOpenRouter: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: []router.Decision{decision}}, clients, keyed, unprimed)
		off := http.Header{"X-Weave-Routing-Marker": {"off"}}

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			rec, err := callAutoSurface(h.ctx, h.svc, "responses", router.ModelAutomaticAlias, true, off)
			require.Error(t, err)
			assertSilentShortBudget(t, time.Since(start), rec.Body.String())
		})
	})

	t.Run("responses_prelude_keeps_pings_active", func(t *testing.T) {
		sole := pool[:1]
		a := &scriptedAutoProvider{last: failStep(outageErr)}
		clients := map[string]providers.Client{sole[0].Provider: a}
		keyed := map[string]struct{}{sole[0].Provider: {}}
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: sole}, clients, keyed, unprimed)

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			rec, err := callAutoSurface(h.ctx, h.svc, "responses", router.ModelAutomaticAlias, true)
			require.Error(t, err)
			elapsed := time.Since(start)
			assert.GreaterOrEqual(t, elapsed, dispatch.AutoRetryBudget(), "the emitted prelude armed the keepalive, so the stream is held")
			assert.Contains(t, rec.Body.String(), ": keepalive")
		})
	})
}

// A primed Responses stream already sent HTTP 200 and SSE keepalives, so an
// exhausted retry window must end with created + failed instead of a silent
// EOF, and must never append a raw JSON error to the stream.
func TestProxyAutoResponsesPrimedExhaustionFinalizesCreatedFailedOnce(t *testing.T) {
	err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	const upstreamDelay = 300 * time.Millisecond
	off := http.Header{"X-Weave-Routing-Marker": {"off"}}

	newFormats := func(primed bool) ingress.Formats {
		formats := ingress.New(500 * time.Millisecond)
		if primed {
			formats.PrimeDelay = 200 * time.Millisecond
		}
		return formats
	}

	t.Run("markerless_multibinding_translated", func(t *testing.T) {
		decision := router.Decision{Model: "deepseek/deepseek-v4-pro", Provider: providers.ProviderFireworks}
		for _, primed := range []bool{true, false} {
			t.Run(map[bool]string{true: "primed", false: "unprimed"}[primed], func(t *testing.T) {
				a := &scriptedAutoProvider{last: slowFailStep(upstreamDelay, err503)}
				b := &scriptedAutoProvider{last: slowFailStep(upstreamDelay, err503)}
				clients := map[string]providers.Client{decision.Provider: a, providers.ProviderOpenRouter: b}
				keyed := map[string]struct{}{decision.Provider: {}, providers.ProviderOpenRouter: {}}
				h := newAutoTransientHarness(t, fixedRosterScorer{choices: []router.Decision{decision}}, clients, keyed, newFormats(primed))

				synctest.Test(t, func(t *testing.T) {
					rec, err := callAutoSurface(h.ctx, h.svc, "responses", router.ModelAutomaticAlias, true, off)
					require.Error(t, err)
					assert.Empty(t, h.repo.recordedDebits())
					body := rec.Body.String()
					if !primed {
						assert.Empty(t, body, "an unprimed request keeps its JSON error path")
						cls, ok := proxy.ClassifyDispatchError(err)
						require.True(t, ok)
						assert.Equal(t, http.StatusServiceUnavailable, cls.Status)
						return
					}
					assert.Equal(t, http.StatusOK, rec.Code)
					assert.Contains(t, body, ": keepalive")
					assert.Equal(t, 1, strings.Count(body, "event: response.created"))
					assert.Equal(t, 1, strings.Count(body, "event: response.failed"))
					assert.Less(t, strings.Index(body, "event: response.created"), strings.Index(body, "event: response.failed"))
					assert.Contains(t, body, "All models are busy right now")
					assertOnlySSEFrames(t, body)
				})
			})
		}
	})

	t.Run("native_passthrough", func(t *testing.T) {
		decision := router.Decision{Model: "gpt-5.6-luna", Provider: providers.ProviderOpenAI}
		body := []byte(`{"model":"auto","stream":true,"input":"Explain a tree.","tools":[{"type":"image_generation"}]}`)
		for _, primed := range []bool{true, false} {
			t.Run(map[bool]string{true: "primed", false: "unprimed"}[primed], func(t *testing.T) {
				a := &scriptedAutoProvider{last: slowFailStep(upstreamDelay, err503)}
				clients := map[string]providers.Client{decision.Provider: a}
				keyed := map[string]struct{}{decision.Provider: {}}
				h := newAutoTransientHarness(t, fixedRosterScorer{choices: []router.Decision{decision}}, clients, keyed, newFormats(primed))
				ctx := requestcontext.WithClientIdentity(h.ctx, requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppCodex})

				synctest.Test(t, func(t *testing.T) {
					rec := httptest.NewRecorder()
					req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
					req.Header.Set("X-Weave-Routing-Marker", "off")
					err := h.svc.ProxyOpenAIResponses(ctx, body, rec, req)
					require.Error(t, err)
					assert.Empty(t, h.repo.recordedDebits())
					require.NotEmpty(t, a.lastBody())
					assert.Contains(t, string(a.lastBody()), `"image_generation"`, "the upstream request must stay native, not a chat translation")
					got := rec.Body.String()
					if !primed {
						assert.Empty(t, got, "an unprimed request keeps its JSON error path")
						cls, ok := proxy.ClassifyDispatchError(err)
						require.True(t, ok)
						assert.Equal(t, http.StatusServiceUnavailable, cls.Status)
						return
					}
					assert.Equal(t, http.StatusOK, rec.Code)
					assert.Contains(t, got, ": keepalive")
					assert.Equal(t, 1, strings.Count(got, "event: response.created"))
					assert.Equal(t, 1, strings.Count(got, "event: response.failed"))
					assert.Less(t, strings.Index(got, "event: response.created"), strings.Index(got, "event: response.failed"))
					assert.Contains(t, got, "All models are busy right now")
					assertOnlySSEFrames(t, got)
				})
			})
		}
	})
}

func TestProxyMakeProxyServiceNoRetrySleepDoesNotSpin(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}

	t.Run("default_makeProxyService", func(t *testing.T) {
		a := &scriptedAutoProvider{last: failStep(err503)}
		b := &scriptedAutoProvider{last: failStep(err503)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		svc := makeProxyService(router.Decision{}, clients).
			WithDeploymentKeyedProviders(map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}).
			WithPolicyStrategy(policy.StrategySpec{Strategy: "test-auto", Router: fixedRosterScorer{choices: pool}})
		ctx := router.WithStrategy(authedCtx(uuid.NewString()), "test-auto")

		done := make(chan error, 1)
		go func() {
			_, err := callAutoSurface(ctx, svc, "chat", router.ModelAutomaticAlias, false)
			done <- err
		}()
		select {
		case err := <-done:
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
		case <-time.After(2 * time.Second):
			t.Fatal("makeProxyService with noRetrySleep spun instead of aborting non-advancing sleep")
		}
		assert.Equal(t, 1, a.callCount())
		assert.LessOrEqual(t, b.callCount(), 1+dispatch.MaxSameBindingRetries)
	})

	t.Run("frozen_clock_and_noRetrySleep", func(t *testing.T) {
		a := &scriptedAutoProvider{last: failStep(err503)}
		b := &scriptedAutoProvider{last: failStep(err503)}
		clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
		frozen := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
		h := newAutoTransientHarness(t, fixedRosterScorer{choices: pool}, clients, map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}, ingress.New(0))
		proxy.WithDeps(h.svc, proxy.Deps{
			DeploymentKeyedProviders: map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}},
			Telemetry:                proxy.TelemetryDeps{Clock: func() time.Time { return frozen }, Billing: billing.NewService(h.repo)},
		}).WithRetrySleep(func(context.Context, time.Duration) error { return nil })

		done := make(chan error, 1)
		go func() {
			_, err := callAutoSurface(h.ctx, h.svc, "chat", router.ModelAutomaticAlias, false)
			done <- err
		}()
		select {
		case err := <-done:
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
		case <-time.After(2 * time.Second):
			t.Fatal("frozen clock with no-op sleep spun")
		}
		assert.Equal(t, 1, a.callCount())
		assert.LessOrEqual(t, b.callCount(), 1+dispatch.MaxSameBindingRetries)
	})
}
