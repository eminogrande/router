package proxy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/sessionpin"
)

// Saturation and recovery acceptance for the capacity signal (#572 slice 1)
// and for finishing a turn across a changing set of survivors (#230).
//
// The harness drives the real proxy.Service, the real rescue walk, the real
// auto-retry window and the real openaicompat client against an owned loopback
// fixture. Upstream capacity is a fixture admission ceiling; the router clock
// and the router's retry sleep are a test-controlled virtual clock, so every
// wait is released by an explicit Advance and no wall-clock timing decides an
// outcome. Client-side durable waiting across a restart is #572 slice 2 and is
// deliberately neither exercised nor claimed here.

const saturationAutoStrategy router.Strategy = "saturation-auto"

// saturationClock is the router's clock and retry sleep. Sleep parks until the
// test advances virtual time past the caller's due time or the caller's context
// ends, so retry rounds are released explicitly and a cancelled turn wakes at once.
type saturationClock struct {
	mu      sync.Mutex
	now     time.Time
	waiting map[*saturationWaiter]struct{}
}

type saturationWaiter struct {
	due  time.Time
	wake chan struct{}
}

func newSaturationClock() *saturationClock {
	return &saturationClock{now: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC), waiting: map[*saturationWaiter]struct{}{}}
}

func (c *saturationClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *saturationClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	c.mu.Lock()
	w := &saturationWaiter{due: c.now.Add(d), wake: make(chan struct{})}
	c.waiting[w] = struct{}{}
	c.mu.Unlock()
	c.wakeDue()
	select {
	case <-w.wake:
		return ctx.Err()
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.waiting, w)
		c.mu.Unlock()
		return ctx.Err()
	}
}

func (c *saturationClock) wakeDue() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for w := range c.waiting {
		if !w.due.After(c.now) {
			delete(c.waiting, w)
			close(w.wake)
		}
	}
}

func (c *saturationClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	c.wakeDue()
}

func (c *saturationClock) waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiting)
}

type saturationRouteMode int

const (
	saturationHealthy saturationRouteMode = iota
	saturationCongested
	saturationCutAfterCommit
	saturationPartialThenHold
	saturationResetBeforeBytes
	saturationPermanent
)

type saturationSnapshot struct {
	inflight, maxInflight, admitted, refused, committed int
	attempts                                            int
	byMarker, byRoute, admittedByMarker                 map[string]int
	routesByMarker                                      map[string]map[string]int
}

// saturationFixture is the owned loopback upstream. It admits at most ceiling
// concurrent requests on the congested pool, refuses the rest with a status the
// upstream answered with, and can cut, reset or stall a route on demand.
type saturationFixture struct {
	server *httptest.Server

	mu        sync.Mutex
	ceiling   int
	gate      chan struct{}
	modes     map[string]saturationRouteMode
	unlimited map[string]bool
	inflight  int

	maxInflight       int
	admitted          int
	refused           int
	committed         int
	attempts          int
	byMarker          map[string]int
	byRoute           map[string]int
	admittedByMarker  map[string]int
	committedByMarker map[string]int
	routesByMarker    map[string]map[string]int
}

func newSaturationFixture(t *testing.T) *saturationFixture {
	t.Helper()
	f := &saturationFixture{
		ceiling:           1 << 20,
		modes:             map[string]saturationRouteMode{},
		unlimited:         map[string]bool{},
		byMarker:          map[string]int{},
		byRoute:           map[string]int{},
		admittedByMarker:  map[string]int{},
		committedByMarker: map[string]int{},
		routesByMarker:    map[string]map[string]int{},
	}
	f.server = httptest.NewServer(f)
	require.True(t, strings.HasPrefix(f.server.URL, "http://127.0.0.1:"), "the fixture must stay on loopback: %s", f.server.URL)
	t.Cleanup(f.server.Close)
	return f
}

func (f *saturationFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	route := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/p/"), "/", 2)[0]
	marker := saturationMarker(body)
	model := gjson.GetBytes(body, "model").String()
	stream := gjson.GetBytes(body, "stream").Bool()

	f.mu.Lock()
	f.attempts++
	f.byMarker[marker]++
	f.byRoute[route]++
	if f.routesByMarker[marker] == nil {
		f.routesByMarker[marker] = map[string]int{}
	}
	f.routesByMarker[marker][route]++
	mode := f.modes[route]
	limited := !f.unlimited[route]
	overCeiling := limited && f.inflight >= f.ceiling
	gate := f.gate
	switch {
	case mode == saturationCongested || (mode == saturationHealthy && overCeiling):
		f.refused++
		f.mu.Unlock()
		writeSaturationRefusal(w, http.StatusTooManyRequests, `{"error":{"message":"synthetic fixture refusal"}}`)
		return
	case mode == saturationPermanent:
		f.refused++
		f.mu.Unlock()
		writeSaturationRefusal(w, http.StatusBadRequest, `{"error":{"message":"synthetic fixture permanent refusal"}}`)
		return
	case mode == saturationResetBeforeBytes:
		f.committed++
		f.mu.Unlock()
		hijackSaturationClose(w)
		return
	case mode == saturationCutAfterCommit || mode == saturationPartialThenHold:
		f.committed++
		f.committedByMarker[marker]++
		f.mu.Unlock()
		writeSaturationPartial(w, model, marker)
		if mode == saturationCutAfterCommit {
			hijackSaturationClose(w)
			return
		}
		<-r.Context().Done()
		return
	}
	f.inflight++
	f.admitted++
	f.admittedByMarker[marker]++
	if f.inflight > f.maxInflight {
		f.maxInflight = f.inflight
	}
	f.mu.Unlock()

	if gate != nil && limited {
		select {
		case <-gate:
		case <-r.Context().Done():
			f.release()
			return
		}
	}
	writeSaturationSuccess(w, model, marker, stream)
	f.release()
}

func (f *saturationFixture) release() {
	f.mu.Lock()
	f.inflight--
	f.mu.Unlock()
}

func (f *saturationFixture) snapshot() saturationSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return saturationSnapshot{
		inflight: f.inflight, maxInflight: f.maxInflight, admitted: f.admitted,
		refused: f.refused, committed: f.committed, attempts: f.attempts,
		byMarker:         copySaturationCounts(f.byMarker),
		byRoute:          copySaturationCounts(f.byRoute),
		admittedByMarker: copySaturationCounts(f.admittedByMarker),
		routesByMarker:   copySaturationRoutes(f.routesByMarker),
	}
}

// saturationMarker reads the turn's marker from the last user message, so a
// multi-turn session can keep an identical first message and session key.
func saturationMarker(body []byte) string {
	var payload struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	for i := len(payload.Messages) - 1; i >= 0; i-- {
		if payload.Messages[i].Role == "user" {
			return payload.Messages[i].Content
		}
	}
	return ""
}

func copySaturationCounts(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copySaturationRoutes(in map[string]map[string]int) map[string]map[string]int {
	out := make(map[string]map[string]int, len(in))
	for marker, routes := range in {
		out[marker] = copySaturationCounts(routes)
	}
	return out
}

func (f *saturationFixture) setCeiling(n int) {
	f.mu.Lock()
	f.ceiling = n
	f.mu.Unlock()
}

func (f *saturationFixture) holdAdmitted() {
	f.mu.Lock()
	f.gate = make(chan struct{})
	f.mu.Unlock()
}

func (f *saturationFixture) restoreCapacity() {
	f.mu.Lock()
	gate := f.gate
	f.gate = nil
	f.ceiling = 1 << 20
	f.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

func (f *saturationFixture) setMode(route string, mode saturationRouteMode) {
	f.mu.Lock()
	f.modes[route] = mode
	f.mu.Unlock()
}

func (f *saturationFixture) setUnlimited(route string) {
	f.mu.Lock()
	f.unlimited[route] = true
	f.mu.Unlock()
}

func writeSaturationRefusal(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func writeSaturationSuccess(w http.ResponseWriter, model, marker string, stream bool) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","created":1,"model":"`+model+
			`","choices":[{"index":0,"message":{"role":"assistant","content":"ok `+marker+`"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"`+model+
		`","choices":[{"index":0,"delta":{"role":"assistant","content":"ok `+marker+`"},"finish_reason":null}]}`+"\n\n")
	_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"`+model+
		`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`+"\n\n")
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func writeSaturationPartial(w http.ResponseWriter, model, marker string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"`+model+
		`","choices":[{"index":0,"delta":{"role":"assistant","content":"partial `+marker+`"},"finish_reason":null}]}`+"\n\n")
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func hijackSaturationClose(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		return
	}
	_ = conn.Close()
}

// saturationRouter ranks the auto pool in preference order, drops routes the
// proxy excluded, and answers an explicit model request with that model's route.
type saturationRouter struct{ choices []router.Decision }

func (r saturationRouter) Route(_ context.Context, req router.Request) (router.Decision, error) {
	if req.RequestedModel != "" && req.RequestedModel != router.ModelAutomaticAlias {
		for _, d := range r.choices {
			if d.Model == req.RequestedModel {
				return d, nil
			}
		}
		return router.Decision{}, policy.ErrNoEligibleArm
	}
	md := &router.RoutingMetadata{CandidateProviders: map[string]string{}}
	var selected router.Decision
	for _, d := range r.choices[:len(r.choices)-1] {
		if _, excluded := req.Candidates.HardFilterViolation(d.Model); excluded || req.Candidates.AutomaticallyExcludes(d.Model) {
			continue
		}
		if selected.Model == "" {
			selected = d
		}
		md.CandidateModels = append(md.CandidateModels, d.Model)
		md.CandidateProviders[d.Model] = d.Provider
	}
	if selected.Model == "" {
		return router.Decision{}, policy.ErrNoEligibleArm
	}
	selected.Metadata = md
	return selected, nil
}

type saturationOutcome string

const (
	saturationServed            saturationOutcome = "served"
	saturationRecovered         saturationOutcome = "recovered"
	saturationCapacityExhausted saturationOutcome = "capacity_exhausted"
	saturationAmbiguous         saturationOutcome = "upstream_outcome_unknown"
	saturationCancelled         saturationOutcome = "cancelled"
	saturationOther             saturationOutcome = "other"
	saturationIncomplete        saturationOutcome = "incomplete"
)

type saturationSession struct {
	marker    string
	requestID string
	model     string
	stream    bool
	cancel    context.CancelFunc
	done      chan struct{}
	rec       *httptest.ResponseRecorder
	err       error
	hold      time.Duration
	wall      time.Duration
	cancels   bool
}

type saturationHarness struct {
	t       *testing.T
	fixture *saturationFixture
	clock   *saturationClock
	svc     *proxy.Service
	repo    *capturingBillingRepo
	pool    []router.Decision

	mu        sync.Mutex
	sessions  []*saturationSession
	active    int
	maxActive int
	baseline  int
}

func newSaturationHarness(t *testing.T, pins sessionpin.Store) *saturationHarness {
	t.Helper()
	baseline := runtime.NumGoroutine()
	pool := backupPool(t, 4).choices
	fixture := newSaturationFixture(t)
	fixture.setUnlimited(pool[3].Provider)
	clock := newSaturationClock()
	clients := make(map[string]providers.Client, len(pool))
	keyed := make(map[string]struct{}, len(pool))
	for _, d := range pool {
		clients[d.Provider] = openaicompat.NewClient("synthetic-fixture-key-"+d.Provider, fixture.server.URL+"/p/"+d.Provider)
		keyed[d.Provider] = struct{}{}
	}
	// The router derives a deployment principal per (endpoint, key) with
	// PBKDF2-SHA256 at 100k iterations, cached in an LRU. Warm it here so the
	// experiment measures dispatch and retry behaviour, not first-use KDF cost.
	warmStart := time.Now()
	for _, d := range pool {
		require.NotEmpty(t, providers.CredentialPrincipal(fixture.server.URL+"/p/"+d.Provider, "synthetic-fixture-key-"+d.Provider))
	}
	t.Logf("credential principal warm-up=%s routes=%d", time.Since(warmStart), len(pool))
	repo := &capturingBillingRepo{}
	formats := ingress.New(0)
	scorer := saturationRouter{choices: pool}
	// Production wires an explicit executor and plan resolver (cmd/router). The
	// engine's lazy defaults are not safe for concurrent first turns, so this
	// harness wires them too instead of relying on the default.
	available := make(map[string]struct{}, len(pool))
	for _, d := range pool {
		available[d.Provider] = struct{}{}
	}
	executor, err := dispatch.NewExecutor(dispatch.NewClients(clients),
		dispatch.WithClock(clock.Now),
		dispatch.WithSleep(clock.Sleep),
	)
	require.NoError(t, err)
	auxiliary := policy.DefaultRegistry().FixedCatalogTargetSet(available)
	for id := range catalog.RoutingTargetSet(available) {
		auxiliary[id] = struct{}{}
	}
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		auxiliary, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)
	svc := proxy.WithDeps(
		proxy.WithStrategyPorts(
			proxy.NewService(scorer, dispatch.NewClients(clients), nil, pins, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil),
			hmm.ServingPorts(),
		),
		proxy.Deps{
			DeploymentKeyedProviders: keyed,
			Ingress:                  &formats,
			Telemetry:                proxy.TelemetryDeps{Clock: clock.Now, Billing: billing.NewService(repo)},
		},
	).WithPolicyStrategy(policy.StrategySpec{Strategy: saturationAutoStrategy, Router: scorer}).
		WithRetrySleep(clock.Sleep).
		WithInferenceExecutor(executor).
		WithInferencePlans(plans).
		WithInferenceDeployment(policy.DeploymentPolicyConfig{AvailableProviders: available})
	return &saturationHarness{t: t, fixture: fixture, clock: clock, svc: svc, repo: repo, pool: pool, baseline: baseline}
}

func (h *saturationHarness) autoRoutes() []string {
	routes := make([]string, 0, len(h.pool)-1)
	for _, d := range h.pool[:len(h.pool)-1] {
		routes = append(routes, d.Provider)
	}
	return routes
}

// saturationInstallation derives one stable installation per session key, so
// sequential turns of the same session share an installation (and its pins)
// while concurrent sessions stay isolated.
func saturationInstallation(sessionKey string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("saturation-installation:"+sessionKey)).String()
}

func (h *saturationHarness) start(sessionKey, marker, model string, stream bool) *saturationSession {
	h.t.Helper()
	installation := saturationInstallation(sessionKey)
	requestID := "saturation-request-" + marker
	ctx := observability.WithRequestID(authedCtx(installation), requestID)
	ctx = router.WithStrategy(ctx, saturationAutoStrategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, "saturation-org")
	ctx = requestcontext.WithClientIdentity(ctx, requestcontext.ClientIdentity{SessionID: "session-" + sessionKey})
	ctx, cancel := context.WithCancel(ctx)
	s := &saturationSession{marker: marker, requestID: requestID, model: model, stream: stream, cancel: cancel, done: make(chan struct{})}
	h.mu.Lock()
	h.sessions = append(h.sessions, s)
	h.active++
	if h.active > h.maxActive {
		h.maxActive = h.active
	}
	h.mu.Unlock()

	go func() {
		defer close(s.done)
		defer cancel()
		defer func() {
			h.mu.Lock()
			h.active--
			h.mu.Unlock()
		}()
		// The first message is stable per session so every turn of one session
		// derives the same session key; the last message carries this turn's marker.
		body := []byte(`{"model":"` + model + `","stream":` + boolWord(stream) +
			`,"messages":[{"role":"user","content":"saturation session ` + sessionKey + `"},` +
			`{"role":"user","content":"` + marker + `"}]}`)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		started, startedWall := h.clock.Now(), time.Now()
		rec := httptest.NewRecorder()
		err := h.svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
		s.rec, s.err = rec, err
		s.hold = h.clock.Now().Sub(started)
		s.wall = time.Since(startedWall)
	}()
	return s
}

func (h *saturationHarness) cancelSession(s *saturationSession) {
	s.cancels = true
	s.cancel()
}

func (s *saturationSession) finished() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (h *saturationHarness) allFinished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sessions {
		if !s.finished() {
			return false
		}
	}
	return true
}

func (h *saturationHarness) waitUntil(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s; fixture=%+v clock_waiters=%d", what, h.fixture.snapshot(), h.clock.waiters())
		}
		time.Sleep(time.Millisecond)
	}
}

// settle waits until every session is either finished or parked in a retry
// sleep, so an Advance never lands in the middle of a round.
func (h *saturationHarness) settle(what string) {
	h.t.Helper()
	h.waitUntil(what, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		finished := 0
		for _, s := range h.sessions {
			if s.finished() {
				finished++
			}
		}
		return finished+h.clock.waiters() >= len(h.sessions)
	})
}

// advanceUntilFinished releases parked waits step by step, settling between
// steps, so the number of rounds and the held time are decided by the test.
func (h *saturationHarness) advanceUntilFinished(step time.Duration, maxSteps int) {
	h.t.Helper()
	for range maxSteps {
		if h.allFinished() {
			return
		}
		h.settle("every unfinished session to park")
		if h.allFinished() {
			return
		}
		h.clock.Advance(step)
	}
}

func (s *saturationSession) body() string {
	if s.rec == nil {
		return ""
	}
	return s.rec.Body.String()
}

func (s *saturationSession) outcome(snap saturationSnapshot) saturationOutcome {
	body := s.body()
	switch {
	case s.err == nil && s.rec != nil && s.rec.Code == http.StatusOK && strings.Contains(body, "ok "+s.marker):
		if snap.byMarker[s.marker] > 1 {
			return saturationRecovered
		}
		return saturationServed
	case s.cancels && s.err != nil:
		return saturationCancelled
	case strings.Contains(body, `"code":"capacity_exhausted"`):
		return saturationCapacityExhausted
	case strings.Contains(body, `"code":"upstream_outcome_unknown"`):
		return saturationAmbiguous
	case s.err != nil:
		return saturationOther
	default:
		return saturationIncomplete
	}
}

type saturationReport struct {
	Sessions              int    `json:"sessions"`
	Succeeded             int    `json:"succeeded"`
	Recovered             int    `json:"recovered"`
	CapacityExhausted     int    `json:"capacity_exhausted"`
	Ambiguous             int    `json:"ambiguous"`
	Cancelled             int    `json:"cancelled"`
	Other                 int    `json:"other"`
	Incomplete            int    `json:"incomplete"`
	Attempts              int    `json:"attempts"`
	Debits                int    `json:"debits"`
	MaxFixtureConcurrency int    `json:"max_fixture_concurrency"`
	MaxSessionsInFlight   int    `json:"max_sessions_in_flight"`
	VirtualHoldMax        string `json:"virtual_hold_max"`
	WallElapsedMax        string `json:"wall_elapsed_max"`
	FixtureInflightAfter  int    `json:"fixture_inflight_after"`
	ClockWaitersAfter     int    `json:"clock_waiters_after"`
}

func (h *saturationHarness) report() saturationReport {
	h.t.Helper()
	h.waitUntil("every session to finish", h.allFinished)
	snap := h.fixture.snapshot()
	r := saturationReport{Sessions: len(h.sessions), Attempts: snap.attempts, Debits: len(h.repo.recordedDebits()),
		MaxFixtureConcurrency: snap.maxInflight, MaxSessionsInFlight: h.maxActive,
		FixtureInflightAfter: snap.inflight, ClockWaitersAfter: h.clock.waiters()}
	for _, s := range h.sessions {
		outcome := s.outcome(snap)
		h.t.Logf("session=%s outcome=%s attempts=%d hold=%s wall=%s", s.marker, outcome, snap.byMarker[s.marker], s.hold, s.wall)
		switch outcome {
		case saturationServed:
			r.Succeeded++
		case saturationRecovered:
			r.Recovered++
		case saturationCapacityExhausted:
			r.CapacityExhausted++
		case saturationAmbiguous:
			r.Ambiguous++
		case saturationCancelled:
			r.Cancelled++
		case saturationOther:
			r.Other++
		case saturationIncomplete:
			r.Incomplete++
		}
		if s.hold > parseSaturationDuration(r.VirtualHoldMax) {
			r.VirtualHoldMax = s.hold.String()
		}
		if s.wall > parseSaturationDuration(r.WallElapsedMax) {
			r.WallElapsedMax = s.wall.String()
		}
	}
	encoded, err := json.Marshal(r)
	require.NoError(h.t, err)
	h.t.Logf("saturation_report=%s", encoded)
	h.requireSettlementPerTurn(snap)
	return r
}

// requireSettlementPerTurn pins settlement identity per turn: each turn that
// served settles exactly once under its own RouterRequestID and IdempotencyKey,
// no turn settles twice, an unserved turn settles nothing, and the settled
// RouterModel is the model that served that session. A total debit count alone
// cannot catch one session double-debiting while another skips.
func (h *saturationHarness) requireSettlementPerTurn(snap saturationSnapshot) {
	h.t.Helper()
	byRequest := map[string]billing.DebitParams{}
	for _, d := range h.repo.recordedDebits() {
		require.NotEmpty(h.t, d.RouterRequestID, "a settlement must carry its turn's RouterRequestID")
		require.Equal(h.t, d.RouterRequestID, d.IdempotencyKey, "a settlement's idempotency key must pin its turn identity")
		_, duplicate := byRequest[d.RouterRequestID]
		require.False(h.t, duplicate, "turn %s must settle at most once", d.RouterRequestID)
		byRequest[d.RouterRequestID] = d
	}
	for _, s := range h.sessions {
		debit, settled := byRequest[s.requestID]
		outcome := s.outcome(snap)
		if outcome != saturationServed && outcome != saturationRecovered {
			require.False(h.t, settled, "turn %s ended as %s and must settle nothing", s.marker, outcome)
			continue
		}
		require.True(h.t, settled, "turn %s served and must settle exactly once", s.marker)
		delete(byRequest, s.requestID)
		servedModel := s.rec.Header().Get(requestcontext.HeaderRouterModel)
		require.NotEmpty(h.t, servedModel, "turn %s must report the model that served it", s.marker)
		require.Equal(h.t, servedModel, debit.RouterModel, "turn %s must settle the model that served it", s.marker)
	}
	require.Empty(h.t, byRequest, "no settlement may exist without a served session")
}

func parseSaturationDuration(v string) time.Duration {
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0
	}
	return d
}

// requireIsolatedAnswer proves the session's own answer reached it and no other
// session's answer leaked into the same response.
func (h *saturationHarness) requireIsolatedAnswer(s *saturationSession) {
	h.t.Helper()
	body := s.body()
	require.Contains(h.t, body, "ok "+s.marker, "session %s must carry its own answer", s.marker)
	for _, other := range h.sessions {
		if other.marker != s.marker {
			require.NotContains(h.t, body, other.marker, "session %s must not see %s", s.marker, other.marker)
		}
	}
}

// saturationGoroutines counts the goroutines this experiment starts: the
// session goroutines and the fixture handlers, both of which carry the
// experiment's own file or type in their stack.
func saturationGoroutines() (experiment, total int) {
	buf := make([]byte, 1<<22)
	stacks := string(buf[:runtime.Stack(buf, true)])
	for i, g := range strings.Split(stacks, "\n\n") {
		if g == "" || i == 0 {
			continue // the dumping goroutine is the test itself
		}
		total++
		if strings.Contains(g, "capacity_saturation_integration_test.go") || strings.Contains(g, "saturationFixture") {
			experiment++
		}
	}
	return experiment, total
}

// requireQuiescent proves the experiment left nothing behind: every session
// reached an outcome, no fixture admission or retry wait survived, and no
// goroutine of this experiment outlives the fixture shutdown. The total
// goroutine delta is reported for context only, because other tests in the
// package own goroutines this experiment never started.
func (h *saturationHarness) requireQuiescent(r saturationReport) {
	h.t.Helper()
	require.Zero(h.t, r.Incomplete, "every session must reach an outcome")
	require.Zero(h.t, r.FixtureInflightAfter, "no fixture admission may outlive the experiment")
	require.Zero(h.t, r.ClockWaitersAfter, "no retry wait may outlive the experiment")
	h.fixture.server.Close()
	deadline := time.Now().Add(2 * time.Second)
	experiment, total := saturationGoroutines()
	for experiment > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		experiment, total = saturationGoroutines()
	}
	h.t.Logf("goroutines_after_shutdown: experiment=%d total=%d baseline=%d", experiment, total, h.baseline)
	require.Zero(h.t, experiment, "no goroutine of this experiment may outlive it")
}

// Ramp concurrent worker sessions through and above the fixture admission
// ceiling, then restore capacity. Sessions inside the ceiling serve at once;
// sessions above it are refused on every route, park in the router's retry
// window and recover when capacity returns.
func TestCapacitySaturationRampAboveCeilingThenRestore(t *testing.T) {
	const ceiling, workers = 3, 8
	h := newSaturationHarness(t, nil)
	h.fixture.setCeiling(ceiling)
	h.fixture.holdAdmitted()
	sessions := make([]*saturationSession, workers)
	for i := range sessions {
		sessions[i] = h.start(fmt.Sprintf("worker-%02d", i), fmt.Sprintf("worker-%02d", i), router.ModelAutomaticAlias, true)
	}

	h.waitUntil("the ramp to saturate the ceiling", func() bool {
		snap := h.fixture.snapshot()
		return snap.admitted == ceiling && h.clock.waiters() == workers-ceiling && snap.attempts == ceiling+3*(workers-ceiling)
	})
	snap := h.fixture.snapshot()
	for _, s := range sessions {
		if snap.admittedByMarker[s.marker] == 0 {
			require.Len(t, snap.routesByMarker[s.marker], len(h.autoRoutes()), "a refused turn walks every route before it parks")
		}
	}
	require.Equal(t, ceiling, snap.maxInflight, "the fixture must admit exactly its ceiling")
	require.Equal(t, ceiling, snap.inflight, "admitted turns are held until capacity is restored")
	require.Equal(t, 3*(workers-ceiling), snap.refused, "every turn above the ceiling is refused on every route")
	require.False(t, h.allFinished(), "no turn may finish while the fixture is saturated")

	h.fixture.restoreCapacity()
	h.advanceUntilFinished(time.Second, 8)
	r := h.report()

	require.Equal(t, ceiling, r.Succeeded, "turns admitted inside the ceiling serve on their first attempt")
	require.Equal(t, workers-ceiling, r.Recovered, "turns above the ceiling recover once capacity returns")
	require.Zero(t, r.CapacityExhausted+r.Ambiguous+r.Cancelled+r.Other, "no turn may fail, become ambiguous or be cancelled")
	require.Equal(t, workers, r.Debits, "every served turn settles exactly once")
	require.Equal(t, workers, r.MaxSessionsInFlight, "all worker sessions reach the router together")
	require.GreaterOrEqual(t, r.MaxFixtureConcurrency, ceiling, "the fixture reached its admission ceiling")
	require.Less(t, parseSaturationDuration(r.VirtualHoldMax), dispatch.SilentAutoRetryBudget(), "recovery happens inside the server hold")
	after := h.fixture.snapshot()
	for _, s := range sessions {
		h.requireIsolatedAnswer(s)
		if snap.admittedByMarker[s.marker] > 0 {
			require.Equal(t, 1, after.byMarker[s.marker], "an admitted turn is attempted once")
			continue
		}
		require.GreaterOrEqual(t, after.byMarker[s.marker], 1+len(h.autoRoutes()), "a refused turn walks every route, then retries")
	}
	h.requireQuiescent(r)
}

// Every route refuses transiently, then capacity returns on a route that already
// refused in the first round. The held turn must re-walk every route and serve.
func TestCapacityAllRoutesCongestedRecoverOnARefusedRoute(t *testing.T) {
	const workers = 6
	h := newSaturationHarness(t, nil)
	routes := h.autoRoutes()
	for _, route := range routes {
		h.fixture.setMode(route, saturationCongested)
	}
	sessions := make([]*saturationSession, workers)
	for i := range sessions {
		sessions[i] = h.start(fmt.Sprintf("worker-%02d", i), fmt.Sprintf("worker-%02d", i), router.ModelAutomaticAlias, true)
	}
	h.waitUntil("every turn to finish the first refused round", func() bool {
		snap := h.fixture.snapshot()
		return h.clock.waiters() == workers && snap.byRoute[routes[0]] == workers && snap.byRoute[routes[1]] == workers && snap.byRoute[routes[2]] == workers
	})
	firstRound := h.fixture.snapshot()
	for _, s := range sessions {
		require.Len(t, firstRound.routesByMarker[s.marker], len(routes), "the first round walks every route")
	}
	require.False(t, h.allFinished(), "no turn may finish while every route refuses")

	// Capacity returns only on the first-ranked route, which already refused.
	h.fixture.setMode(routes[0], saturationHealthy)
	h.advanceUntilFinished(time.Second, 12)
	r := h.report()

	snap := h.fixture.snapshot()
	require.Equal(t, workers, r.Recovered, "every held turn recovers when a refused route clears inside the hold")
	require.Zero(t, r.Succeeded+r.CapacityExhausted+r.Ambiguous+r.Cancelled+r.Other)
	require.Equal(t, workers, r.Debits, "one settlement per recovered turn")
	require.Greater(t, snap.byRoute[routes[0]], firstRound.byRoute[routes[0]], "the refused route is re-walked in a later round")
	require.Less(t, parseSaturationDuration(r.VirtualHoldMax), dispatch.SilentAutoRetryBudget(), "recovery happens inside the server hold")
	for _, s := range sessions {
		h.requireIsolatedAnswer(s)
		require.Equal(t, routes[0], s.rec.Header().Get(requestcontext.HeaderRouterProvider), "the turn serves on the route whose capacity returned")
	}
	h.requireQuiescent(r)
}

// An outage that outlasts the router's own retry window ends as a
// machine-readable capacity result with a bounded retry hint.
func TestCapacityOverWindowExhaustionCarriesRetryHint(t *testing.T) {
	h := newSaturationHarness(t, nil)
	for _, route := range h.autoRoutes() {
		h.fixture.setMode(route, saturationCongested)
	}
	plain := h.start("worker-plain", "worker-plain", router.ModelAutomaticAlias, false)
	stream := h.start("worker-stream", "worker-stream", router.ModelAutomaticAlias, true)
	h.advanceUntilFinished(15*time.Second, 20)
	r := h.report()

	require.Equal(t, 2, r.CapacityExhausted, "an outage longer than the window is a machine-readable capacity result")
	require.Zero(t, r.Succeeded+r.Recovered+r.Ambiguous+r.Cancelled+r.Other)
	require.Zero(t, r.Debits, "an unserved turn settles nothing")
	hold := parseSaturationDuration(r.VirtualHoldMax)
	require.GreaterOrEqual(t, hold, dispatch.SilentAutoRetryBudget(), "the router held the turn for its whole window")
	require.LessOrEqual(t, hold, dispatch.SilentAutoRetryBudget()+15*time.Second, "the hold ends with the window, not long after it")
	require.LessOrEqual(t, r.Attempts, 2*8*6, "the all-down control stays bounded")
	for _, s := range []*saturationSession{plain, stream} {
		require.ErrorIs(t, s.err, dispatch.ErrAllCandidatesFailed)
		require.Equal(t, http.StatusServiceUnavailable, s.rec.Code)
		require.Contains(t, s.body(), `"code":"capacity_exhausted"`)
		require.Equal(t, "10", s.rec.Header().Get("Retry-After"), "the hint is the rescue walk's backoff ceiling")
		require.Empty(t, s.rec.Header().Get("X-Should-Retry"))
		require.NotContains(t, s.body(), "synthetic fixture refusal", "no private upstream detail may leak")
	}
	h.requireQuiescent(r)
}

// Work the upstream may already have accepted is never replayed: a committed
// cut stays ambiguous, a caller that leaves is not an upstream ambiguity, and an
// unaffected session keeps serving.
func TestCapacityAmbiguousAndDisconnectedWorkNeverReplays(t *testing.T) {
	h := newSaturationHarness(t, nil)
	primary := h.autoRoutes()[0]
	h.fixture.setMode(primary, saturationCutAfterCommit)

	cut := h.start("worker-cut", "worker-cut", router.ModelAutomaticAlias, true)
	unaffected := h.start("worker-unaffected", "worker-unaffected", h.pool[3].Model, true)
	h.waitUntil("the cut turn and the unaffected turn to finish", func() bool {
		return cut.finished() && unaffected.finished()
	})
	afterCut := h.fixture.snapshot()
	require.Error(t, cut.err)
	require.Equal(t, http.StatusOK, cut.rec.Code, "answer bytes were already committed to the caller")
	require.Contains(t, cut.body(), "partial "+cut.marker)
	require.Contains(t, cut.body(), `"code":"upstream_outcome_unknown"`)
	require.NotContains(t, cut.body(), `"code":"capacity_exhausted"`)
	require.Equal(t, 1, afterCut.byMarker[cut.marker], "a committed turn is never replayed on another route")
	require.Equal(t, 1, afterCut.byRoute[primary], "the cut route is called once")
	require.NoError(t, unaffected.err, "an unaffected session keeps serving")
	require.Equal(t, 1, afterCut.byMarker[unaffected.marker])
	h.requireIsolatedAnswer(unaffected)

	h.fixture.setMode(primary, saturationPartialThenHold)
	beforeDisconnect := h.fixture.snapshot()
	disconnected := h.start("worker-disconnected", "worker-disconnected", router.ModelAutomaticAlias, true)
	h.waitUntil("the disconnected turn to commit answer bytes", func() bool {
		return h.fixture.snapshot().byMarker[disconnected.marker] == 1
	})
	h.cancelSession(disconnected)
	h.waitUntil("the disconnected turn to finish", disconnected.finished)
	afterDisconnect := h.fixture.snapshot()
	require.Error(t, disconnected.err)
	require.NotContains(t, disconnected.body(), `"code":"upstream_outcome_unknown"`, "a caller leaving is not an ambiguous upstream outcome")
	require.Equal(t, 1, afterDisconnect.byMarker[disconnected.marker], "a disconnected turn is never replayed")
	require.Equal(t, beforeDisconnect.byRoute[primary]+1, afterDisconnect.byRoute[primary], "the stalled route is called once more")

	debits := h.repo.recordedDebits()
	require.Len(t, debits, 1, "only the unaffected turn settles")
	require.Equal(t, h.pool[3].Model, debits[0].RouterModel)

	r := h.report()
	require.Equal(t, 1, r.Succeeded)
	require.Equal(t, 1, r.Ambiguous)
	require.Equal(t, 1, r.Cancelled)
	require.Zero(t, r.CapacityExhausted+r.Recovered+r.Other)
	h.requireQuiescent(r)
}

// Cancelling a waiting turn stops that turn only: it starts no further round,
// settles nothing, and the other held turns still recover.
func TestCapacityCancellationIsolatesWaitingSessions(t *testing.T) {
	const ceiling, workers, cancelled = 2, 6, 2
	h := newSaturationHarness(t, nil)
	h.fixture.setCeiling(ceiling)
	h.fixture.holdAdmitted()
	sessions := make([]*saturationSession, workers)
	for i := range sessions {
		sessions[i] = h.start(fmt.Sprintf("worker-%02d", i), fmt.Sprintf("worker-%02d", i), router.ModelAutomaticAlias, true)
	}
	unaffected := h.start("worker-unaffected", "worker-unaffected", h.pool[3].Model, true)
	h.waitUntil("the ramp to saturate the ceiling", func() bool {
		snap := h.fixture.snapshot()
		return snap.inflight == ceiling && h.clock.waiters() == workers-ceiling && unaffected.finished()
	})
	require.NoError(t, unaffected.err, "an explicit turn on a healthy route is never held")
	require.Equal(t, 1, h.fixture.snapshot().byMarker[unaffected.marker])

	before := h.fixture.snapshot()
	var parked []*saturationSession
	for _, s := range sessions {
		if before.admittedByMarker[s.marker] == 0 {
			parked = append(parked, s)
		}
	}
	require.Len(t, parked, workers-ceiling, "every turn above the ceiling is parked in the retry window")
	for _, s := range parked[:cancelled] {
		h.cancelSession(s)
	}
	h.waitUntil("the cancelled turns to finish", func() bool {
		for _, s := range parked[:cancelled] {
			if !s.finished() {
				return false
			}
		}
		return true
	})
	after := h.fixture.snapshot()
	for _, s := range parked[:cancelled] {
		require.Error(t, s.err)
		require.Equal(t, before.byMarker[s.marker], after.byMarker[s.marker], "a cancelled turn starts no further round")
	}
	require.False(t, h.allFinished(), "cancelling two turns must not end the others")

	h.fixture.restoreCapacity()
	h.advanceUntilFinished(time.Second, 8)
	r := h.report()

	require.Equal(t, cancelled, r.Cancelled)
	require.Equal(t, ceiling+1, r.Succeeded, "admitted turns and the unaffected turn serve")
	require.Equal(t, workers-ceiling-cancelled, r.Recovered, "the remaining waiting turns still recover")
	require.Zero(t, r.CapacityExhausted+r.Ambiguous+r.Other)
	require.Equal(t, ceiling+1+workers-ceiling-cancelled, r.Debits, "cancelled turns settle nothing and survivors settle once")
	snap := h.fixture.snapshot()
	for _, s := range h.sessions {
		if s.outcome(snap) == saturationCancelled {
			continue
		}
		h.requireIsolatedAnswer(s)
	}
	h.requireQuiescent(r)
}

// The set of available routes changes from turn to turn on one service: a route
// refused earlier must be usable again, and the last survivor must serve.
func TestCapacityAvailableRoutesChangeAcrossTurns(t *testing.T) {
	// One installation and session across the four turns on one service
	// (saturationInstallation keys off sessionKey). The existing pin store is
	// wired so the saved Auto pin is session-scoped: it is withdrawn while its
	// route is down and resumes when the route returns.
	pins := newProviderRescuePinStore()
	h := newSaturationHarness(t, pins)
	pins.now = h.clock.Now
	routes := h.autoRoutes()
	models := map[string]string{}
	for _, d := range h.pool[:len(h.pool)-1] {
		models[d.Provider] = d.Model
	}

	turns := []struct {
		name       string
		down       []string
		wantServed string
	}{
		{name: "primary down", down: routes[:1], wantServed: routes[1]},
		{name: "primary back, second down", down: routes[1:2], wantServed: routes[0]},
		{name: "two down, last survivor", down: routes[:2], wantServed: routes[2]},
		{name: "all routes back", down: nil, wantServed: routes[0]},
	}
	for i, turn := range turns {
		for _, route := range routes {
			mode := saturationHealthy
			if slices.Contains(turn.down, route) {
				mode = saturationCongested
			}
			h.fixture.setMode(route, mode)
		}
		marker := fmt.Sprintf("turn-%d", i)
		s := h.start("turn-worker", marker, router.ModelAutomaticAlias, true)
		h.waitUntil("turn "+turn.name, s.finished)
		snap := h.fixture.snapshot()
		t.Logf("turn=%s down=%v served=%s byMarker=%v byRoute=%v", turn.name, turn.down, s.rec.Header().Get(requestcontext.HeaderRouterProvider), snap.byMarker, snap.byRoute)
		require.NoError(t, s.err, "turn %s must serve", turn.name)
		require.Equal(t, turn.wantServed, s.rec.Header().Get(requestcontext.HeaderRouterProvider),
			"turn %s must serve on the expected surviving route", turn.name)
		require.Equal(t, models[turn.wantServed], s.rec.Header().Get(requestcontext.HeaderRouterModel))
		require.Equal(t, slices.Index(routes, turn.wantServed)+1, snap.byMarker[marker],
			"turn %s walks the refused routes before the survivor and stops there", turn.name)
		h.requireIsolatedAnswer(s)
	}
	r := h.report()
	require.Equal(t, len(turns), r.Succeeded+r.Recovered, "a route refused earlier must be usable again on a later turn")
	require.Equal(t, len(turns), r.Debits, "every turn settles exactly once")
	require.Zero(t, r.CapacityExhausted+r.Ambiguous+r.Cancelled+r.Other, "no turn may fail, become ambiguous or be cancelled")
	debits := h.repo.recordedDebits()
	byRequest := make(map[string]billing.DebitParams, len(debits))
	for _, d := range debits {
		byRequest[d.RouterRequestID] = d
	}
	for i, turn := range turns {
		debit, ok := byRequest[h.sessions[i].requestID]
		require.True(t, ok, "turn %s must settle exactly once", turn.name)
		require.Equal(t, h.sessions[i].requestID, debit.IdempotencyKey, "turn %s settles under its own idempotency key", turn.name)
		require.Equal(t, models[turn.wantServed], debit.RouterModel, "turn %s settles the model that served it", turn.name)
	}
	require.GreaterOrEqual(t, pins.getCalls, len(turns), "every turn consults the session pin store")
	require.True(t, pins.hasPin, "the saved Auto pin survives the four turns of one session")
	h.requireQuiescent(r)
}
