package proxy

import (
	"context"
	"net/http"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/subscriptions"

	"github.com/google/uuid"
)

func (s *Service) excludedProvidersForRequest(ctx context.Context) map[string]struct{} {
	excluded := s.credentials.ExcludedProviders(installationExcludedProvidersFromContext(ctx), sessionDisabledProvidersFromContext(ctx))
	cooling := coolingProviders(s, ctx)
	if len(cooling) == 0 {
		return excluded
	}
	out := make(map[string]struct{}, len(excluded)+len(cooling))
	for provider := range excluded {
		out[provider] = struct{}{}
	}
	for provider := range cooling {
		out[provider] = struct{}{}
	}
	return out
}

func coolingProviders(s *Service, ctx context.Context) map[string]struct{} {
	if s.throttling.Providers == nil || len(credentials.ExternalKeysFromContext(ctx)) > 0 {
		return nil
	}
	return s.throttling.Providers.Active(s.clock.Now())
}

func withoutCoolingProviders(s *Service, ctx context.Context, enabled map[string]struct{}) map[string]struct{} {
	cooling := coolingProviders(s, ctx)
	if len(cooling) == 0 {
		return enabled
	}
	out := make(map[string]struct{}, len(enabled))
	for provider := range enabled {
		if _, withdrawn := cooling[provider]; !withdrawn {
			out[provider] = struct{}{}
		}
	}
	if len(out) == 0 {
		return enabled
	}
	return out
}

func (s *Service) enabledProvidersForRequest(ctx context.Context, surfaceProvider string, headers http.Header) map[string]struct{} {
	subscriptionLanes := make(map[string]struct{}, 2)
	if credentials.SubscriptionCredsFromToken(credentials.AnthropicSubscriptionFromContext(ctx)) != nil ||
		credentials.ManagedSubscriptionEnrolled(ctx, subscriptions.ProviderClaude) && s.supportsSubscriptionTransport(providers.ProviderAnthropic) {
		subscriptionLanes[providers.ProviderAnthropic] = struct{}{}
	}
	if credentials.CodexSubscriptionFromContext(ctx) != nil ||
		credentials.ManagedSubscriptionEnrolled(ctx, subscriptions.ProviderCodex) && !credentials.CodexChatEndpoint(ctx) && s.supportsSubscriptionTransport(providers.ProviderOpenAI) {
		subscriptionLanes[providers.ProviderOpenAI] = struct{}{}
	}
	return s.credentials.EnabledProviders(credentials.EligibilityRequest{
		Registered:                    s.engine.Clients().NameSet(),
		SurfaceProvider:               surfaceProvider,
		Headers:                       headers,
		ExternalKeys:                  credentials.ExternalKeysFromContext(ctx),
		RouterKeyAuthed:               requestcontext.InstallationIDFromContext(ctx) != (uuid.UUID{}),
		SubscriptionLanes:             subscriptionLanes,
		InstallationExcludedProviders: installationExcludedProvidersFromContext(ctx),
		SessionDisabledProviders:      sessionDisabledProvidersFromContext(ctx),
	})
}
