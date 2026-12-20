package proxy

import (
	"context"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

func (p rescueRoutingPort) rankedEndpoints(ctx context.Context, failed router.Decision, chain *dispatch.RescueChain, order []string) map[string]string {
	req, turn := chain.Request, chain.RouteRes
	_, deployed := p.s.credentials.KeyedProviders[failed.Provider]
	if chain.SiblingReady == nil || len(req.CustomBindings) == 0 || !deployed ||
		credentials.CredentialsFromContext(ctx) != nil || !p.s.shouldFailover(ctx) {
		return nil
	}
	routes := autoRoutes{chain, p.s}
	keys := p.eligibleRescueKeys(ctx, chain.HTTPRequest.Header)
	ranked := map[string]string{}
	for _, model := range order {
		provider := failed.Metadata.CandidateProviders[model]
		key := keys[provider]
		if !credentials.UnfundedKeyFunds(ctx, key) || key.ExternalKeyID == "" || providers.CustomProtocol(provider) == "" ||
			key.ModelAliases[model] == "" || requestcontext.TurnCreditBlocked(ctx, provider) {
			continue
		}
		if _, ok := turn.TranslationEnabledProviders[provider]; turn.TranslationEnabledProviders != nil && !ok {
			continue
		}
		target := rescueDecisionFor(failed, model, provider, ReasonSiblingFailover)
		if routes.authorizedSibling(ctx, target) {
			ranked[model] = provider
		}
	}
	return ranked
}
