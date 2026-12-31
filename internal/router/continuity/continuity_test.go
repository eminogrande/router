package continuity_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/planner"
)

func pinned() router.SessionView {
	return router.SessionView{Pin: router.SessionPin{Found: true, Provider: "anthropic", Model: "claude-sonnet-4-5"}}
}

func TestToolResultStickyRequiresEligiblePinAndToolResult(t *testing.T) {
	turn := continuity.Turn{IsToolResult: true}
	assert.True(t, continuity.ToolResultSticky(pinned(), turn, continuity.Config{}))
	assert.False(t, continuity.ToolResultSticky(pinned(), turn, continuity.Config{ScoreToolResultTurns: true}))
	assert.False(t, continuity.ToolResultSticky(router.SessionView{}, turn, continuity.Config{}))
	assert.False(t, continuity.ToolResultSticky(pinned(), continuity.Turn{}, continuity.Config{}))
	assert.False(t, continuity.ToolResultSticky(pinned(), continuity.Turn{IsToolResult: true, Escalated: true}, continuity.Config{}))
	assert.False(t, continuity.ToolResultSticky(pinned(), continuity.Turn{IsToolResult: true, AuthoritativePerTurn: true}, continuity.Config{}))
}

func TestCanReusePinOnlyWhenPlannerDisabled(t *testing.T) {
	assert.True(t, continuity.CanReusePin(pinned(), continuity.Turn{}, continuity.Config{}))
	assert.False(t, continuity.CanReusePin(pinned(), continuity.Turn{}, continuity.Config{PlannerEnabled: true}))
	assert.False(t, continuity.CanReusePin(router.SessionView{}, continuity.Turn{}, continuity.Config{}))
	assert.False(t, continuity.CanReusePin(pinned(), continuity.Turn{Escalated: true}, continuity.Config{}))
	assert.False(t, continuity.CanReusePin(pinned(), continuity.Turn{AuthoritativePerTurn: true}, continuity.Config{}))
}

// A rescue-born pin is a soft choice even when the planner is disabled: the
// next Auto turn must re-run the scorer instead of reusing the fallback.
func TestCanReusePinRechecksATemporaryRescuePin(t *testing.T) {
	for _, reason := range []string{
		"sibling_failover",
		"early-stop-redo",
		"cyber-refusal-retry",
		"cyber-refusal-repin",
		"policy_deadline_default_model",
	} {
		t.Run(reason, func(t *testing.T) {
			assert.False(t, continuity.CanReusePin(rescueSession(reason), continuity.Turn{}, continuity.Config{}))
		})
	}
	assert.True(t, continuity.CanReusePin(pinned(), continuity.Turn{}, continuity.Config{}), "an ordinary pin still sticks")
}

func TestPlanIgnoresUnfoundPin(t *testing.T) {
	session := router.SessionView{Pin: router.SessionPin{Model: "claude-sonnet-4-5", LastTurnEndedAt: time.Now()}}
	got := continuity.Plan(session, router.Decision{Model: "claude-sonnet-4-5"}, continuity.PlanInputs{PinCacheCold: true}, planner.EVConfig{})
	assert.Equal(t, planner.OutcomeSwitch, got.Outcome)
	assert.Equal(t, planner.ReasonNoPin, got.Reason)
}

func TestPlanStaysOnSameModel(t *testing.T) {
	got := continuity.Plan(pinned(), router.Decision{Model: "claude-sonnet-4-5"}, continuity.PlanInputs{}, planner.EVConfig{})
	assert.Equal(t, planner.OutcomeStay, got.Outcome)
	assert.Equal(t, planner.ReasonSameModel, got.Reason)
}

func plannedSession(outputTokens int) router.SessionView {
	return router.SessionView{Pin: router.SessionPin{
		Found:            true,
		Provider:         providers.ProviderAnthropic,
		Model:            "claude-opus-4-7",
		LastTurnEndedAt:  time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC),
		LastOutputTokens: outputTokens,
	}}
}

var (
	haikuFresh      = router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-haiku-4-5"}
	availableModels = map[string]struct{}{"claude-opus-4-7": {}, "claude-haiku-4-5": {}}
)

func TestPlanPricesThePinAtItsNamedProvider(t *testing.T) {
	got := continuity.Plan(plannedSession(0), haikuFresh, continuity.PlanInputs{AvailableModels: availableModels}, planner.EVConfig{ExpectedRemainingTurns: 1})
	require.True(t, got.ShadowComputed)
	assert.False(t, got.PinPriceFallback)
}

func TestPlanForwardsTheInputTokenEstimate(t *testing.T) {
	in := continuity.PlanInputs{EstimatedInputTokens: 100_000, PinCacheCold: true, AvailableModels: availableModels}
	got := continuity.Plan(plannedSession(0), haikuFresh, in, planner.EVConfig{ExpectedRemainingTurns: 1})
	assert.InDelta(t, 0.4, got.ExpectedSavingsUSD, 1e-9)
}

func TestPlanCountsThePinsPriorOutputTokens(t *testing.T) {
	cfg := planner.EVConfig{ExpectedRemainingTurns: 1, CorrectedEconomics: true}
	in := continuity.PlanInputs{CachePrefixKnown: true, AvailableModels: availableModels}
	assert.InDelta(t, 20.0, continuity.Plan(plannedSession(1_000_000), haikuFresh, in, cfg).ExpectedSavingsUSD, 1e-9)
	assert.InDelta(t, 0.0, continuity.Plan(plannedSession(0), haikuFresh, in, cfg).ExpectedSavingsUSD, 1e-9)
}

func TestPlanForwardsTheCacheablePrefix(t *testing.T) {
	cfg := planner.EVConfig{ExpectedRemainingTurns: 1, CorrectedEconomics: true}
	in := continuity.PlanInputs{EstimatedInputTokens: 100_000, CacheablePrefixTokens: 50_000, CachePrefixKnown: true, AvailableModels: availableModels}
	assert.InDelta(t, 0.22, continuity.Plan(plannedSession(0), haikuFresh, in, cfg).ExpectedSavingsUSD, 1e-9)
}

func TestPlanPassesTheColdPinFlagForAFoundPin(t *testing.T) {
	cfg := planner.EVConfig{ExpectedRemainingTurns: 1}
	in := continuity.PlanInputs{EstimatedInputTokens: 100_000, AvailableModels: availableModels}
	warm := continuity.Plan(plannedSession(0), haikuFresh, in, cfg)
	in.PinCacheCold = true
	cold := continuity.Plan(plannedSession(0), haikuFresh, in, cfg)
	assert.False(t, warm.PinCacheCold)
	assert.True(t, cold.PinCacheCold)
	assert.Greater(t, warm.EvictionCostUSD, 0.0)
	assert.Zero(t, cold.EvictionCostUSD)
}

func TestPlanForwardsAvailableModels(t *testing.T) {
	in := continuity.PlanInputs{AvailableModels: map[string]struct{}{"claude-haiku-4-5": {}}}
	got := continuity.Plan(plannedSession(0), haikuFresh, in, planner.EVConfig{})
	assert.Equal(t, planner.ReasonPinModelMissing, got.Reason)
}

func rescueSession(reason string) router.SessionView {
	return router.SessionView{Pin: router.SessionPin{
		Found:           true,
		Provider:        providers.ProviderAnthropic,
		Model:           "claude-opus-4-7",
		Reason:          reason,
		LastTurnEndedAt: time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC),
	}}
}

func TestPlanSwitchesOutOfATemporaryRescuePin(t *testing.T) {
	for _, reason := range []string{
		"sibling_failover",
		"early-stop-redo",
		"cyber-refusal-retry",
		"cyber-refusal-repin",
		"policy_deadline_default_model",
	} {
		t.Run(reason, func(t *testing.T) {
			got := continuity.Plan(rescueSession(reason), haikuFresh, continuity.PlanInputs{AvailableModels: availableModels}, planner.EVConfig{})
			assert.Equal(t, planner.OutcomeSwitch, got.Outcome)
			assert.Equal(t, planner.ReasonRescueRecovery, got.Reason)
		})
	}
}

func TestPlanKeepsATemporaryRescuePinWhenTheFreshPickMatches(t *testing.T) {
	got := continuity.Plan(rescueSession("sibling_failover"), router.Decision{Model: "claude-opus-4-7"}, continuity.PlanInputs{}, planner.EVConfig{})
	assert.Equal(t, planner.OutcomeStay, got.Outcome)
	assert.Equal(t, planner.ReasonSameModel, got.Reason)
}

// Same model, recovered endpoint: the scorer's fresh provider wins over the
// rescue pin's provider, so a same-model rescue is not sticky either.
func TestPlanSwitchesATemporaryRescuePinToTheRecoveredProvider(t *testing.T) {
	got := continuity.Plan(rescueSession("sibling_failover"),
		router.Decision{Provider: providers.ProviderOpenRouter, Model: "claude-opus-4-7"},
		continuity.PlanInputs{}, planner.EVConfig{})
	assert.Equal(t, planner.OutcomeSwitch, got.Outcome)
	assert.Equal(t, planner.ReasonRescueRecovery, got.Reason)
}

func TestPlanKeepsATemporaryRescuePinOnTheSameProvider(t *testing.T) {
	got := continuity.Plan(rescueSession("sibling_failover"),
		router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-opus-4-7"},
		continuity.PlanInputs{}, planner.EVConfig{})
	assert.Equal(t, planner.OutcomeStay, got.Outcome)
	assert.Equal(t, planner.ReasonSameModel, got.Reason)
}

func TestPlanDoesNotRescueANormalPin(t *testing.T) {
	got := continuity.Plan(rescueSession("auto"), haikuFresh, continuity.PlanInputs{AvailableModels: availableModels}, planner.EVConfig{})
	assert.NotEqual(t, planner.ReasonRescueRecovery, got.Reason)
	assert.Equal(t, planner.OutcomeStay, got.Outcome)
}

func TestPlanFallsThroughToTheRankingWhenFreshModelIsEmpty(t *testing.T) {
	got := continuity.Plan(rescueSession("sibling_failover"), router.Decision{}, continuity.PlanInputs{}, planner.EVConfig{})
	assert.Equal(t, planner.OutcomeStay, got.Outcome)
}
