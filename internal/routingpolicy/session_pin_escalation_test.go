package routingpolicy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/sessionpin"
)

func TestShouldEscalatePin(t *testing.T) {
	pin := sessionpin.Pin{Model: "model-a"}
	tests := []struct {
		name             string
		pinFound         bool
		toolErrors       int
		explicitOverride bool
		want             EscalationDecision
	}{
		{name: "no pin", toolErrors: 3, explicitOverride: true},
		{name: "warm pin", pinFound: true, toolErrors: 1},
		{name: "threshold", pinFound: true, toolErrors: ToolErrorEscalationThreshold, want: EscalationDecision{Escalate: true, Reason: ToolErrorEscalation}},
		{name: "explicit override", pinFound: true, explicitOverride: true, want: EscalationDecision{Escalate: true, Reason: ExplicitOverrideEscalation}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, ShouldEscalatePin(pin, test.pinFound, test.toolErrors, test.explicitOverride))
		})
	}
}

type nonHMMOwnership struct{}

func (nonHMMOwnership) Owns(router.Strategy) bool       { return false }
func (nonHMMOwnership) IsDecision(router.Decision) bool { return false }

type recordingScorer struct {
	calls    int
	decision router.Decision
}

func (s *recordingScorer) Route(context.Context, router.Request) (router.Decision, error) {
	s.calls++
	return s.decision, nil
}

func TestSessionTurnRepeatedToolErrorsBypassPinReuse(t *testing.T) {
	pin := sessionpin.Pin{Model: "pinned", Provider: "provider-a"}
	fresh := router.Decision{Model: "fresh", Provider: "provider-b"}
	scorer := &recordingScorer{decision: fresh}
	turn := SessionTurn{
		Request: router.Request{ConversationMessages: []router.ConversationMessage{
			{Role: "user", ToolResults: []router.ConversationToolResult{{IsError: true}}},
			{Role: "assistant", ToolCalls: []router.ConversationToolCall{{Name: "Read"}}},
			{Role: "user", ToolResults: []router.ConversationToolResult{{IsError: true}}},
		}},
		Pin:      pin,
		PinFound: true,
		Scorer:   scorer,
		Ports:    continuity.StrategyPorts{Ownership: nonHMMOwnership{}},
	}

	got, err := turn.Route(context.Background(), &TurnRoute{})

	require.NoError(t, err)
	assert.Equal(t, fresh, got.Decision)
	assert.False(t, got.StickyHit)
	assert.Equal(t, 1, scorer.calls)
}

func TestSessionTurnKeepsWarmPinBelowEscalationThreshold(t *testing.T) {
	pin := sessionpin.Pin{Model: "pinned", Provider: "provider-a"}
	scorer := &recordingScorer{decision: router.Decision{Model: "fresh"}}
	turn := SessionTurn{
		Request:  router.Request{ConversationMessages: []router.ConversationMessage{{Role: "user", Text: "continue"}}},
		Pin:      pin,
		PinFound: true,
		Scorer:   scorer,
		Ports:    continuity.StrategyPorts{Ownership: nonHMMOwnership{}},
	}

	got, err := turn.Route(context.Background(), &TurnRoute{})

	require.NoError(t, err)
	assert.Equal(t, pin.Decision(), got.Decision)
	assert.True(t, got.StickyHit)
	assert.Zero(t, scorer.calls)
}
