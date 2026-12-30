package proxy

import (
	"context"
	"net/http"
	"sort"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/routingpolicy"
)

type RoutingCatalog Service

func NewRoutingCatalog(s *Service) *RoutingCatalog {
	return (*RoutingCatalog)(s)
}

func (s *RoutingCatalog) HasExcludedModelsOverride() bool {
	return s.routing.ExcludedModelsOverride() != nil
}

func (s *RoutingCatalog) RoutableModels() map[string]struct{} {
	if s == nil {
		return nil
	}
	universe := (*Service)(s).routableUniverse()
	out := make(map[string]struct{}, len(universe))
	for m := range universe {
		out[m] = struct{}{}
	}
	return out
}

func (s *RoutingCatalog) SelectableModels(ctx context.Context, headers http.Header) []string {
	if s == nil {
		return nil
	}
	resolver := newListModelsResolver(ctx, forceModelResolver{s: (*Service)(s), surface: providers.ProviderOpenAI, headers: headers})
	out := make([]string, 0, len(catalog.Models))
	for _, choice := range catalog.ModelChoices() {
		if choice.Kind != catalog.ModelChoiceDirect {
			continue
		}
		if _, refusal := resolver.Binding(ctx, choice.Model, selectablePrimaryProvider(choice.Model)); refusal == nil {
			out = append(out, choice.Model)
		}
	}
	return out
}

// selectablePrimaryProvider is the provider the selection authority already
// forces a model on: its first servable binding. An empty provider leaves
// servableBindings without a fallback route, so a model whose only provider
// carries the caller's subscription instead of a deployment key would vanish.
func selectablePrimaryProvider(model string) string {
	if m, ok := routingpolicy.ServableForceModel(model, ""); ok {
		return m.Providers[0].Provider
	}
	return ""
}

func (s *RoutingCatalog) ExcludedModelsOverride() []string {
	override := s.routing.ExcludedModelsOverride()
	if override == nil {
		return nil
	}
	out := make([]string, 0, len(override))
	for m := range override {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

func (s *RoutingCatalog) HasExcludedProvidersOverride() bool {
	return s.credentials.ExcludedProvidersOverride != nil
}

func (s *RoutingCatalog) ExcludedProvidersOverride() []string {
	if s.credentials.ExcludedProvidersOverride == nil {
		return nil
	}
	out := make([]string, 0, len(s.credentials.ExcludedProvidersOverride))
	for p := range s.credentials.ExcludedProvidersOverride {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (s *RoutingCatalog) PolicyCapabilities(strategy router.Strategy) (policy.Capabilities, bool) {
	registered, ok := s.strategies[strategy]
	if ok {
		if source, dynamic := registered.router.(policy.CapabilitySource); dynamic {
			return source.CurrentCapabilities(), true
		}
	}
	return registered.capabilities, ok
}

func (s *RoutingCatalog) PolicyCapabilitiesForRequest(ctx context.Context, strategy router.Strategy) (policy.Capabilities, bool) {
	if source, ok := s.strategies[strategy].router.(policy.RequestCapabilitySource); ok {
		return source.CapabilitiesForRequest(ctx), true
	}
	return s.PolicyCapabilities(strategy)
}

func (s *RoutingCatalog) PolicyStrategyAvailable(strategy router.Strategy) bool {
	registered, ok := s.strategies[strategy]
	if !ok || registered.router == nil {
		return false
	}
	if source, dynamic := registered.router.(policy.AvailabilitySource); dynamic {
		return source.Available()
	}
	return true
}

func (s *RoutingCatalog) RegisteredStrategies() []router.Strategy {
	if s == nil {
		return nil
	}
	strategies := make([]router.Strategy, 0, len(s.strategies))
	for strategy := range s.strategies {
		strategies = append(strategies, strategy)
	}
	sort.Slice(strategies, func(i, j int) bool { return strategies[i] < strategies[j] })
	return strategies
}
