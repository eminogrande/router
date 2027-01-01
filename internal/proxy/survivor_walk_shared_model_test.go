package proxy_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

const survivorWalkSharedStrategy = router.Strategy("issue-230-shared-model-walk")

// sharedModelPool answers one canonical model offered by many generated custom
// providers: the failure script is keyed by provider, because every route
// carries the same model. A provider with no scripted failure streams a complete
// reply, so it is a surviving provider for that model.
type sharedModelPool struct {
	mu       sync.Mutex
	failures map[string]error
	attempts []survivorWalkAttempt
}

func (p *sharedModelPool) setFailures(failures map[string]error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures = failures
}

func (p *sharedModelPool) attemptsSince(n int) []survivorWalkAttempt {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]survivorWalkAttempt(nil), p.attempts[n:]...)
}

func (p *sharedModelPool) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.attempts)
}

func (*sharedModelPool) SupportsSubscriptions() bool { return true }

func (p *sharedModelPool) Proxy(_ context.Context, d router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	p.mu.Lock()
	p.attempts = append(p.attempts, survivorWalkAttempt{
		provider: d.Provider,
		model:    d.Model,
		body:     append([]byte(nil), prep.Body...),
	})
	failure := p.failures[d.Provider]
	p.mu.Unlock()
	if failure != nil {
		return failure
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, err := io.WriteString(w, openAIChatSSE(d.Model))
	return err
}

func (*sharedModelPool) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

// sharedModelHarness owns one service instance whose catalog has a single
// generated canonical model offered by 23 generated custom providers through
// per-key model aliases. One installation and one session identity span the
// turns, so a saved Auto choice is a real session pin.
type sharedModelHarness struct {
	canonical    string
	providers    []string
	keys         []*auth.ExternalAPIKey
	pool         *sharedModelPool
	repo         *capturingBillingRepo
	pins         *fakePinStore
	svc          *proxy.Service
	prompt       string
	body         []byte
	installation string
	session      string
}

func newSharedModelHarness(t *testing.T) *sharedModelHarness {
	t.Helper()
	h := &sharedModelHarness{
		canonical:    "gen230/shared-" + uuid.NewString(),
		pool:         &sharedModelPool{},
		repo:         &capturingBillingRepo{},
		pins:         newFakePinStore(),
		installation: uuid.NewString(),
		session:      uuid.NewString(),
	}
	h.pins.persistUpserts = true
	_, known := catalog.ByID(h.canonical)
	require.False(t, known, "the shared model must be a zero-price, catalog-unknown ID")

	for i := range survivorWalkRoutes {
		provider, err := providers.NewCustomID("openai")
		require.NoError(t, err)
		h.providers = append(h.providers, provider)
		h.keys = append(h.keys, &auth.ExternalAPIKey{
			ID:             uuid.NewString(),
			Provider:       provider,
			InstallationID: h.installation,
			Plaintext:      []byte("synthetic-" + uuid.NewString()),
			ModelAliases:   map[string]string{h.canonical: fmt.Sprintf("wire-%02d", i)},
		})
	}
	slices.Sort(h.providers)

	clients := dispatch.NewClients(map[string]providers.Client{providers.CustomOpenAIAdapter: h.pool})
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, clients, nil, h.pins, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
	decision := router.Decision{
		Provider: h.providers[0],
		Model:    h.canonical,
		Reason:   "auto",
		Metadata: &router.RoutingMetadata{
			CandidateModels:    []string{h.canonical},
			CandidateProviders: map[string]string{h.canonical: h.providers[0]},
		},
	}
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: survivorWalkSharedStrategy, Router: &fakeRouter{decision: decision}})
	proxy.WithDeps(svc, proxy.Deps{
		BYOKOnly:                 true,
		DeploymentKeyedProviders: map[string]struct{}{},
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(h.repo)},
		Dispatch:                 &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}},
	})
	svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
	h.svc = svc

	h.prompt = strings.Repeat("issue-230 shared-model input, keep every byte on every attempt. ", 512) + uuid.NewString()
	h.body = []byte(`{"model":"auto","max_tokens":512,"stream":true,"messages":[{"role":"user","content":"` + h.prompt + `"}]}`)
	return h
}

// setSurvivors scripts every provider except the named indices with the mixed
// refusal kinds, indexed by sorted provider position.
func (h *sharedModelHarness) setSurvivors(survivors ...int) {
	healthy := make(map[int]bool, len(survivors))
	for _, i := range survivors {
		healthy[i] = true
	}
	kinds := survivorWalkFailureKinds()
	failures := make(map[string]error, len(h.providers))
	for i, provider := range h.providers {
		if !healthy[i] {
			failures[provider] = kinds[i%len(kinds)]
		}
	}
	h.pool.setFailures(failures)
}

func (h *sharedModelHarness) runTurn() survivorWalkTurn {
	before := h.pool.count()
	ctx := router.WithStrategy(authedCtx(h.installation), survivorWalkSharedStrategy)
	ctx = context.WithValue(ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{SessionID: h.session})
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	ctx = credentials.WithExternalKeys(ctx, h.keys, nil)
	writer := newSurvivorWalkWriter()
	start := time.Now()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	err := h.svc.ProxyOpenAIChatCompletion(ctx, h.body, writer, req)
	return survivorWalkTurn{writer: writer, err: err, attempts: h.pool.attemptsSince(before), start: start, end: time.Now()}
}

// sharedModelAttemptBudget is the per-provider attempt budget for the
// same-model walk. A 402 (exhausted credits) and a short-context 400 are never
// retried; a 429 yields to a ready surviving provider for the same model
// instead of retrying the throttled provider; an unreachable endpoint and an
// empty reply retry in place up to MaxSameBindingRetries before the walk moves
// on to the next provider.
func sharedModelAttemptBudget(i int) int {
	switch i % len(survivorWalkFailureKinds()) {
	case 0, 1, 3:
		return 1
	default:
		return 1 + dispatch.MaxSameBindingRetries
	}
}

func providerCounts(attempts []survivorWalkAttempt) map[string]int {
	counts := map[string]int{}
	for _, a := range attempts {
		counts[a.provider]++
	}
	return counts
}

func providerSequence(attempts []survivorWalkAttempt) []string {
	out := make([]string, 0, len(attempts))
	for _, a := range attempts {
		out = append(out, a.provider)
	}
	return out
}

// assertCompleteAnswer pins one complete answer, no leaked upstream error and
// the full original input on every attempt.
func (h *sharedModelHarness) assertCompleteAnswer(t *testing.T, turn survivorWalkTurn) {
	t.Helper()
	require.NoError(t, turn.err, "the turn must serve; attempts on providers %v", providerSequence(turn.attempts))
	require.Equal(t, 1, strings.Count(turn.writer.BodyString(), `"content":"hi"`), "exactly one completed response")
	require.Equal(t, 1, strings.Count(turn.writer.BodyString(), "data: [DONE]"))
	require.NotContains(t, turn.writer.BodyString(), "error", "no leaked upstream error")
	assertSurvivorWalkOriginalInput(t, h.prompt, turn.attempts)
}

// assertSettlements pins exactly one zero-cost settlement per served turn
// naming the shared canonical model, so a rescued turn can never double-debit.
func (h *sharedModelHarness) assertSettlements(t *testing.T, want int) {
	t.Helper()
	debits := h.repo.recordedDebits()
	require.Len(t, debits, want, "one settlement per served turn")
	for i, debit := range debits {
		require.Equal(t, h.canonical, debit.RouterModel, "settlement %d names the shared model", i)
		require.Zero(t, debit.NotionalCostMicros, "a zero-price model settles at zero")
		require.Zero(t, debit.DeltaUsdMicros)
	}
}

// TestAutoSurvivorWalk_SharedModelAcrossProviders pins the issue #230
// multi-provider clause: when one canonical model is offered by 23 generated
// providers and 20 of them refuse, the failing providers yield to a surviving
// provider for the same model. The walk carries the same canonical model and
// the original input on every attempt, serves exactly once from the first
// surviving provider in order and records exactly one settlement.
func TestAutoSurvivorWalk_SharedModelAcrossProviders(t *testing.T) {
	h := newSharedModelHarness(t)
	h.setSurvivors(20, 21, 22)

	turn := h.runTurn()
	h.assertCompleteAnswer(t, turn)

	wantServed := h.providers[20]
	require.Equal(t, wantServed, turn.writer.Header().Get(requestcontext.HeaderRouterProvider),
		"the surviving provider for the shared model serves")
	require.Equal(t, wantServed, turn.attempts[len(turn.attempts)-1].provider,
		"the walk stops at the first surviving provider")
	require.Equal(t, h.providers[0], turn.attempts[0].provider, "the walk starts at the primary provider")
	for _, a := range turn.attempts {
		require.Equal(t, h.canonical, a.model, "every provider is asked for the same canonical model")
	}

	counts := providerCounts(turn.attempts)
	for i, provider := range h.providers {
		switch {
		case i < survivorWalkFailing:
			require.Equal(t, sharedModelAttemptBudget(i), counts[provider],
				"failing provider %s yields within its retry budget", provider)
		case i == 20:
			require.Equal(t, 1, counts[provider], "the surviving provider serves once")
		default:
			require.Zero(t, counts[provider], "a later surviving provider is never asked")
		}
	}
	h.assertSettlements(t, 1)
}

// TestAutoSurvivorWalk_SharedModelAllDownBounded pins the all-down control for
// the shared-model walk: when every provider offering the canonical model
// refuses, the turn fails without answer bytes, tries every provider within its
// per-provider budget, stays bounded and records no settlement.
func TestAutoSurvivorWalk_SharedModelAllDownBounded(t *testing.T) {
	h := newSharedModelHarness(t)
	h.setSurvivors()
	turn := h.runTurn()

	require.Error(t, turn.err, "total failure must not be reported as a served turn")
	require.NotContains(t, turn.writer.BodyString(), `"content":"hi"`, "no answer bytes on total failure")
	require.NotContains(t, turn.writer.BodyString(), "data: [DONE]")
	assertSurvivorWalkOriginalInput(t, h.prompt, turn.attempts)

	counts := providerCounts(turn.attempts)
	for i, provider := range h.providers {
		require.Equal(t, sharedModelAttemptBudget(i), counts[provider],
			"every provider for the shared model is tried within its budget: %s", provider)
	}
	require.LessOrEqual(t, len(turn.attempts), survivorWalkRoutes*(1+dispatch.MaxSameBindingRetries),
		"the all-down shared-model control is bounded")
	h.assertSettlements(t, 0)
}

// TestAutoSurvivorWalk_SavedAutoChoiceRescuesSameModel pins the issue #230
// saved-choice clause: a served Auto turn saves its choice as the session pin;
// when that saved choice refuses on the next turn, the sticky turn tries it
// first, rescues to a surviving provider for the same model and still records
// exactly one settlement for the turn, with no double debit.
func TestAutoSurvivorWalk_SavedAutoChoiceRescuesSameModel(t *testing.T) {
	h := newSharedModelHarness(t)

	// Turn 1: every provider answers, so Auto's choice is the primary provider
	// and the session pin saves it.
	all := make([]int, survivorWalkRoutes)
	for i := range all {
		all[i] = i
	}
	h.setSurvivors(all...)
	first := h.runTurn()
	h.assertCompleteAnswer(t, first)
	h.assertSettlements(t, 1)
	saved := h.providers[0]
	require.Equal(t, saved, first.writer.Header().Get(requestcontext.HeaderRouterProvider))
	require.Len(t, first.attempts, 1, "a healthy pool answers on the saved Auto choice")

	h.pins.mu.Lock()
	require.True(t, h.pins.hasPin, "the served Auto choice must be saved as the session pin")
	pin := h.pins.pin
	h.pins.mu.Unlock()
	require.Equal(t, saved, pin.Provider)
	require.Equal(t, h.canonical, pin.Model)
	require.Equal(t, "auto", pin.Reason)

	// Turn 2: the saved provider now refuses and the first surviving provider is
	// a different one. The sticky turn tries the saved choice first, rescues to
	// the surviving provider for the same model and settles exactly once.
	h.setSurvivors(4, 12, 20)
	second := h.runTurn()
	h.assertCompleteAnswer(t, second)

	require.Equal(t, saved, second.attempts[0].provider, "the saved Auto choice is tried first")
	wantRescued := h.providers[4]
	require.NotEqual(t, wantRescued, saved)
	require.Equal(t, wantRescued, second.attempts[len(second.attempts)-1].provider,
		"the saved choice failed and the walk rescued to the surviving provider")
	require.Equal(t, wantRescued, second.writer.Header().Get(requestcontext.HeaderRouterProvider))

	counts := providerCounts(second.attempts)
	for i, provider := range h.providers {
		switch {
		case i < 4:
			require.Equal(t, sharedModelAttemptBudget(i), counts[provider],
				"provider %s refused within its retry budget before the rescue", provider)
		case i == 4:
			require.Equal(t, 1, counts[provider], "the surviving provider serves once")
		default:
			require.Zero(t, counts[provider], "a later surviving provider is never asked after the rescue")
		}
	}
	require.Equal(t, 1, counts[saved], "the saved provider refuses with a non-retryable 402 exactly once")
	require.Equal(t, 1, counts[wantRescued], "the surviving provider serves once")

	h.pins.mu.Lock()
	require.Len(t, h.pins.usages, 2, "one usage write per served turn")
	require.Equal(t, saved, h.pins.usages[0].ServedProvider, "turn 1 accounted against the saved Auto choice")
	require.Equal(t, wantRescued, h.pins.usages[1].ServedProvider, "turn 2 accounted against the rescued provider")
	h.pins.mu.Unlock()
	for _, a := range second.attempts {
		require.Equal(t, h.canonical, a.model, "the rescue stays on the same canonical model")
	}
	h.assertSettlements(t, 2)
}
