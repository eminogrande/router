package continuity

import (
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/sessionpin"
)

func TemporaryRescue(pin sessionpin.Pin) bool {
	switch pin.Reason {
	case sessionpin.ReasonRescueSiblingFailover, sessionpin.ReasonRescueEarlyStopRedo,
		sessionpin.ReasonRescueCyberRefusalRetry, sessionpin.ReasonRescueCyberRefusalRepin,
		candidates.PolicyDeadlineDefaultReason:
		return true
	default:
		return false
	}
}
