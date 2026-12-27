package dispatch

import (
	"context"
	"testing"

	"weave-os/router/internal/router"
)

type autoGateRouting struct {
	RescueRouting
	allowed bool
}

func (g autoGateRouting) AutoRescueAllowed(context.Context) bool { return g.allowed }

func TestArmAutoTargetsHonorsRoutingGate(t *testing.T) {
	c := &RescueChain{RescuePorts: RescuePorts{Routing: autoGateRouting{allowed: false}}}
	c.armAutoTargets(context.Background(), []router.Decision{{Model: "m"}})
	if len(c.SiblingDecisions) != 0 || c.SiblingViable {
		t.Fatalf("blocked auto targets armed: decisions=%d viable=%v", len(c.SiblingDecisions), c.SiblingViable)
	}
}
