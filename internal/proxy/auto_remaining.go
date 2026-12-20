package proxy

import (
	"context"
	"maps"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
)

func (t *chatTurnDispatch) automaticChat(ctx context.Context) bool {
	turn, req := t.routeRes, t.routeRequest
	if req.RequestedModel != router.ModelAutomaticAlias && router.CanonicalRoutingModel(req.RequestedModel) != router.ModelAutomatic {
		return false
	}
	return !t.isResponsesWriter && !turn.StickyHit && !turn.HardPinned && !turn.UserForced && !turn.AuthoritativePerTurn && !turn.UsageBypass &&
		!turn.CallerModelPassthrough && !subscriptionStateModelsEnabled(ctx) && !billing.SubscriptionOnlyFromContext(ctx) &&
		automaticRetry(ctx, req, t.decision)
}

func (t *chatTurnDispatch) autoRecovery(ctx context.Context) *dispatch.AutoRecovery {
	if !t.automaticChat(ctx) || credentials.SubscriptionAttemptOnly(ctx) || len(credentials.SubscriptionServableProviders(ctx, t.r.Header)) != 0 {
		return nil
	}
	saved := credentials.ServedOnCustomerKey(ctx)
	if !t.s.siblingRescueAllowed(ctx, saved) || !saved && (credentials.CredentialsFromContext(ctx) != nil || len(credentials.ExternalKeysFromContext(ctx)) > 0) {
		return nil
	}
	return &dispatch.AutoRecovery{
		SavedKeys: saved,
		Allowed:   t.authorizedChatSibling,
		More:      t.remainingChatRoutes,
		Providers: func() map[string]string {
			available := map[string]string{}
			if saved {
				for provider, key := range (rescueRoutingPort{t.s}).customerRescueKeys(ctx, t.r.Header, "") {
					available[provider] = key.ExternalKeyID
				}
			} else {
				for provider := range t.s.keyedProvidersExcluding(t.s.excludedProvidersForRequest(ctx)) {
					available[provider] = ""
				}
			}
			maps.DeleteFunc(available, func(provider, _ string) bool {
				_, enabled := t.routeRequest.EnabledProviders[provider]
				_, compatible := t.routeRes.TranslationEnabledProviders[provider]
				return !enabled || t.routeRes.TranslationEnabledProviders != nil && !compatible || providers.IsGateway(provider) || !t.s.Clients().Has(provider)
			})
			return available
		},
	}
}

func (t *chatTurnDispatch) authorizedChatSibling(ctx context.Context, d router.Decision) bool {
	req := t.routeRequest
	return rescueTargetAllowed(ctx, req, d) && !req.Candidates.AutomaticallyExcludes(d.Model) && catalog.PermittedBy(req.ProductEligibility, d.Model) &&
		modelPermittedByAllowlist(ctx, d.Model) && modelInRequestSubset(ctx, d.Model)
}

func (t *chatTurnDispatch) remainingChatRoutes(ctx context.Context, tried map[string]struct{}, available map[string]string) []router.Decision {
	req := t.routeRequest
	req.EnabledProviders = maps.Clone(req.EnabledProviders)
	maps.DeleteFunc(req.EnabledProviders, func(provider string, _ struct{}) bool {
		_, ok := available[provider]
		return !ok || requestcontext.TurnCreditBlocked(ctx, provider)
	})
	if len(req.EnabledProviders) == 0 {
		return nil
	}
	excluded := candidates.MergeExcludedModels(customToolExcludedModels(ctx), t.s.rescueExcludedModels(ctx))
	req.Candidates.ExcludedModels = candidates.MergeExcludedModels(candidates.MergeExcludedModels(req.Candidates.ExcludedModels, tried), excluded)
	eligible := catalog.AutoRecoveryModels(req.EnabledProviders)
	catalog.AddEndpointModels(eligible, req.EnabledProviders, req.CustomBindings)
	maps.DeleteFunc(eligible, func(model string, _ struct{}) bool {
		_, excluded := req.Candidates.HardFilterViolation(model)
		return excluded || req.Candidates.AutomaticallyExcludes(model) || !catalog.PermittedBy(req.ProductEligibility, model) ||
			!modelPermittedByAllowlist(ctx, model) || !modelInRequestSubset(ctx, model)
	})
	if len(eligible) == 0 {
		return nil
	}
	req.Candidates.AllowedModels = eligible
	next, err := t.s.routeFor(ctx, t.strategy, req)
	if err != nil || ctx.Err() != nil || !automaticRetry(ctx, req, next) {
		return nil
	}
	return t.checkedAutoRanking(ctx, req, next)
}

func (t *chatTurnDispatch) checkedAutoRanking(ctx context.Context, req router.Request, next router.Decision) []router.Decision {
	order := []router.Decision{next}
	if next.Metadata != nil {
		for _, model := range siblingCandidateOrder(next.Metadata) {
			if model == next.Model {
				continue
			}
			preference := catalog.PreferredProviderFor(model, req.PreferredProvider, req.PlanProviders)
			if provider, ok := siblingProvider(model, next.Metadata.CandidateProviders, req.EnabledProviders, req.ImageCount, preference); ok {
				order = append(order, rescueDecisionFor(next, model, provider, ReasonSiblingFailover))
			}
		}
	}
	var ready []router.Decision
	for _, d := range endpointAlternatives(ctx, req, order, req.EnabledProviders) {
		if rescueTargetAllowed(ctx, req, d) && siblingFitsContext(nil, d.Model, d.Provider, t.overflowEstimateOAI, t.env.SignatureTokenSavings(), t.outputReserveOAI) {
			ready = append(ready, d)
		}
	}
	return ready
}

func (t *chatTurnDispatch) prioritizeSavedEndpointsForSelectedModel(ctx context.Context) {
	r, req, d := t.rescue, t.routeRequest, t.decision
	if !r.SiblingViable || r.Auto == nil || !r.Auto.SavedKeys || len(req.CustomBindings[d.Model]) == 0 {
		return
	}
	available := r.Auto.Providers()
	var peers []router.Decision
	for _, provider := range req.CustomBindings[d.Model] {
		if _, ok := available[provider]; !ok || provider == d.Provider || providers.CustomProtocol(provider) == "" || requestcontext.TurnCreditBlocked(ctx, provider) {
			continue
		}
		next := rescueDecisionFor(d, d.Model, provider, ReasonSiblingFailover)
		if t.authorizedChatSibling(ctx, next) && siblingFitsContext(nil, next.Model, provider, t.overflowEstimateOAI, t.env.SignatureTokenSavings(), t.outputReserveOAI) {
			peers = append(peers, next)
		}
	}
	if len(peers) > 0 {
		r.SiblingDecisions = append(peers, r.SiblingDecisions...)
	}
}
