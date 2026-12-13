package proxy

import (
	"context"
	"maps"
	"net/http"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router/policy"
)

func preferredProviderForRequest(ctx context.Context) string {
	if planHasDedicatedServingPolicy(ctx) {
		return ""
	}
	out, _ := ctx.Value(requestcontext.InstallationPreferredProviderContextKey{}).(string)
	return out
}

func planProvidersForRequest(ctx context.Context, s *Service, headers http.Header) map[string]struct{} {
	plans := s.credentials.PlanProviders(ctx, headers, s.excludedProvidersForRequest(ctx))
	maps.DeleteFunc(plans, func(provider string, _ struct{}) bool { return !s.supportsSubscriptionTransport(provider) })
	return plans
}

func requestEligibility(ctx context.Context, s *Service, surface string, headers http.Header) (credentials.Eligibility, error) {
	enabled := s.enabledProvidersForRequest(ctx, surface, headers)
	if (surface != providers.ProviderGoogle || geminiCrossFormatAllowed(ctx)) && credentials.PaidCapacityUnfunded(ctx) {
		enabled = restrictToCustomerFundedProviders(ctx, headers, enabled)
	}
	enabled, err := credentials.ApplyWeaveCreditsPolicy(ctx, enabled)
	if err != nil {
		return credentials.Eligibility{}, err
	}
	if sponsor := requestcontext.ChatSponsor(ctx); sponsor != nil {
		gateway := sponsor.Provider()
		_, keyed := s.credentials.KeyedProviders[gateway]
		_, available := enabled[gateway]
		_, cooling := coolingProviders(s, ctx)[gateway]
		if !keyed || !available || cooling || s.credentials.UsesNonDeploymentCreds(credentials.ExternalKeysFromContext(ctx), headers) {
			return credentials.Eligibility{}, policy.ErrNoRoutableModels
		}
		return credentials.Eligibility{EnabledProviders: map[string]struct{}{gateway: {}}}, nil
	}
	if !s.credentials.UsesNonDeploymentCreds(credentials.ExternalKeysFromContext(ctx), headers) {
		enabled = withoutCoolingProviders(s, ctx, enabled)
	}
	return credentials.Eligibility{
		EnabledProviders:  enabled,
		CustomBindings:    s.customBindingsForRequest(ctx),
		GatewayProviders:  s.gatewayProvidersForRequest(ctx),
		PreferredProvider: preferredProviderForRequest(ctx),
		PlanProviders:     planProvidersForRequest(ctx, s, headers),
	}, nil
}

func providersReachableIgnoringSessionStrikeOuts(ctx context.Context, s *Service, surface string, headers http.Header) (map[string]struct{}, error) {
	eligibility, err := requestEligibility(context.WithValue(ctx, SessionDisabledProvidersContextKey{}, []string(nil)), s, surface, headers)
	return eligibility.EnabledProviders, err
}
