package continuity

import (
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/sessionpin"
)

func TemporaryRescue(pin sessionpin.Pin) bool {
	return TemporaryRescueReason(pin.Reason)
}

func TemporaryRescueReason(reason string) bool {
	switch reason {
	case sessionpin.ReasonRescueSiblingFailover, sessionpin.ReasonRescueEarlyStopRedo,
		sessionpin.ReasonRescueCyberRefusalRetry, sessionpin.ReasonRescueCyberRefusalRepin,
		candidates.PolicyDeadlineDefaultReason:
		return true
	default:
		return false
	}
}
