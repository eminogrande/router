package proxy

import (
	"context"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/router/catalog"
)

func workerIncludedProviders(s *Service, enabled map[string]struct{}) map[string]struct{} {
	verified := catalog.VerifiedIncludedProviders()
	out := make(map[string]struct{}, len(enabled))
	for provider := range enabled {
		if _, included := verified[provider]; !included {
			continue
		}
		if _, keyed := s.credentials.KeyedProviders[provider]; !keyed {
			continue
		}
		out[provider] = struct{}{}
	}
	return out
}

func workerIncludedModelSet() map[string]struct{} {
	ids := catalog.VerifiedIncludedOpenModels()
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

func workerIncludedBindings(ctx context.Context, model string, bindings []catalog.ProviderBinding) []catalog.ProviderBinding {
	if !workerIncludedOnly(ctx) {
		return bindings
	}
	return dispatch.IncludedOnlyBindings(model, bindings)
}

func workerIncludedOnly(ctx context.Context) bool {
	return credentials.WorkerIncludedSubscriptionOnly(ctx)
}
