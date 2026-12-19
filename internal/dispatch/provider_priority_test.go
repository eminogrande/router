package dispatch_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

var errPriorityForbidden = &providers.UpstreamErrorResponse{Status: http.StatusForbidden}

func TestProviderPriorityOrderAndPerRequestSkip(t *testing.T) {
	priority := dispatch.NewProviderPriority([]string{providers.ProviderFireworks, providers.ProviderOpenRouter})
	first := &fakeUpstream{name: providers.ProviderFireworks, errs: []error{errPriorityForbidden, nil}}
	second := &fakeUpstream{name: providers.ProviderOpenRouter}
	exec := newExecutor(t, map[string]providers.Client{
		providers.ProviderFireworks:  first,
		providers.ProviderOpenRouter: second,
	}, &recorder{})
	resolver, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(nil, nil, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)

	serveTurn := func(turn context.Context) inference.Target {
		bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
			Decision:                 router.Decision{Model: multiBindingModel, Provider: providers.ProviderFireworks},
			DeploymentKeyedProviders: keyed(providers.ProviderOpenRouter, providers.ProviderFireworks),
			ProviderPriority:         priority,
		})
		require.Equal(t, []string{providers.ProviderFireworks, providers.ProviderOpenRouter}, providersOf(bindings), "every request starts at the top of the priority list")
		plan, err := resolver.ResolveRouted(policy.RoutedResolutionRequest{
			Purpose:  policy.PurposeAnthropicMessages,
			Decision: router.Decision{Model: multiBindingModel, Provider: providers.ProviderFireworks},
			Bindings: bindings,
		})
		require.NoError(t, err)
		result, err := exec.Run(turn, inference.InvocationRequest{}, plan, dispatch.Transport{
			Attempt: attemptWith([]byte(`{"model":"` + multiBindingModel + `"}`)),
			Cooling: func(provider string) bool { return requestcontext.TurnProviderFailed(turn, provider) },
			Terminal: func(attempt dispatch.Attempt, err error) bool {
				requestcontext.RecordTurnProviderFailure(turn, attempt.Target.Provider, err)
				return false
			},
			OperationID: "priority-walk",
		})
		require.NoError(t, err, "the request is served after the first provider refuses")
		return result.Summary.ServedTarget
	}

	firstTurn := requestcontext.WithTurnFailures(context.Background())
	served := serveTurn(firstTurn)
	assert.Equal(t, providers.ProviderOpenRouter, served.Provider, "the other provider answers the request the first one refused")
	assert.Equal(t, []string{multiBindingModel}, first.models, "a failed provider is not retried within the same request")
	assert.Equal(t, []string{multiBindingModel}, second.models)

	served = serveTurn(firstTurn)
	assert.Equal(t, providers.ProviderFireworks, served.Provider, "the next request starts at the top and the recovered first provider serves")
	assert.Len(t, first.models, 2)
	assert.Len(t, second.models, 1, "the second provider is not tried while the first one answers")

	served = serveTurn(requestcontext.WithTurnFailures(context.Background()))
	assert.Equal(t, providers.ProviderFireworks, served.Provider, "a fresh request forgets the earlier failure")
}
