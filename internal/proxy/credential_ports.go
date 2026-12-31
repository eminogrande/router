package proxy

import (
	"context"
	"time"

	"weave-os/router/internal/dispatch"
)

func wireCredentialPorts(s *Service) *Service {
	s.credentials.Clock = func() time.Time { return s.clock.Now() }
	if s.throttling.Entitlement == nil {
		s.throttling.Entitlement = dispatch.NewEntitlementCooldown(func() time.Time { return s.clock.Now() }, 0)
	}
	s.credentials.SubscriptionTransport = s.supportsSubscriptionTransport
	s.credentials.CallerPassthrough = func(ctx context.Context) bool {
		passthrough, _ := callerRoutingState(ctx)
		return passthrough
	}
	return s
}
