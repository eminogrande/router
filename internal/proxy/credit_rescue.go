package proxy

import (
	"context"
	"errors"
	"maps"
	"syscall"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

func (p rescueRoutingPort) AutoRescue(ctx context.Context, strategy router.Strategy, req router.Request, failed router.Decision, siblings []router.Decision) []router.Decision {
	if !automaticRetry(ctx, req, failed) {
		return siblings
	}
	remaining := p.s.keyedProvidersExcluding(p.s.excludedProvidersForRequest(ctx))
	maps.DeleteFunc(remaining, func(provider string, _ struct{}) bool {
		_, enabled := req.EnabledProviders[provider]
		return !enabled || provider == failed.Provider || requestcontext.TurnCreditBlocked(ctx, provider)
	})
	if len(remaining) == 0 {
		return nil
	}
	req.EnabledProviders = remaining
	req.Candidates.ExcludedModels = candidates.ExcludingModel(req.Candidates.ExcludedModels, failed.Model)
	req.Candidates.ExcludedModels = candidates.MergeExcludedModels(req.Candidates.ExcludedModels, p.s.rescueExcludedModels(ctx))
	eligible := catalog.AutoRecoveryModels(remaining)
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
	if len(siblings) == 1 && rescueTargetAllowed(ctx, req, siblings[0]) {
		return siblings
	}
	next, err := p.s.routeFor(ctx, strategy, req)
	if err != nil {
		if len(siblings) == 0 || ctx.Err() != nil || !transientRepickFailure(err) {
			return nil
		}
		next, _ = router.EligibleRankedFallback(req, failed, func(model string) bool {
			return catalog.PermittedBy(req.ProductEligibility, model)
		})
	}
	if len(siblings) == 0 && failed.Metadata == nil && automaticRetry(ctx, req, next) {
		siblings = p.s.siblingFailoverDecisions(ctx, next, 0, 0, 0)
	}
	targets := make([]router.Decision, 0, len(siblings)+1)
	var promoted string
	if rescueTargetAllowed(ctx, req, next) {
		targets = append(targets, next)
		promoted = next.Model
	} else if err == nil {
		return nil
	}
	for _, sibling := range siblings {
		if sibling.Model != promoted && rescueTargetAllowed(ctx, req, sibling) {
			targets = append(targets, sibling)
		}
	}
	return targets
}

func transientRepickFailure(err error) bool {
	if errors.Is(err, context.Canceled) || policy.IsPolicyRejection(err) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func automaticRetry(ctx context.Context, req router.Request, failed router.Decision) bool {
	_, pinned := router.HonouredPolicyPin(ctx)
	md := failed.Metadata
	if pinned || md != nil && (md.RosterFailover || len(md.RescueModels) > 0 || md.PolicyPinHonoured) {
		return false
	}
	return (req.RequestedModel == "" || req.RequestedModel == router.ModelAutomaticAlias || router.IsRoutingModel(req.RequestedModel)) &&
		req.ForceModel == "" && req.ForceCluster == "" && !failed.UserForcedModel() && requestcontext.ChatSponsor(ctx) == nil &&
		len(req.GatewayProviders) == 0 && len(credentials.ExternalKeysFromContext(ctx)) == 0 &&
		credentials.CredentialsFromContext(ctx) == nil
}

func rescueTargetAllowed(ctx context.Context, req router.Request, next router.Decision) bool {
	_, enabled := req.EnabledProviders[next.Provider]
	_, excluded := req.Candidates.HardFilterViolation(next.Model)
	binding, known := catalog.BindingFor(next.Model, next.Provider)
	source, _ := catalog.SourceFor(next.Model)
	return enabled && !excluded && known && binding.AllowsAutoRecovery(source) && binding.AcceptsImageCount(req.ImageCount) &&
		!paidFallbackForbiddenForModelOnProvider(ctx, next.Provider, next.Model)
}
