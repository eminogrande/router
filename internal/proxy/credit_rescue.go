package proxy

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"syscall"

	"github.com/google/uuid"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

func (p rescueRoutingPort) customerRescueKeys(ctx context.Context, headers http.Header, reuse string) map[string]*requestcontext.Credentials {
	active := credentials.CredentialsFromContext(ctx)
	if !credentials.UnfundedKeyFunds(ctx, active) {
		return nil
	}
	byProvider := p.eligibleRescueKeys(ctx, headers)
	for provider, key := range byProvider {
		if key.ExternalKeyID != "" && key.ExternalKeyID == active.ExternalKeyID && provider != reuse {
			delete(byProvider, provider)
		}
	}
	return byProvider
}

func (p rescueRoutingPort) eligibleRescueKeys(ctx context.Context, headers http.Header) map[string]*requestcontext.Credentials {
	keys := credentials.ExternalKeysFromContext(ctx)
	if len(keys) == 0 ||
		len(credentials.GatewayProviders(keys)) > 0 || len(credentials.SubscriptionServableProviders(ctx, headers)) > 0 ||
		billing.SubscriptionOnlyFromContext(ctx) || credentials.SubscriptionAttemptOnly(ctx) {
		return nil
	}
	id := requestcontext.InstallationIDFromContext(ctx)
	if id == uuid.Nil {
		return nil
	}
	for _, key := range keys {
		if key.InstallationID != id.String() {
			return nil
		}
	}
	excluded := p.s.excludedProvidersForRequest(ctx)
	byProvider := credentials.BuildCredentialsMap(keys)
	for provider, key := range byProvider {
		_, disabled := excluded[provider]
		if disabled || !p.s.engine.Clients().Has(provider) || credentials.WeaveCreditsCannotFund(ctx, provider) ||
			!credentials.CustomerKeyFunded(key) {
			delete(byProvider, provider)
		}
	}
	return byProvider
}

func (p rescueRoutingPort) CustomerAutoRescue(ctx context.Context, strategy router.Strategy, req router.Request, failed router.Decision, headers http.Header, missingModel bool) []router.Decision {
	var reuse string
	if missingModel && providers.CustomProtocol(failed.Provider) != "" && slices.Contains(req.CustomBindings[failed.Model], failed.Provider) {
		reuse = failed.Provider
		req.CustomBindings = maps.Clone(req.CustomBindings)
		req.CustomBindings[failed.Model] = slices.DeleteFunc(slices.Clone(req.CustomBindings[failed.Model]), func(p string) bool { return p == reuse })
	}
	byProvider := p.customerRescueKeys(ctx, headers, reuse)
	if len(byProvider) == 0 {
		return nil
	}
	remaining := make(map[string]struct{}, len(byProvider))
	for provider := range byProvider {
		remaining[provider] = struct{}{}
	}
	req.Candidates.ExcludedModels = candidates.MergeExcludedModels(req.Candidates.ExcludedModels, customToolExcludedModels(ctx))
	if reuse == "" {
		delete(remaining, failed.Provider)
	}
	targets := p.repickAuto(ctx, strategy, req, failed, nil, remaining)
	targets = endpointAlternatives(ctx, req, targets, remaining)
	seen := map[string]bool{}
	return slices.DeleteFunc(targets, func(d router.Decision) bool {
		key := byProvider[d.Provider]
		if key == nil {
			return true
		}
		id := key.ExternalKeyID
		repeated := id != "" && seen[id]
		seen[id] = true
		return repeated
	})
}

func (p rescueRoutingPort) AutoRescue(ctx context.Context, strategy router.Strategy, req router.Request, failed router.Decision, siblings []router.Decision) []router.Decision {
	if len(credentials.ExternalKeysFromContext(ctx)) > 0 || credentials.CredentialsFromContext(ctx) != nil {
		return siblings
	}
	remaining := p.s.keyedProvidersExcluding(p.s.excludedProvidersForRequest(ctx))
	delete(remaining, failed.Provider)
	return p.repickAuto(ctx, strategy, req, failed, siblings, remaining)
}

func (p rescueRoutingPort) repickAuto(ctx context.Context, strategy router.Strategy, req router.Request, failed router.Decision, siblings []router.Decision, remaining map[string]struct{}) []router.Decision {
	if !automaticRetry(ctx, req, failed) {
		return siblings
	}
	maps.DeleteFunc(remaining, func(provider string, _ struct{}) bool {
		_, enabled := req.EnabledProviders[provider]
		return !enabled || requestcontext.TurnCreditBlocked(ctx, provider)
	})
	if len(remaining) == 0 {
		return nil
	}
	req.EnabledProviders = remaining
	if !hasCustomBackup(req, failed.Model) {
		req.Candidates.ExcludedModels = candidates.ExcludingModel(req.Candidates.ExcludedModels, failed.Model)
	}
	req.Candidates.ExcludedModels = candidates.MergeExcludedModels(req.Candidates.ExcludedModels, p.s.rescueExcludedModels(ctx))
	eligible := catalog.AutoRecoveryModels(remaining)
	catalog.AddEndpointModels(eligible, remaining, req.CustomBindings)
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
	siblings = p.rankedAutoSiblings(ctx, req, failed, next, siblings)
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

func (p rescueRoutingPort) rankedAutoSiblings(ctx context.Context, req router.Request, failed, next router.Decision, siblings []router.Decision) []router.Decision {
	if len(siblings) > 0 || next.Metadata == nil || !automaticRetry(ctx, req, next) {
		return siblings
	}
	if !credentials.ServedOnCustomerKey(ctx) {
		if failed.Metadata == nil {
			return p.s.siblingFailoverDecisions(ctx, next, 0, 0, 0)
		}
		return nil
	}
	for _, model := range siblingCandidateOrder(next.Metadata) {
		if model == next.Model {
			continue
		}
		preference := catalog.PreferredProviderFor(model, req.PreferredProvider, req.PlanProviders)
		provider, ok := siblingProvider(model, next.Metadata.CandidateProviders, req.EnabledProviders, req.ImageCount, preference)
		if ok {
			siblings = append(siblings, rescueDecisionFor(next, model, provider, ReasonSiblingFailover))
		}
	}
	return siblings
}

func transientRepickFailure(err error) bool {
	if errors.Is(err, context.Canceled) || policy.IsPolicyRejection(err) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func automaticRetry(ctx context.Context, req router.Request, failed router.Decision) bool {
	return !fixedRescueOrder(failed.Metadata) && automaticSibling(ctx, req, failed)
}

func fixedRescueOrder(md *router.RoutingMetadata) bool {
	return md != nil && (md.RosterFailover || len(md.RescueModels) > 0)
}

func automaticSibling(ctx context.Context, req router.Request, failed router.Decision) bool {
	_, pinned := router.HonouredPolicyPin(ctx)
	md := failed.Metadata
	if pinned || md != nil && md.PolicyPinHonoured {
		return false
	}
	return (req.RequestedModel == "" || req.RequestedModel == router.ModelAutomaticAlias || router.IsRoutingModel(req.RequestedModel)) &&
		req.ForceModel == "" && req.ForceCluster == "" && !failed.UserForcedModel() && requestcontext.ChatSponsor(ctx) == nil &&
		len(req.GatewayProviders) == 0
}

func rescueTargetAllowed(ctx context.Context, req router.Request, next router.Decision) bool {
	_, enabled := req.EnabledProviders[next.Provider]
	_, excluded := req.Candidates.HardFilterViolation(next.Model)
	if providers.CustomProtocol(next.Provider) != "" {
		return enabled && !excluded && slices.Contains(req.CustomBindings[next.Model], next.Provider) && catalog.PermittedBy(req.ProductEligibility, next.Model) && !paidFallbackForbiddenForModelOnProvider(ctx, next.Provider, next.Model)
	}
	binding, known := catalog.BindingFor(next.Model, next.Provider)
	source, _ := catalog.SourceFor(next.Model)
	return enabled && !excluded && known && binding.AllowsAutoRecovery(source) && binding.AcceptsImageCount(req.ImageCount) &&
		!paidFallbackForbiddenForModelOnProvider(ctx, next.Provider, next.Model)
}

func hasCustomBackup(req router.Request, model string) bool {
	for _, p := range req.CustomBindings[model] {
		if _, ok := req.EnabledProviders[p]; ok && providers.CustomProtocol(p) != "" {
			return true
		}
	}
	return false
}
