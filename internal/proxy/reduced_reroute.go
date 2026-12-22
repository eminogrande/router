package proxy

import (
	"context"
	"net/http"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/router"
	"weave-os/router/internal/translate"
)

type reducedRerouteInput struct {
	service                  *Service
	strategy                 router.Strategy
	request                  router.Request
	endpoint                 router.TranslationEndpoint
	excludeAdvisorOutranking bool
	header                   http.Header
}

func reducedRerouteFor(in reducedRerouteInput) rerouteAfterReduction {
	return func(ctx context.Context, reduced *translate.RequestEnvelope) (router.Decision, error) {
		return rerouteReducedHistory(ctx, in, reduced)
	}
}

func rerouteReducedHistory(ctx context.Context, in reducedRerouteInput, reduced *translate.RequestEnvelope) (router.Decision, error) {
	req := in.request
	eligibility := credentials.Eligibility{
		EnabledProviders:  req.EnabledProviders,
		GatewayProviders:  req.GatewayProviders,
		CustomBindings:    req.CustomBindings,
		PreferredProvider: req.PreferredProvider,
		PlanProviders:     req.PlanProviders,
	}
	reducedFeats := reduced.RoutingFeatures()
	_, reducedPrefiltered := prefilterTurn(ctx, in.service, turnPrefilterInput{
		env: reduced, feats: reducedFeats, eligibility: eligibility, header: in.header,
		excludeAdvisorOutranking: in.excludeAdvisorOutranking, log: observability.FromContext(ctx),
	})
	reducedPrompt, reducedMessages := routingInputForRequest(ctx, reduced, req.PromptText)
	reducedReq := preRouteRequest(ctx, in.service, preRouteRequestInput{
		env: reduced, feats: reducedFeats, forceModel: req.ForceModel, forceCluster: req.ForceCluster,
		endpoint: in.endpoint, reasoningConfigHash: req.ReasoningConfigurationSHA256, toolConfigHash: req.ToolConfigurationSHA256,
		promptText: reducedPrompt, messages: reducedMessages, feedbackKey: req.FeedbackKey,
		eligibility: eligibility, gatewayProviders: req.GatewayProviders, header: in.header, prefiltered: reducedPrefiltered,
	})
	reducedReq.ClientBudget, reducedReq.OrganizationID = req.ClientBudget, req.OrganizationID
	if req.InstallationID != "" {
		reducedReq.InstallationID = req.InstallationID
	}
	return in.service.routeFor(ctx, in.strategy, reducedReq)
}
