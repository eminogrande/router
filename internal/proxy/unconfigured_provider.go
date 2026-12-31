package proxy

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/routingpolicy"
)

type unconfiguredProviderError struct {
	model     string
	providers []string
	cause     error
}

func (e *unconfiguredProviderError) Error() string {
	return unconfiguredProviderMessage(e.model, e.providers) + " (" + e.cause.Error() + ")"
}

func (e *unconfiguredProviderError) Unwrap() error { return e.cause }

func unconfiguredProviderMessage(model string, unconfigured []string) string {
	names := make([]string, 0, len(unconfigured))
	for _, provider := range unconfigured {
		name := providerDisplayName(provider)
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	verb := "has"
	if len(names) > 1 {
		verb = "have"
	}
	return model + " is served by " + strings.Join(names, ", ") + ", which " + verb +
		" no credential configured on this router. Add a provider key or choose a model from a configured provider."
}

func nameUnconfiguredProvider(ctx context.Context, s *Service, requestedModel string, decision router.Decision, err error) error {
	if s == nil || ctx == nil || err == nil || !errors.Is(err, dispatch.ErrAllCandidatesFailed) {
		return err
	}
	unconfigured := unconfiguredProvidersForTurn(ctx, s, requestedModel, decision)
	if len(unconfigured) == 0 {
		return err
	}
	if decision.Model != requestedModel && len(unconfiguredProvidersForTurn(ctx, s, decision.Model, decision)) == 0 {
		return err
	}
	return &unconfiguredProviderError{model: requestedModel, providers: unconfigured, cause: err}
}

func unconfiguredProvidersForTurn(ctx context.Context, s *Service, requestedModel string, decision router.Decision) []string {
	if s.credentials.KeyedProviders == nil {
		return nil
	}
	m, known := catalog.ByID(requestedModel)
	if !known {
		return nil
	}
	configured := maps.Clone(s.credentials.KeyedProviders)
	maps.Copy(configured, credentials.UsableBYOKProviders(ctx))
	if credentials.ManagedSubscriptionCanServe(ctx, decision.Provider, requestedModel) && s.supportsSubscriptionTransport(decision.Provider) {
		configured[decision.Provider] = struct{}{}
	}
	forced := routingpolicy.IsUserForcedReason(decision.Reason) || decision.UserForcedModel()
	preference := catalog.PreferredProviderFor(requestedModel, preferredProviderForRequest(ctx), planProvidersForRequest(ctx, s, nil))
	if len(catalog.EnumerateBindingsForTurn(requestedModel, configured, forced, preference)) > 0 {
		return nil
	}
	var direct, indirect []string
	for _, b := range m.Providers {
		if _, has := configured[b.Provider]; has || slices.Contains(direct, b.Provider) || slices.Contains(indirect, b.Provider) {
			continue
		}
		if providers.IsGateway(b.Provider) || providers.IsCodeFastProvider(b.Provider) {
			indirect = append(indirect, b.Provider)
			continue
		}
		direct = append(direct, b.Provider)
	}
	if len(direct) == 0 {
		return indirect
	}
	return direct
}

func nameUnconfiguredEligibilityProvider(ctx context.Context, s *Service, requestedModel string, decision router.Decision, err error) error {
	var eligibility *translationEligibilityError
	if s == nil || ctx == nil || err == nil || !errors.As(err, &eligibility) || eligibility.provider != decision.Provider {
		return err
	}
	if !slices.Contains(unconfiguredProvidersForTurn(ctx, s, requestedModel, decision), decision.Provider) {
		return err
	}
	if decision.Model != requestedModel && !slices.Contains(unconfiguredProvidersForTurn(ctx, s, decision.Model, decision), decision.Provider) {
		return err
	}
	return &unconfiguredProviderError{model: requestedModel, providers: []string{decision.Provider}, cause: err}
}

func allModelsBusyMessageFor(err error) string {
	var unconfigured *unconfiguredProviderError
	if errors.As(err, &unconfigured) {
		return unconfiguredProviderMessage(unconfigured.model, unconfigured.providers)
	}
	return allModelsBusyMessage
}
