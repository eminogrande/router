package routingpolicy

import (
	"strings"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/sessionpin"
)

type Stage1Features struct {
	TokenCount            int  `json:"token_count"`
	HasToolSchemas        bool `json:"has_tool_schemas"`
	ConsecutiveToolErrors int  `json:"consecutive_tool_errors"`
	TurnDepth             int  `json:"turn_depth"`
	SessionPinFound       bool `json:"session_pin_found"`
}

type Stage1Verdict struct {
	Features   Stage1Features     `json:"features"`
	Escalation EscalationDecision `json:"escalation"`
}

func EvaluateStage1(req router.Request, pin sessionpin.Pin, pinFound bool) Stage1Verdict {
	turnDepth := pin.TurnCount
	if req.Session.PolicyTurnContext != nil {
		turnDepth = req.Session.PolicyTurnContext.SessionTurnCount
	}
	features := Stage1Features{
		TokenCount:            max(req.EstimatedInputTokens, 0),
		HasToolSchemas:        req.HasTools || len(req.Tools) > 0 || len(req.AvailableTools) > 0,
		ConsecutiveToolErrors: consecutiveToolErrors(req.ConversationMessages),
		TurnDepth:             max(turnDepth, 0),
		SessionPinFound:       pinFound,
	}
	return Stage1Verdict{
		Features:   features,
		Escalation: ShouldEscalatePin(pin, pinFound, features.ConsecutiveToolErrors, explicitPinOverride(req)),
	}
}

func consecutiveToolErrors(messages []router.ConversationMessage) int {
	count := 0
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		for j := len(message.ToolResults) - 1; j >= 0; j-- {
			if !message.ToolResults[j].IsError {
				return count
			}
			count++
		}
		if strings.EqualFold(message.Role, "user") && strings.TrimSpace(message.Text) != "" {
			break
		}
	}
	return count
}
