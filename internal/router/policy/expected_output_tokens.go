package policy

import "weave-os/router/internal/router"

const DefaultExpectedOutputTokens = 512

func ExpectedOutputTokens(knobs *router.Overrides, turn *router.PolicyTurnContext, requestedMaxTokens int) int {
	if knobs != nil && knobs.ExpectedOutputTokens != nil {
		return *knobs.ExpectedOutputTokens
	}
	estimate := DefaultExpectedOutputTokens
	if turn != nil && turn.PriorOutputTokens != nil && *turn.PriorOutputTokens > 0 {
		estimate = *turn.PriorOutputTokens
	}
	if requestedMaxTokens > 0 {
		estimate = min(estimate, requestedMaxTokens)
	}
	return estimate
}

func routingKnobsWithExpectedOutputTokens(req router.Request) *router.Overrides {
	knobs := router.Overrides{}
	if req.RoutingKnobs != nil {
		knobs = *req.RoutingKnobs
	}
	estimate := ExpectedOutputTokens(req.RoutingKnobs, req.Session.PolicyTurnContext, req.RequestedMaxTokens)
	knobs.ExpectedOutputTokens = &estimate
	knobs.RequestedMaxTokens = req.RequestedMaxTokens
	return &knobs
}
