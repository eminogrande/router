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
	"weave-os/router/internal/router/turntype"
)

type autoRoutes struct {
	*dispatch.RescueChain
	s *Service
}

func armAutoRecovery(ctx context.Context, s *Service, chain *dispatch.RescueChain, blocked bool) {
	if blocked || !automaticTurn(ctx, chain) {
		return
	}
	t := &autoRoutes{chain, s}
	if fixedRescueOrder(chain.Decision.Metadata) || chain.RouteRes.StickyHit && fixedRescueOrder(chain.RouteRes.FreshMetadata) {
		if len(chain.Request.CustomBindings) > 0 && credentials.CredentialsFromContext(ctx) == nil {
			chain.SiblingReady = func(ctx context.Context, current, next router.Decision) bool {
				return providers.CustomProtocol(next.Provider) != "" && t.rankedSiblingReady(ctx, current, next)
			}
		}
		return
	}
	chain.SiblingReady = t.rankedSiblingReady
	chain.Auto = t.autoRecovery(ctx)
}

func automaticTurn(ctx context.Context, chain *dispatch.RescueChain) bool {
	turn, req := chain.RouteRes, *chain.Request
	if req.RequestedModel != router.ModelAutomaticAlias && router.CanonicalRoutingModel(req.RequestedModel) != router.ModelAutomatic {
		return false
	}
	if turn.StickyHit && (turn.TurnType != turntype.MainLoop || !automaticSibling(ctx, req, router.Decision{Metadata: turn.FreshMetadata})) {
		return false
	}
	return !turn.HardPinned && !turn.AuthoritativePerTurn && !turn.UsageBypass &&
		!turn.CallerModelPassthrough && !subscriptionStateModelsEnabled(ctx) && !billing.SubscriptionOnlyFromContext(ctx) &&
		automaticSibling(ctx, req, chain.Decision)
}

func (t *autoRoutes) autoRecovery(ctx context.Context) *dispatch.AutoRecovery {
	if credentials.SubscriptionAttemptOnly(ctx) || len(credentials.SubscriptionServableProviders(ctx, t.HTTPRequest.Header)) != 0 {
		return nil
	}
	saved := credentials.ServedOnCustomerKey(ctx)
	if !t.s.siblingRescueAllowed(ctx, saved) || !saved && (credentials.CredentialsFromContext(ctx) != nil || len(credentials.ExternalKeysFromContext(ctx)) > 0) {
		return nil
	}
	return &dispatch.AutoRecovery{
		SavedKeys: saved,
		Allowed:   t.authorizedSibling,
		More:      t.remainingRoutes,
		Providers: func() map[string]string {
			available := map[string]string{}
			if saved {
				for provider, key := range (rescueRoutingPort{t.s}).customerRescueKeys(ctx, t.HTTPRequest.Header, "") {
					available[provider] = key.ExternalKeyID
				}
			} else {
				for provider := range t.s.keyedProvidersExcluding(t.s.excludedProvidersForRequest(ctx)) {
					available[provider] = ""
				}
			}
			maps.DeleteFunc(available, func(provider, _ string) bool {
				_, enabled := t.Request.EnabledProviders[provider]
				_, compatible := t.RouteRes.TranslationEnabledProviders[provider]
				return !enabled || t.RouteRes.TranslationEnabledProviders != nil && !compatible || providers.IsGateway(provider) || !t.s.Clients().Has(provider)
			})
			return available
		},
	}
}

func (t *autoRoutes) authorizedSibling(ctx context.Context, d router.Decision) bool {
	req := *t.Request
	return rescueTargetAllowed(ctx, req, d) && !req.Candidates.AutomaticallyExcludes(d.Model) && catalog.PermittedBy(req.ProductEligibility, d.Model) &&
		modelPermittedByAllowlist(ctx, d.Model) && modelInRequestSubset(ctx, d.Model)
}

func (t *autoRoutes) remainingRoutes(ctx context.Context, tried map[string]struct{}, available map[string]string) []router.Decision {
	req := *t.Request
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
		belowPin := t.RouteRes.StickyHit && catalog.TierFor(model) < catalog.TierFor(t.PrimaryDecision.Model)
		return excluded || belowPin || req.Candidates.AutomaticallyExcludes(model) || !catalog.PermittedBy(req.ProductEligibility, model) ||
			!modelPermittedByAllowlist(ctx, model) || !modelInRequestSubset(ctx, model)
	})
	if len(eligible) == 0 {
		return nil
	}
	req.Candidates.AllowedModels = eligible
	next, err := t.s.routeFor(ctx, t.RouteRes.Strategy, req)
	if err != nil || ctx.Err() != nil || !automaticRetry(ctx, req, next) {
		return nil
	}
	return t.checkedAutoRanking(ctx, req, next)
}

func (t *autoRoutes) checkedAutoRanking(ctx context.Context, req router.Request, next router.Decision) []router.Decision {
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
		if rescueTargetAllowed(ctx, req, d) && siblingFitsContext(nil, d.Model, d.Provider, t.OverflowEstimate, t.Env.SignatureTokenSavings(), t.OutputReserve) {
			ready = append(ready, d)
		}
	}
	return ready
}

func (t *autoRoutes) siblingFunded(ctx context.Context, provider string) bool {
	if len(credentials.ExternalKeysFromContext(ctx)) == 0 {
		_, keyed := t.s.credentials.KeyedProviders[provider]
		return keyed && credentials.CredentialsFromContext(ctx) == nil
	}
	port := rescueRoutingPort{t.s}
	if credentials.CredentialsFromContext(ctx) == nil {
		return providers.CustomProtocol(provider) != "" && credentials.UnfundedKeyFunds(ctx, port.eligibleRescueKeys(ctx, t.HTTPRequest.Header)[provider])
	}
	return port.customerRescueKeys(ctx, t.HTTPRequest.Header, "")[provider] != nil
}

func (t *autoRoutes) rankedSiblingReady(ctx context.Context, current, next router.Decision) bool {
	req, md := *t.Request, t.PrimaryDecision.Metadata
	if next.Metadata != nil {
		md = next.Metadata
	}
	if !isRankedBackup(req, md, current, next) {
		return false
	}
	if !t.siblingFunded(ctx, next.Provider) || requestcontext.TurnCreditBlocked(ctx, next.Provider) ||
		!rescueTargetAllowed(ctx, req, next) || req.Candidates.AutomaticallyExcludes(next.Model) || !catalog.PermittedBy(req.ProductEligibility, next.Model) {
		return false
	}
	if _, err := t.s.Clients().Client(next.Provider); err != nil {
		return false
	}
	bindings := t.s.resolveBindingsForDispatch(ctx, next)
	return len(bindings) > 0 && bindings[0].Provider == next.Provider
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
		if r.Auto.Allowed(ctx, next) && siblingFitsContext(nil, next.Model, provider, t.overflowEstimateOAI, t.env.SignatureTokenSavings(), t.outputReserveOAI) {
			peers = append(peers, next)
		}
	}
	if len(peers) > 0 {
		r.SiblingDecisions = append(peers, r.SiblingDecisions...)
	}
}
