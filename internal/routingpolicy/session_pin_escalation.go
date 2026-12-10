package routingpolicy

import (
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/sessionpin"
)

const ToolErrorEscalationThreshold = 2

const (
	ToolErrorEscalation        = "repeated_tool_errors"
	ExplicitOverrideEscalation = "explicit_user_override"
)

type EscalationDecision struct {
	Escalate bool   `json:"escalate"`
	Reason   string `json:"reason,omitempty"`
}

func ShouldEscalatePin(pin sessionpin.Pin, pinFound bool, consecutiveToolErrors int, explicitOverride bool) EscalationDecision {
	if !pinFound || pin.Model == "" {
		return EscalationDecision{}
	}
	if explicitOverride {
		return EscalationDecision{Escalate: true, Reason: ExplicitOverrideEscalation}
	}
	if consecutiveToolErrors >= ToolErrorEscalationThreshold {
		return EscalationDecision{Escalate: true, Reason: ToolErrorEscalation}
	}
	return EscalationDecision{}
}

func explicitPinOverride(req router.Request) bool {
	return req.Escalation != nil || req.ForceModel != "" || req.ForceCluster != ""
}
