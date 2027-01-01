package proxy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/router"
)

func authoritativeHoldTurn() (router.Request, dispatch.RescueTurn, router.Decision) {
	return router.Request{RequestedModel: router.ModelAutomaticAlias},
		dispatch.RescueTurn{AuthoritativePerTurn: true},
		router.Decision{Model: "meta/muse-spark-open", Provider: "together"}
}

func TestAuthoritativeTurnHoldsWithoutArmingAutoRecovery(t *testing.T) {
	req, turn, decision := authoritativeHoldTurn()

	assert.False(t, canRetryAutoTurn(context.Background(), req, turn, decision, false),
		"an authoritative turn must not arm the auto recovery that adds routes")
	assert.True(t, canHoldAutoTurn(context.Background(), req, turn, decision, false),
		"an authoritative turn must wait out a transient failure and repeat its own walk")

	chain := &dispatch.RescueChain{Request: &req, RouteRes: turn, Decision: decision}
	armAutoRecovery(context.Background(), &Service{}, chain, false)
	assert.Nil(t, chain.Auto, "the authoritative hold must leave the auto recovery disarmed")
	assert.Nil(t, chain.SiblingReady)
}

func TestAuthoritativeHoldKeepsEveryOtherGateClosed(t *testing.T) {
	req, turn, decision := authoritativeHoldTurn()

	for name, mutate := range map[string]func(*dispatch.RescueTurn){
		"hard_pinned":           func(t *dispatch.RescueTurn) { t.HardPinned = true },
		"usage_bypass":          func(t *dispatch.RescueTurn) { t.UsageBypass = true },
		"caller_model_passthru": func(t *dispatch.RescueTurn) { t.CallerModelPassthrough = true },
	} {
		t.Run(name, func(t *testing.T) {
			blocked := turn
			mutate(&blocked)
			assert.False(t, canHoldAutoTurn(context.Background(), req, blocked, decision, false))
		})
	}

	t.Run("user_forced", func(t *testing.T) {
		assert.False(t, canHoldAutoTurn(context.Background(), req, turn, decision, true))
	})
	t.Run("explicit_model", func(t *testing.T) {
		explicit := req
		explicit.RequestedModel = "meta/muse-spark-open"
		assert.False(t, canHoldAutoTurn(context.Background(), explicit, turn, decision, false))
	})
}
