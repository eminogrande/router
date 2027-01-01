package proxy_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAutoSurvivorWalk_TwentyFailingRoutesThreeSurvivors pins the first
// acceptance of issue #230: with 20 failing routes and 3 working ones
// auto-routed, the rescue walk skips the failed attempts and finishes with
// exactly one complete answer and one settlement. The failing routes mix
// exhausted credits, throttling, unreachable endpoints, short context windows
// and empty replies, and every route is a generated, catalog-unknown zero-price
// ID. The three winners change on the next turn, then the pool narrows to one
// survivor and then to none, all on one service instance.
func TestAutoSurvivorWalk_TwentyFailingRoutesThreeSurvivors(t *testing.T) {
	h := newSurvivorWalkHarness(t)

	// Turn 1: 20 mixed failures, survivors 20/21/22 last in walk order, so all
	// 20 failures are consumed and survivor #1 serves.
	h.setSurvivors(20, 21, 22)
	turn := h.runTurn()
	h.assertServed(t, turn, 20, 1)
	h.assertMixedFailureRetryBudget(t, turn)
	counts := turn.counts()
	require.Zero(t, counts[h.models[21]], "survivor #2 is never asked once the walk is served")
	require.Zero(t, counts[h.models[22]], "survivor #3 is never asked once the walk is served")

	// Turn 2: the three winners change to a different three routes on the same
	// service. Route 5 was refused in turn 1 and answers now, so a route refused
	// earlier is usable again and the served route is a new winner.
	h.setSurvivors(5, 11, 17)
	turn = h.runTurn()
	require.NoError(t, turn.err, "a changed winning set must still serve on the same service")
	h.assertServed(t, turn, 5, 2)
	counts = turn.counts()
	for _, old := range []int{20, 21, 22} {
		require.NotEqual(t, h.models[old], turn.servedModel(),
			"the previous winner %s must not serve the changed turn", h.models[old])
	}
	require.Zero(t, counts[h.models[11]], "the second new winner is never asked once the walk is served")
	require.Zero(t, counts[h.models[17]], "the third new winner is never asked once the walk is served")

	// Turn 3: exactly one survivor, and it is the last route in walk order, so
	// every other route is refused first.
	h.setSurvivors(22)
	turn = h.runTurn()
	require.NoError(t, turn.err, "the sole survivor must serve")
	h.assertServed(t, turn, 22, 3)
	counts = turn.counts()
	for i := 0; i < survivorWalkRoutes-1; i++ {
		require.GreaterOrEqual(t, counts[h.models[i]], 1, "route %s must be refused before the sole survivor", h.models[i])
	}

	// Turn 4: no survivor. The turn errors with no answer bytes, every callable
	// route was tried, the walk stays bounded and no settlement is recorded.
	h.setSurvivors()
	h.assertAllDown(t, h.runTurn(), 3)
}
