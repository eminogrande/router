package proxy

import (
	"context"
	"maps"
	"slices"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/subscriptions/entitlement"
)

func endpointModels(ctx context.Context, s *Service, e credentials.Eligibility) map[string]struct{} {
	available := s.routing.AvailableModels()
	if len(e.CustomBindings) == 0 || len(e.GatewayProviders) > 0 {
		return available
	}
	extra := map[string]struct{}{}
	catalog.AddEndpointModels(extra, e.EnabledProviders, e.CustomBindings)
	if len(extra) == 0 {
		return available
	}
	boundary := entitlement.ModelBoundaryFromContext(ctx)
	allowed := allowedModelsForRequest(ctx)
	maps.DeleteFunc(extra, func(model string, _ struct{}) bool {
		_, ok := allowed[model]
		return allowed != nil && !ok || !catalog.PermittedBy(boundary, model)
	})
	maps.Copy(extra, available)
	return extra
}

func endpointAlternatives(ctx context.Context, req router.Request, ranked []router.Decision, enabled map[string]struct{}) []router.Decision {
	if len(req.CustomBindings) == 0 {
		return ranked
	}
	req.EnabledProviders = enabled
	out := make([]router.Decision, 0, len(ranked))
	for _, d := range ranked {
		out = append(out, d)
		for _, provider := range req.CustomBindings[d.Model] {
			if d.Provider == provider || providers.CustomProtocol(provider) == "" {
				continue
			}
			next := rescueDecisionFor(d, d.Model, provider, ReasonSiblingFailover)
			if rescueTargetAllowed(ctx, req, next) {
				out = append(out, next)
			}
		}
	}
	return out
}

func isRankedBackup(req router.Request, md *router.RoutingMetadata, current, next router.Decision) bool {
	if current.Provider == next.Provider || providers.IsGateway(next.Provider) {
		return false
	}
	if providers.CustomProtocol(next.Provider) != "" {
		return slices.Contains(req.CustomBindings[next.Model], next.Provider)
	}
	return md != nil && current.Model != next.Model && slices.Contains(md.CandidateModels, next.Model) && md.CandidateProviders[next.Model] == next.Provider && providers.IsOpenAICompat(next.Provider)
}
