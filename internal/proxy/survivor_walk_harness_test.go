package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

// survivorWalkRoutes is the pool size the issue #230 acceptance names: 20
// failing routes plus 3 working ones.
const (
	survivorWalkRoutes   = 23
	survivorWalkFailing  = 20
	survivorWalkStrategy = router.Strategy("issue-230-survivor-walk")
)

// survivorWalkPool is the smallest in-memory upstream pool for the survivor
// walk: every dispatch is recorded (provider, model, prepared body) in call
// order and answered from a per-model failure script. A model with no scripted
// failure streams a complete OpenAI chat reply, so it is a survivor. The script
// is replaced between turns, which is how the winning set changes without
// rebuilding the service.
type survivorWalkPool struct {
	mu       sync.Mutex
	failures map[string]error
	attempts []survivorWalkAttempt
	clock    *survivorWalkClock
}

// survivorWalkClock is a deterministic clock for the healthy-pool comparison:
// every upstream attempt advances it by one fixed step, so time to first useful
// output and total turn time are exact multiples of the attempts a turn made,
// never wall-clock thresholds.
type survivorWalkClock struct {
	mu   sync.Mutex
	now  time.Time
	step time.Duration
}

func newSurvivorWalkClock(base time.Time, step time.Duration) *survivorWalkClock {
	return &survivorWalkClock{now: base, step: step}
}

func (c *survivorWalkClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *survivorWalkClock) Advance() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(c.step)
}

type survivorWalkAttempt struct {
	provider string
	model    string
	body     []byte
}

func (p *survivorWalkPool) setFailures(failures map[string]error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures = failures
}

// attemptsSince returns the attempts recorded after the first n, so each turn
// is asserted on its own walk.
func (p *survivorWalkPool) attemptsSince(n int) []survivorWalkAttempt {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]survivorWalkAttempt(nil), p.attempts[n:]...)
}

func (p *survivorWalkPool) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.attempts)
}

func (*survivorWalkPool) SupportsSubscriptions() bool { return true }

func (p *survivorWalkPool) Proxy(_ context.Context, d router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	p.mu.Lock()
	p.attempts = append(p.attempts, survivorWalkAttempt{
		provider: d.Provider,
		model:    d.Model,
		body:     append([]byte(nil), prep.Body...),
	})
	failure := p.failures[d.Model]
	p.mu.Unlock()
	if p.clock != nil {
		p.clock.Advance()
	}
	if failure != nil {
		return failure
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, err := io.WriteString(w, openAIChatSSE(d.Model))
	return err
}

func (*survivorWalkPool) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

// survivorWalkWriter records the wire body and the time the first non-empty
// byte reached the client, so time-to-first-useful-output is measurable.
type survivorWalkWriter struct {
	header      http.Header
	mu          sync.Mutex
	body        bytes.Buffer
	firstOutput time.Time
	clock       *survivorWalkClock
}

func newSurvivorWalkWriter() *survivorWalkWriter {
	return newSurvivorWalkWriterWithClock(nil)
}

func newSurvivorWalkWriterWithClock(clock *survivorWalkClock) *survivorWalkWriter {
	return &survivorWalkWriter{header: make(http.Header), clock: clock}
}

func (w *survivorWalkWriter) Header() http.Header { return w.header }

func (w *survivorWalkWriter) WriteHeader(int) {}

func (w *survivorWalkWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) > 0 && w.firstOutput.IsZero() {
		w.firstOutput = time.Now()
		if w.clock != nil {
			w.firstOutput = w.clock.Now()
		}
	}
	return w.body.Write(p)
}

func (*survivorWalkWriter) Flush() {}

func (w *survivorWalkWriter) BodyString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

func (w *survivorWalkWriter) FirstOutput() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.firstOutput
}

// survivorWalkFailureKinds are the five refusal kinds the walk must survive in
// one turn: exhausted credits, throttling, an unreachable endpoint, a short
// context window and an empty reply.
func survivorWalkFailureKinds() []error {
	return []error{
		&providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired, Body: []byte(`{"error":"credits exhausted"}`)},
		&providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests, Body: []byte(`{"error":"rate limited"}`)},
		&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
		&providers.UpstreamErrorResponse{
			Status: http.StatusBadRequest,
			Body:   []byte(`{"error":{"message":"prompt is too long: 210000 tokens > 128000 maximum","type":"invalid_request_error","code":"context_length_exceeded"}}`),
		},
		&providers.UpstreamErrorResponse{Status: http.StatusBadGateway, Cause: providers.ErrUpstreamEmptyCompletion},
	}
}

// survivorWalkFailures scripts every route except the named survivors. The
// kind is chosen by route index so a turn always mixes all five kinds.
func survivorWalkFailures(models []string, survivors ...int) map[string]error {
	healthy := make(map[int]bool, len(survivors))
	for _, i := range survivors {
		healthy[i] = true
	}
	kinds := survivorWalkFailureKinds()
	failures := make(map[string]error, len(models))
	for i, model := range models {
		if !healthy[i] {
			failures[model] = kinds[i%len(kinds)]
		}
	}
	return failures
}

// survivorWalkTurn is one turn's observable outcome: the wire writer, the
// dispatch attempts of that turn alone, and the wall-clock window it ran in.
type survivorWalkTurn struct {
	writer   *survivorWalkWriter
	err      error
	attempts []survivorWalkAttempt
	start    time.Time
	end      time.Time
}

func (turn survivorWalkTurn) counts() map[string]int {
	counts := map[string]int{}
	for _, a := range turn.attempts {
		counts[a.model]++
	}
	return counts
}

func (turn survivorWalkTurn) servedModel() string {
	return turn.attempts[len(turn.attempts)-1].model
}

// survivorWalkHarness owns one service instance for every turn of the walk. The
// winning set changes only by rewriting the upstream script, never by
// rebuilding the service, and one installation plus one identical request body
// keep the session the same across turns.
type survivorWalkHarness struct {
	models       []string
	providersFor []string
	pool         *survivorWalkPool
	repo         *capturingBillingRepo
	svc          *proxy.Service
	prompt       string
	body         []byte
	installation string
	clock        *survivorWalkClock
}

// survivorWalkFixture parameterises the generated pool: how many routes to
// create, the generated model ID for each route index and the provider each
// route is keyed to. The renamed and swapped-winner acceptance supplies its own
// fixture to prove nothing depends on the default names or positions.
type survivorWalkFixture struct {
	routes      int
	modelID     func(i int) string
	providerFor func(i int) string
	clock       *survivorWalkClock
}

// defaultSurvivorWalkFixture keeps the primary provider unique to the primary
// route so the walk keeps the candidate order exactly.
func defaultSurvivorWalkFixture() survivorWalkFixture {
	spread := []string{providers.ProviderOpenRouter, providers.ProviderDeepInfra, providers.ProviderTogether}
	return survivorWalkFixture{
		routes:  survivorWalkRoutes,
		modelID: func(i int) string { return fmt.Sprintf("gen230/route-%02d", i) },
		providerFor: func(i int) string {
			if i == 0 {
				return providers.ProviderFireworks
			}
			return spread[i%len(spread)]
		},
	}
}

func newSurvivorWalkHarness(t *testing.T) *survivorWalkHarness {
	t.Helper()
	return newSurvivorWalkHarnessWith(t, defaultSurvivorWalkFixture())
}

func newSurvivorWalkHarnessWith(t *testing.T, fixture survivorWalkFixture) *survivorWalkHarness {
	t.Helper()
	h := &survivorWalkHarness{
		models:       make([]string, fixture.routes),
		providersFor: make([]string, fixture.routes),
		pool:         &survivorWalkPool{clock: fixture.clock},
		repo:         &capturingBillingRepo{},
		installation: uuid.NewString(),
		clock:        fixture.clock,
	}
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	candidateProviders := make(map[string]string, fixture.routes)
	for i := range h.models {
		// Generated IDs, not catalog model names: unknown to the catalog, hence
		// zero-price routes.
		h.models[i] = fixture.modelID(i)
		h.providersFor[i] = fixture.providerFor(i)
		_, known := catalog.ByID(h.models[i])
		require.False(t, known, "generated route %q must be a zero-price, catalog-unknown ID", h.models[i])
		clients[h.providersFor[i]] = h.pool
		keyed[h.providersFor[i]] = struct{}{}
		candidateProviders[h.models[i]] = h.providersFor[i]
	}
	decision := router.Decision{
		Provider: h.providersFor[0],
		Model:    h.models[0],
		Reason:   "auto",
		Metadata: &router.RoutingMetadata{CandidateModels: h.models, CandidateProviders: candidateProviders},
	}
	h.svc = proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(h.repo)},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: survivorWalkStrategy, Router: &fakeRouter{decision: decision}})

	h.prompt = strings.Repeat("issue-230 original input, keep every byte on every attempt. ", 512) + uuid.NewString()
	h.body = []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"` + h.prompt + `"}]}`)
	return h
}

// setSurvivors rewrites the upstream script so exactly the named route indices
// answer and every other route refuses with a mixed kind.
func (h *survivorWalkHarness) setSurvivors(survivors ...int) {
	h.pool.setFailures(survivorWalkFailures(h.models, survivors...))
}

func (h *survivorWalkHarness) runTurn() survivorWalkTurn {
	before := h.pool.count()
	ctx := router.WithStrategy(authedCtx(h.installation), survivorWalkStrategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	writer := newSurvivorWalkWriterWithClock(h.clock)
	start := h.now()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	err := h.svc.ProxyOpenAIChatCompletion(ctx, h.body, writer, req)
	return survivorWalkTurn{writer: writer, err: err, attempts: h.pool.attemptsSince(before), start: start, end: h.now()}
}

func (h *survivorWalkHarness) now() time.Time {
	if h.clock != nil {
		return h.clock.Now()
	}
	return time.Now()
}

// assertOriginalInputEverywhere proves every full-size attempt carried the
// complete original input untouched, whoever served it.
func (h *survivorWalkHarness) assertOriginalInputEverywhere(t *testing.T, attempts []survivorWalkAttempt) {
	t.Helper()
	assertSurvivorWalkOriginalInput(t, h.prompt, attempts)
}

func assertSurvivorWalkOriginalInput(t *testing.T, prompt string, attempts []survivorWalkAttempt) {
	t.Helper()
	require.NotEmpty(t, attempts, "a turn must dispatch at least one attempt")
	for _, a := range attempts {
		var sent struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(a.body, &sent), "attempt on %s must send a JSON body", a.model)
		require.Len(t, sent.Messages, 1)
		require.Equal(t, prompt, sent.Messages[0].Content,
			"attempt on %s must carry the full original input unchanged", a.model)
	}
}

// assertServed pins a served turn: exactly one complete answer, no leaked
// error, the walk stopped at the survivor, and exactly one settlement naming
// the route that actually served it.
func (h *survivorWalkHarness) assertServed(t *testing.T, turn survivorWalkTurn, served int, wantDebits int) {
	t.Helper()
	writer := turn.writer
	require.NoError(t, turn.err, "the turn must serve")
	require.Equal(t, 1, strings.Count(writer.BodyString(), `"content":"hi"`), "exactly one completed response")
	require.Equal(t, 1, strings.Count(writer.BodyString(), "data: [DONE]"))
	require.NotContains(t, writer.BodyString(), "error", "no leaked upstream error")
	h.assertOriginalInputEverywhere(t, turn.attempts)

	require.Equal(t, 1, turn.counts()[h.models[served]], "the surviving route serves and is tried once")
	require.Equal(t, h.models[served], turn.servedModel(), "the walk stops at the survivor")
	require.Equal(t, h.providersFor[served], writer.Header().Get(requestcontext.HeaderRouterProvider))
	// Every route asked before the survivor was a scripted failure, so the walk
	// skipped failed attempts instead of stopping on them.
	for _, a := range turn.attempts[:len(turn.attempts)-1] {
		require.NotEqual(t, h.models[served], a.model, "the survivor is not retried after it served")
	}
	h.logFirstOutput(t, turn, served)

	debits := h.repo.recordedDebits()
	require.Len(t, debits, wantDebits, "one settlement per served turn")
	require.Equal(t, h.models[served], debits[wantDebits-1].RouterModel, "the settlement names the route that served")
	require.Zero(t, debits[wantDebits-1].NotionalCostMicros, "a zero-price route settles at zero")
	require.Zero(t, debits[wantDebits-1].DeltaUsdMicros)
}

func (h *survivorWalkHarness) logFirstOutput(t *testing.T, turn survivorWalkTurn, served int) {
	t.Helper()
	firstOutput := turn.writer.FirstOutput()
	require.False(t, firstOutput.IsZero(), "time to first useful output must be recorded")
	require.False(t, firstOutput.Before(turn.start), "first output cannot precede the request")
	require.False(t, firstOutput.After(turn.end), "first output cannot follow the finished turn")
	t.Logf("served=%s attempts=%d ttfb=%s total=%s",
		h.models[served], len(turn.attempts), firstOutput.Sub(turn.start), turn.end.Sub(turn.start))
}

// assertMixedFailureRetryBudget pins the per-route attempt budget of the
// 20-failure turn: transient refusals retry in place up to
// MaxSameBindingRetries, a rejected billing or request shape does not.
func (h *survivorWalkHarness) assertMixedFailureRetryBudget(t *testing.T, turn survivorWalkTurn) {
	t.Helper()
	counts := turn.counts()
	for i := 0; i < survivorWalkFailing; i++ {
		want := 1 + dispatch.MaxSameBindingRetries
		if kind := i % len(survivorWalkFailureKinds()); kind == 0 || kind == 3 {
			want = 1
		}
		require.Equal(t, want, counts[h.models[i]], "attempts on failing route %s", h.models[i])
	}
	require.Equal(t, h.models[0], turn.attempts[0].model, "the walk starts at the primary")
}

// assertAllDown pins the total-failure control: no answer bytes, every callable
// route tried, the walk bounded, and no settlement recorded.
func (h *survivorWalkHarness) assertAllDown(t *testing.T, turn survivorWalkTurn, wantDebits int) {
	t.Helper()
	require.Error(t, turn.err, "total failure must not be reported as a served turn")
	require.NotContains(t, turn.writer.BodyString(), `"content":"hi"`, "no answer bytes on total failure")
	require.NotContains(t, turn.writer.BodyString(), "data: [DONE]")
	h.assertOriginalInputEverywhere(t, turn.attempts)
	counts := turn.counts()
	for _, model := range h.models {
		require.GreaterOrEqual(t, counts[model], 1, "every route must be tried on total failure, %s was not", model)
		require.LessOrEqual(t, counts[model], 1+dispatch.MaxSameBindingRetries, "the all-down walk stays bounded on %s", model)
	}
	require.LessOrEqual(t, len(turn.attempts), survivorWalkRoutes*(1+dispatch.MaxSameBindingRetries), "the all-down control is bounded")
	require.Len(t, h.repo.recordedDebits(), wantDebits, "a total failure records no settlement")
}
