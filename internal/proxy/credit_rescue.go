package proxy

import (
	"context"
	"errors"
	"maps"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
)

func (p rescueRoutingPort) CreditRescue(ctx context.Context, strategy router.Strategy, req router.Request, failed router.Decision, siblings []router.Decision) []router.Decision {
	if !automaticCreditRetry(ctx, req, failed) {
		return siblings
	}
	remaining := p.s.keyedProvidersExcluding(p.s.excludedProvidersForRequest(ctx))
	maps.DeleteFunc(remaining, func(provider string, _ struct{}) bool {
		_, enabled := req.EnabledProviders[provider]
		return !enabled || requestcontext.TurnCreditBlocked(ctx, provider)
	})
	if len(remaining) == 0 {
		return nil
	}
	req.EnabledProviders = remaining
	req.Candidates.ExcludedModels = candidates.ExcludingModel(req.Candidates.ExcludedModels, failed.Model)
	req.Candidates.ExcludedModels = candidates.MergeExcludedModels(req.Candidates.ExcludedModels, p.s.rescueExcludedModels(ctx))
	eligible := candidates.ModelSet(catalog.IDsWithSource(catalog.SourceOpenSource))
	if len(siblings) > 0 {
		models := make(map[string]struct{}, len(siblings))
		for _, sibling := range siblings {
			models[sibling.Model] = struct{}{}
		}
		eligible = candidates.IntersectAllowed(eligible, models)
	}
	maps.DeleteFunc(eligible, func(model string, _ struct{}) bool {
		_, excluded := req.Candidates.HardFilterViolation(model)
		return excluded || req.Candidates.AutomaticallyExcludes(model) || !catalog.PermittedBy(req.ProductEligibility, model)
	})
	req.Candidates.AllowedModels = eligible
	if len(eligible) == 0 {
		return nil
	}
	if len(siblings) == 1 && creditTargetAllowed(ctx, req, siblings[0]) {
		return siblings
	}
	next, err := p.s.routeFor(ctx, strategy, req)
	if err != nil {
		if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) || len(siblings) == 0 {
			return nil
		}
		next, _ = router.EligibleRankedFallback(req, failed, func(model string) bool {
			return catalog.PermittedBy(req.ProductEligibility, model)
		})
	}
	if !creditTargetAllowed(ctx, req, next) {
		return nil
	}
	return []router.Decision{next}
}

func automaticCreditRetry(ctx context.Context, req router.Request, failed router.Decision) bool {
	_, pinned := router.HonouredPolicyPin(ctx)
	md := failed.Metadata
	if pinned || md != nil && (md.RosterFailover || len(md.RescueModels) > 0 || md.PolicyPinHonoured) {
		return false
	}
	return (req.RequestedModel == "" || req.RequestedModel == router.ModelAutomaticAlias || router.IsRoutingModel(req.RequestedModel)) &&
		req.ForceModel == "" && req.ForceCluster == "" && !failed.UserForcedModel() && requestcontext.ChatSponsor(ctx) == nil &&
		len(req.GatewayProviders) == 0 && len(credentials.ExternalKeysFromContext(ctx)) == 0 &&
		requestcontext.TurnCreditBlocked(ctx, failed.Provider)
}

func creditTargetAllowed(ctx context.Context, req router.Request, next router.Decision) bool {
	_, enabled := req.EnabledProviders[next.Provider]
	_, excluded := req.Candidates.HardFilterViolation(next.Model)
	binding, known := catalog.BindingFor(next.Model, next.Provider)
	return enabled && !excluded && known && !binding.ForceModelOnly && binding.AcceptsImageCount(req.ImageCount) &&
		!paidFallbackForbiddenForModelOnProvider(ctx, next.Provider, next.Model)
}
