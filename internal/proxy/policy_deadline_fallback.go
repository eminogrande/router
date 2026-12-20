package proxy

import (
	"context"
	"errors"
	"slices"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/sessionpin"
	"weave-os/router/internal/routingpolicy"
)

func servePolicyDeadlineFallback(ctx context.Context, s *Service, res *routingpolicy.TurnRoute, err error, req router.Request, sessionPins routingpolicy.SessionPins, pin *sessionpin.Pin) bool {
	unavailable := s.strategies[res.Strategy].unavailable
	if errors.Is(err, router.ErrStrategyUnavailable) || errors.Is(unavailable, router.ErrStrategyUnavailable) {
		if ctx.Err() != nil || !errors.Is(err, unavailable) {
			return false
		}
	}
	if _, pinned := router.HonouredPolicyPin(ctx); pinned || req.ForceModel != "" || req.ForceCluster != "" {
		return false
	}
	log := observability.FromContext(ctx)
	if pin != nil && candidates.PinEligible(*pin, req) && deadlineTargetAllowed(req, pin.Decision()) {
		decision := pin.Decision()
		decision.Reason = policyDeadlineFallbackReason
		res.Decision = decision
		res.StickyHit = true
		res.PinTier = policyDeadlineFallbackReason
		res.PolicyFallback = true
		log.Warn("policy sidecar missed its deadline; serving session pin",
			"err", err,
			"pin_model", pin.Model,
			"pin_provider", pin.Provider,
			"pin_policy_group", s.strategyPorts.Facts.PinStateOf(*pin).PolicyGroup,
			"requested_model", req.RequestedModel,
		)
		refreshed := decision
		refreshed.Reason = pin.Reason
		sessionPins.Refresh(ctx, res.InstallationID, res.SessionKey, *pin, res.PinRole, refreshed)
		return true
	}
	if decision, ok := candidates.PolicyDeadlineDefault(s.routing.Deadline().DefaultModel, req, s.engine.Clients().Names()); ok && deadlineTargetAllowed(req, decision) {
		res.Decision = decision
		res.PinTier = policyDeadlineFallbackReason
		res.PolicyFallback = true
		log.Warn("policy sidecar missed its deadline; no session pin, serving tier-3 default",
			"err", err,
			"default_model", decision.Model,
			"default_provider", decision.Provider,
			"requested_model", req.RequestedModel,
		)
		sessionPins.WriteNew(ctx, res.InstallationID, res.SessionKey, res.PinRole, decision)
		return true
	}
	return false
}

func deadlineTargetAllowed(req router.Request, decision router.Decision) bool {
	_, excluded := req.Candidates.HardFilterViolation(decision.Model)
	if excluded || req.Candidates.AutomaticallyExcludes(decision.Model) || !catalog.PermittedBy(req.ProductEligibility, decision.Model) {
		return false
	}
	if len(req.GatewayProviders) > 0 {
		_, gateway := req.GatewayProviders[decision.Provider]
		return gateway && slices.Contains(req.CustomBindings[decision.Model], decision.Provider)
	}
	return true
}

func pinIfFound(pin sessionpin.Pin, found bool) *sessionpin.Pin {
	if !found {
		return nil
	}
	return &pin
}
