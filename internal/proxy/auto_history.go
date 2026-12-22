package proxy

import (
	"context"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/translate"
)

func autoHistory(model string) bool {
	canonical := router.CanonicalRoutingModel(model)
	return model == router.ModelAutomaticAlias || canonical == router.ModelAutomatic || router.UsesAssignedProfile(canonical)
}

type rerouteAfterReduction func(ctx context.Context, reduced *translate.RequestEnvelope) (router.Decision, error)

func (t turnServing) overflowHistory(ctx context.Context, req router.Request, route *routingpolicy.TurnRoute, estimate, reserve int, skip bool, reroute rerouteAfterReduction) (*translate.RequestEnvelope, int, router.Decision) {
	d := route.Decision
	_, admitted := req.Candidates.OverflowAdmittedModels[d.Model]
	if skip || !admitted || !autoHistory(req.RequestedModel) || req.DecisionOnly || route.TurnType == turntype.Compaction ||
		route.HardPinned || route.UserForced || route.CallerModelPassthrough || route.UsageBypass || req.ForceModel != "" || req.ForceCluster != "" ||
		t.s.lifecycle.Summarizer() == nil || ctx.Err() != nil {
		return t.env, estimate, d
	}
	gateways := cortexGatewayProvidersForRequest(ctx)
	if siblingFitsContext(gateways, d.Model, d.Provider, estimate, t.env.SignatureTokenSavings(), reserve) {
		return t.env, estimate, d
	}
	outcome, compact := t.summary().Reduce(ctx, t.env, req, route.PinModel, d.Model)
	route.Handover = outcome
	if compact == nil {
		route.Handover.FallbackToFullHistory = true
		return t.env, estimate, d
	}
	reduced := compact.ContextOverflowTokenEstimate()
	if reduced >= estimate {
		route.Handover.FallbackToFullHistory = true
		return t.env, estimate, d
	}
	decision, ok := t.rerouteReduced(ctx, reroute, gateways, d, compact, reduced, reserve)
	if !ok {
		route.Handover.FallbackToFullHistory = true
		return t.env, estimate, d
	}
	route.Decision = decision
	route.Fresh = decision
	route.ContextEstimate = reduced
	return compact, reduced, decision
}

func (t turnServing) rerouteReduced(ctx context.Context, reroute rerouteAfterReduction, gateways map[string]struct{}, original router.Decision, reduced *translate.RequestEnvelope, estimate, reserve int) (router.Decision, bool) {
	sigSavings := reduced.SignatureTokenSavings()
	if reroute != nil {
		decision, err := reroute(ctx, reduced)
		if err == nil && decision.Model != "" {
			if siblingFitsContext(gateways, decision.Model, decision.Provider, estimate, sigSavings, reserve) {
				return decision, true
			}
			if fitted, ok := fittingCandidate(gateways, decision, estimate, sigSavings, reserve); ok {
				return fitted, true
			}
		}
	}
	if siblingFitsContext(gateways, original.Model, original.Provider, estimate, sigSavings, reserve) {
		return original, true
	}
	return router.Decision{}, false
}

func fittingCandidate(gateways map[string]struct{}, decision router.Decision, estimate, sigSavings, reserve int) (router.Decision, bool) {
	if decision.Metadata == nil {
		return router.Decision{}, false
	}
	for _, model := range decision.Metadata.CandidateModels {
		provider := decision.Metadata.CandidateProviders[model]
		if !siblingFitsContext(gateways, model, provider, estimate, sigSavings, reserve) {
			continue
		}
		fresh := decision
		fresh.Model = model
		fresh.Provider = provider
		return fresh, true
	}
	return router.Decision{}, false
}
