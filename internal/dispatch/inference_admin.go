package dispatch

import (
	"context"
	"errors"
	"fmt"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router/policy"
)

var ErrModelListingUnsupported = errors.New("provider does not support model listing")

type InferencePlanInspector interface {
	InferencePolicyRegistry() policy.Registry
	InferenceDeploymentProjection() policy.DeploymentProjection
	InspectInferencePlan(request policy.InspectionRequest) (policy.ResolvedPlan, error)
}

type UpstreamModelLister interface {
	ListUpstreamModels(ctx context.Context, provider string, creds *requestcontext.Credentials) ([]string, error)
}

type UpstreamModelEntryLister interface {
	ListUpstreamModelEntries(ctx context.Context, provider string, creds *requestcontext.Credentials) ([]providers.ModelListEntry, error)
}

func (e *Engine) InferencePolicyRegistry() policy.Registry {
	return policy.DefaultRegistry()
}

func (e *Engine) InferenceDeploymentProjection() policy.DeploymentProjection {
	return policy.DefaultRegistry().DeploymentProjection(e.Deployment())
}

func (e *Engine) InspectInferencePlan(request policy.InspectionRequest) (policy.ResolvedPlan, error) {
	plans, err := e.ResolvePlans()
	if err != nil {
		return policy.ResolvedPlan{}, err
	}
	return plans.Inspect(request, e.Deployment())
}

func (e *Engine) ListUpstreamModels(ctx context.Context, provider string, creds *requestcontext.Credentials) ([]string, error) {
	entries, err := e.ListUpstreamModelEntries(ctx, provider, creds)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids, nil
}

func (e *Engine) ListUpstreamModelEntries(ctx context.Context, provider string, creds *requestcontext.Credentials) ([]providers.ModelListEntry, error) {
	if providers.CustomProtocol(provider) != "" && (creds == nil || creds.Provider != provider || creds.Source != requestcontext.SourceBYOK) {
		return nil, ErrProviderNotConfigured
	}
	client, err := e.Clients().Client(provider)
	if err != nil {
		return nil, err
	}
	if creds != nil {
		ctx = context.WithValue(ctx, requestcontext.CredentialsContextKey{}, creds)
	}
	if lister, ok := client.(providers.ModelEntryLister); ok {
		return lister.ListModelEntries(ctx)
	}
	lister, ok := client.(providers.ModelLister)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrModelListingUnsupported, provider)
	}
	ids, err := lister.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	entries := make([]providers.ModelListEntry, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, providers.ModelListEntry{ID: id})
	}
	return entries, nil
}
