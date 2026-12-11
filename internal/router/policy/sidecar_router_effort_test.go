package policy_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

func effortRouter(result policy.Result) *policy.SidecarRouter {
	return policy.NewSidecarRouter(
		policy.SidecarRouterConfig{Strategy: router.StrategyHMM},
		&recordingPolicy{result: result},
		policy.NewResolver(set("claude-haiku-4-5"), set(providers.ProviderAnthropic), catalogRosterID, policy.ManagedProviderPolicy()),
	)
}

func TestSidecarRouterAppliesSidecarEffortWhenArmNamesNone(t *testing.T) {
	adapter := effortRouter(policy.Result{
		SchemaVersion: policy.SchemaVersionV1,
		Model:         "claude-haiku-4-5",
		Provider:      providers.ProviderAnthropic,
		Effort:        "high",
	})

	decision, err := adapter.Route(context.Background(), router.Request{})
	require.NoError(t, err)
	assert.Equal(t, "high", decision.Effort)
}

func TestSidecarRouterKeepsArmEffortOverSidecarEffort(t *testing.T) {
	adapter := effortRouter(policy.Result{
		SchemaVersion: policy.SchemaVersionV1,
		Model:         "claude-haiku-4-5:low",
		Provider:      providers.ProviderAnthropic,
		Effort:        "high",
	})

	decision, err := adapter.Route(context.Background(), router.Request{})
	require.NoError(t, err)
	assert.Equal(t, "low", decision.Effort, "an arm that names its own effort keeps it")
}

func TestSidecarRouterLeavesEffortEmptyWhenSidecarRequestsNone(t *testing.T) {
	adapter := effortRouter(policy.Result{
		SchemaVersion: policy.SchemaVersionV1,
		Model:         "claude-haiku-4-5",
		Provider:      providers.ProviderAnthropic,
	})

	decision, err := adapter.Route(context.Background(), router.Request{})
	require.NoError(t, err)
	assert.Empty(t, decision.Effort)
}
