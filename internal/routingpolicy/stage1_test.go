package routingpolicy

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/sessionpin"
)

func TestEvaluateStage1IsDeterministic(t *testing.T) {
	req := router.Request{
		EstimatedInputTokens: 1234,
		Tools:                []router.ToolDescriptor{{Name: "Read"}},
		ConversationMessages: []router.ConversationMessage{
			{Role: "user", Text: "fix the failure"},
			{Role: "assistant", ToolCalls: []router.ConversationToolCall{{Name: "Read"}}},
			{Role: "user", ToolResults: []router.ConversationToolResult{{IsError: true}}},
			{Role: "assistant", ToolCalls: []router.ConversationToolCall{{Name: "Read"}}},
			{Role: "user", ToolResults: []router.ConversationToolResult{{IsError: true}}},
		},
		Session: router.SessionView{PolicyTurnContext: &router.PolicyTurnContext{SessionTurnCount: 3}},
	}
	pin := sessionpin.Pin{Model: "model-a", TurnCount: 2}

	first := EvaluateStage1(req, pin, true)
	second := EvaluateStage1(req, pin, true)

	assert.Equal(t, first, second)
	assert.Equal(t, Stage1Features{
		TokenCount:            1234,
		HasToolSchemas:        true,
		ConsecutiveToolErrors: 2,
		TurnDepth:             3,
		SessionPinFound:       true,
	}, first.Features)
	assert.Equal(t, EscalationDecision{Escalate: true, Reason: ToolErrorEscalation}, first.Escalation)
}

func TestEvaluateStage1SuccessResetsToolErrorRun(t *testing.T) {
	req := router.Request{
		ConversationMessages: []router.ConversationMessage{
			{Role: "user", ToolResults: []router.ConversationToolResult{{IsError: true}}},
			{Role: "user", ToolResults: []router.ConversationToolResult{{IsError: false}}},
		},
	}

	verdict := EvaluateStage1(req, sessionpin.Pin{Model: "model-a", TurnCount: 4}, true)

	assert.Zero(t, verdict.Features.ConsecutiveToolErrors)
	assert.Equal(t, 4, verdict.Features.TurnDepth)
	assert.False(t, verdict.Escalation.Escalate)
}

func TestEvaluateStage1DetectsExplicitOverride(t *testing.T) {
	verdict := EvaluateStage1(router.Request{ForceCluster: "quality"}, sessionpin.Pin{Model: "model-a"}, true)

	assert.Equal(t, EscalationDecision{Escalate: true, Reason: ExplicitOverrideEscalation}, verdict.Escalation)
}
