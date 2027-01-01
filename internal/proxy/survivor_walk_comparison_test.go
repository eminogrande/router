package proxy_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
)

// TestAutoSurvivorWalk_HealthyPoolMatchesDegradedPool pins the issue #230
// healthy-pool comparison: the same request and the same retry budget against a
// 3-working-route pool and against a 20-failing + 3-working pool both finish
// with one complete answer, one settlement and the untouched original input on
// every attempt. A deterministic clock advances one fixed step per upstream
// attempt, so the healthy pool reaches first useful output in one step and the
// degraded walk in exactly one step per attempt it made — no wall-clock
// thresholds.
func TestAutoSurvivorWalk_HealthyPoolMatchesDegradedPool(t *testing.T) {
	const step = 25 * time.Millisecond
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	healthyFixture := defaultSurvivorWalkFixture()
	healthyFixture.routes = 3
	healthyFixture.clock = newSurvivorWalkClock(base, step)
	healthy := newSurvivorWalkHarnessWith(t, healthyFixture)

	degradedFixture := defaultSurvivorWalkFixture()
	degradedFixture.clock = newSurvivorWalkClock(base, step)
	degraded := newSurvivorWalkHarnessWith(t, degradedFixture)

	// Both pools receive one identical request and share the service's retry
	// budget.
	healthy.prompt, healthy.body = degraded.prompt, degraded.body

	healthy.setSurvivors(0, 1, 2)
	degraded.setSurvivors(20, 21, 22)

	healthyTurn := healthy.runTurn()
	degradedTurn := degraded.runTurn()
	healthy.assertServed(t, healthyTurn, 0, 1)
	degraded.assertServed(t, degradedTurn, 20, 1)
	degraded.assertMixedFailureRetryBudget(t, degradedTurn)

	require.Len(t, healthyTurn.attempts, 1, "the healthy pool answers on its first route")
	require.Greater(t, len(degradedTurn.attempts), len(healthyTurn.attempts),
		"the degraded walk spends attempts on the failing routes before it serves")

	healthyFirstOutput := healthyTurn.writer.FirstOutput().Sub(healthyTurn.start)
	degradedFirstOutput := degradedTurn.writer.FirstOutput().Sub(degradedTurn.start)
	require.Equal(t, step, healthyFirstOutput, "first useful output costs one attempt step")
	wantDegraded := time.Duration(len(degradedTurn.attempts)) * step
	require.Equal(t, wantDegraded, degradedFirstOutput,
		"the degraded walk reaches first useful output after one step per attempt")
	require.Equal(t, step, healthyTurn.end.Sub(healthyTurn.start))
	require.Equal(t, wantDegraded, degradedTurn.end.Sub(degradedTurn.start))

	t.Logf("healthy pool: attempts=%d ttfb=%s total=%s",
		len(healthyTurn.attempts), healthyFirstOutput, healthyTurn.end.Sub(healthyTurn.start))
	t.Logf("degraded pool: attempts=%d ttfb=%s total=%s",
		len(degradedTurn.attempts), degradedFirstOutput, degradedTurn.end.Sub(degradedTurn.start))
}

// TestAutoSurvivorWalk_RenamedFixturesSwappedWinners proves the survivor walk
// has no hardcoded fixture names or winning positions: every generated model ID
// is renamed, the provider assignment is permuted and the winning routes move
// to earlier, different positions, including the first route. The walk still
// stops at the first surviving route in order, settles exactly once for it and
// carries the original input on every attempt.
func TestAutoSurvivorWalk_RenamedFixturesSwappedWinners(t *testing.T) {
	prefix := "renamed-" + uuid.NewString()
	spread := []string{providers.ProviderFireworks, providers.ProviderOpenRouter, providers.ProviderDeepInfra}
	fixture := defaultSurvivorWalkFixture()
	fixture.modelID = func(i int) string { return fmt.Sprintf("%s/fixture-%02d", prefix, i) }
	fixture.providerFor = func(i int) string {
		if i == 0 {
			return providers.ProviderTogether
		}
		return spread[i%len(spread)]
	}
	h := newSurvivorWalkHarnessWith(t, fixture)
	for i, model := range h.models {
		require.True(t, strings.HasPrefix(model, prefix+"/"), "route %d keeps the renamed ID: %s", i, model)
		require.NotContains(t, model, "gen230", "no default fixture name may survive the rename")
	}
	require.Equal(t, providers.ProviderTogether, h.providersFor[0], "the primary provider is permuted too")
	for i := range h.models {
		require.NotEqual(t, defaultSurvivorWalkFixture().providerFor(i), h.providersFor[i],
			"the provider assignment at route %d is permuted", i)
	}

	// The winning positions move on every turn; the last turn serves route 0
	// with a single attempt, so nothing assumes a tail-position or named winner.
	turns := []struct {
		survivors []int
		served    int
		debits    int
	}{
		{survivors: []int{3, 9, 15}, served: 3, debits: 1},
		{survivors: []int{1, 12, 20}, served: 1, debits: 2},
		{survivors: []int{0, 7, 22}, served: 0, debits: 3},
	}
	for _, tc := range turns {
		h.setSurvivors(tc.survivors...)
		turn := h.runTurn()
		h.assertServed(t, turn, tc.served, tc.debits)
		h.assertWalkStoppedAt(t, turn, tc.served)
	}
}

// assertWalkStoppedAt pins the attempt budget of an index-ordered walk: every
// route before the first survivor is refused within its per-route budget, the
// survivor is tried once and no later route is asked.
func (h *survivorWalkHarness) assertWalkStoppedAt(t *testing.T, turn survivorWalkTurn, served int) {
	t.Helper()
	counts := turn.counts()
	for i := range h.models {
		if i == served {
			require.Equal(t, 1, counts[h.models[i]], "the serving route is tried once")
			continue
		}
		if i > served {
			require.Zero(t, counts[h.models[i]], "route %s after the winner must never be asked", h.models[i])
			continue
		}
		want := 1 + dispatch.MaxSameBindingRetries
		if kind := i % len(survivorWalkFailureKinds()); kind == 0 || kind == 3 {
			want = 1
		}
		require.Equal(t, want, counts[h.models[i]], "attempts on failing route %s before the winner", h.models[i])
	}
}
