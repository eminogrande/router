package routingpolicy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/sessionpin"
)

type rescueRoutePinKey struct {
	key  [sessionpin.SessionKeyLen]byte
	role string
}

type rescueRoutePinStore struct {
	sessionpin.Store
	pins map[rescueRoutePinKey]sessionpin.Pin
}

func newRescueRoutePinStore() *rescueRoutePinStore {
	return &rescueRoutePinStore{pins: map[rescueRoutePinKey]sessionpin.Pin{}}
}

func (s *rescueRoutePinStore) Get(_ context.Context, key [sessionpin.SessionKeyLen]byte, role string) (sessionpin.Pin, bool, error) {
	pin, ok := s.pins[rescueRoutePinKey{key: key, role: role}]
	return pin, ok, nil
}

func (s *rescueRoutePinStore) Upsert(_ context.Context, pin sessionpin.Pin) error {
	s.pins[rescueRoutePinKey{key: pin.SessionKey, role: pin.Role}] = pin
	return nil
}

type rescueRouteScorer struct {
	decision router.Decision
	err      error
	calls    int
}

func (s *rescueRouteScorer) Route(context.Context, router.Request) (router.Decision, error) {
	s.calls++
	return s.decision, s.err
}

type rescueRouteOwnership struct{}

func (rescueRouteOwnership) Owns(router.Strategy) bool       { return false }
func (rescueRouteOwnership) IsDecision(router.Decision) bool { return false }

type rescueRouteServing struct{ SessionServing }

func (rescueRouteServing) TryServeScorerFallback(context.Context, *TurnRoute, error, router.Request) bool {
	return false
}

func rescueRouteTurn(t *testing.T, pin sessionpin.Pin, scorer *rescueRouteScorer) (TurnRoute, *rescueRoutePinStore, [sessionpin.SessionKeyLen]byte) {
	t.Helper()
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	store := newRescueRoutePinStore()
	key := [sessionpin.SessionKeyLen]byte{7}
	turn := SessionTurn{
		Strategy:       router.Strategy("hmm"),
		Request:        router.Request{RequestedModel: "auto"},
		Pin:            pin,
		PinFound:       true,
		Pins:           NewSessionPins(store, func() time.Time { return now }, router.Strategy("hmm")),
		InstallationID: uuid.New(),
		Ports:          continuity.StrategyPorts{Ownership: rescueRouteOwnership{}},
		Scorer:         scorer,
		Settings:       SessionSettings{PlannerEnabled: false},
		Serving:        rescueRouteServing{},
		Now:            func() time.Time { return now },
	}
	res, err := turn.Route(context.Background(), &TurnRoute{SessionKey: key, PinRole: sessionpin.DefaultRole})
	require.NoError(t, err)
	return res, store, key
}

func rescueRoutePin(reason string) sessionpin.Pin {
	return sessionpin.Pin{
		Provider: "anthropic",
		Model:    "claude-opus-4-7",
		Reason:   reason,
		Strategy: router.Strategy("hmm"),
	}
}

// With the planner disabled a rescue-born pin is still a soft choice: the
// scorer runs once and its fresh pick is served and pinned.
func TestSessionTurnRechecksARescuePinWithPlannerDisabled(t *testing.T) {
	scorer := &rescueRouteScorer{decision: router.Decision{Provider: "anthropic", Model: "claude-haiku-4-5", Reason: "auto"}}

	res, store, key := rescueRouteTurn(t, rescueRoutePin(sessionpin.ReasonRescueSiblingFailover), scorer)

	assert.Equal(t, 1, scorer.calls, "the rescue pin must not be reused blindly")
	assert.Equal(t, "claude-haiku-4-5", res.Decision.Model)
	assert.False(t, res.StickyHit)
	written := store.pins[rescueRoutePinKey{key: key, role: sessionpin.DefaultRole}]
	assert.Equal(t, "claude-haiku-4-5", written.Model)
	assert.Equal(t, "auto", written.Reason, "the soft choice is consumed by the fresh reason")
}

// The recheck must never cost a turn: a scorer outage keeps the rescue pin.
func TestSessionTurnKeepsARescuePinWhenTheRecheckCannotScore(t *testing.T) {
	scorer := &rescueRouteScorer{err: errors.New("scorer unavailable")}

	res, _, _ := rescueRouteTurn(t, rescueRoutePin(sessionpin.ReasonRescueSiblingFailover), scorer)

	assert.Equal(t, 1, scorer.calls)
	assert.Equal(t, "claude-opus-4-7", res.Decision.Model)
	assert.Equal(t, "postgres_rescue_scorer_unavailable", res.PinTier)
	assert.True(t, res.StickyHit)
}

// An ordinary pin is untouched: planner-disabled sessions still reuse it
// without paying for a scorer call.
func TestSessionTurnStillReusesAnOrdinaryPinWithPlannerDisabled(t *testing.T) {
	scorer := &rescueRouteScorer{decision: router.Decision{Provider: "anthropic", Model: "claude-haiku-4-5", Reason: "auto"}}

	res, _, _ := rescueRouteTurn(t, rescueRoutePin("auto"), scorer)

	assert.Zero(t, scorer.calls)
	assert.Equal(t, "claude-opus-4-7", res.Decision.Model)
	assert.Equal(t, "postgres", res.PinTier)
	assert.True(t, res.StickyHit)
}
