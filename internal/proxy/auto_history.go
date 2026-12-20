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

func (t turnServing) overflowHistory(ctx context.Context, req router.Request, route *routingpolicy.TurnRoute, estimate, reserve int, skip bool) (*translate.RequestEnvelope, int) {
	d := route.Decision
	_, admitted := req.Candidates.OverflowAdmittedModels[d.Model]
	if skip || !admitted || !autoHistory(req.RequestedModel) || req.DecisionOnly || route.TurnType == turntype.Compaction ||
		route.HardPinned || route.UserForced || route.CallerModelPassthrough || route.UsageBypass || req.ForceModel != "" || req.ForceCluster != "" ||
		t.s.lifecycle.Summarizer() == nil || ctx.Err() != nil {
		return t.env, estimate
	}
	gateways := cortexGatewayProvidersForRequest(ctx)
	if siblingFitsContext(gateways, d.Model, d.Provider, estimate, t.env.SignatureTokenSavings(), reserve) {
		return t.env, estimate
	}
	input, apply := t.env.OverflowHistory()
	if input == nil {
		return t.env, estimate
	}
	outcome, text := t.summary().Summarize(ctx, input, req, route.PinModel, d.Model)
	route.Handover = outcome
	compact := apply(text)
	if compact != nil {
		reduced := compact.ContextOverflowTokenEstimate()
		if reduced < estimate && siblingFitsContext(gateways, d.Model, d.Provider, reduced, compact.SignatureTokenSavings(), reserve) {
			route.ContextEstimate = reduced
			return compact, reduced
		}
	}
	route.Handover.FallbackToFullHistory = true
	return t.env, estimate
}
