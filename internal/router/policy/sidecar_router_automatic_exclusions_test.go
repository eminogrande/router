package policy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/policyclient"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

const (
	automaticallyWithdrawnModel = "claude-haiku-4-5"
	sidecarRejectedModel        = "deepseek/deepseek-v4.1-flash-abliterated"
)

var errSidecarRejectsRemainingCandidates = &policyclient.PolicyStatusError{Status: 400, Message: "no eligible candidates: refusal-only models need a refusal signal"}

type scriptedDecider struct {
	queries []policy.Query
	decide  func(policy.Query) (policy.Result, error)
}

func (d *scriptedDecider) Decide(_ context.Context, query policy.Query) (policy.Result, error) {
	d.queries = append(d.queries, query)
	return d.decide(query)
}

func rejectWhenOnlySidecarRejectedModelsRemain(result policy.Result) func(policy.Query) (policy.Result, error) {
	return func(query policy.Query) (policy.Result, error) {
		for _, candidate := range query.Candidates {
			if candidate.CatalogID != sidecarRejectedModel {
				return result, nil
			}
		}
		return policy.Result{}, errSidecarRejectsRemainingCandidates
	}
}

func offeredCatalogIDs(query policy.Query) []string {
	ids := make([]string, 0, len(query.Candidates))
	for _, candidate := range query.Candidates {
		ids = append(ids, candidate.CatalogID)
	}
	return ids
}

func newAutomaticExclusionSidecar(t *testing.T, deployed []string, available map[string]struct{}, decide func(policy.Query) (policy.Result, error)) (*policy.SidecarRouter, *scriptedDecider) {
	t.Helper()
	decider := &scriptedDecider{decide: decide}
	return policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: router.StrategyHMM}, decider,
		policy.NewResolver(set(deployed...), available, catalogRosterID, policy.ManagedProviderPolicy())), decider
}

var lowGroupHaikuResult = policy.Result{
	SchemaVersion: policy.SchemaVersionV1,
	Model:         automaticallyWithdrawnModel,
	Provider:      providers.ProviderAnthropic,
	PolicyGroup:   "low",
}

func TestSidecarRouterRetriesWithoutAutomaticExclusionsWhenSidecarRejectsRemainingCandidates(t *testing.T) {
	sidecar, decider := newAutomaticExclusionSidecar(t,
		[]string{automaticallyWithdrawnModel, "gpt-4.1-mini", sidecarRejectedModel},
		set(providers.ProviderAnthropic, providers.ProviderOpenAI, providers.ProviderAllModels),
		rejectWhenOnlySidecarRejectedModelsRemain(lowGroupHaikuResult),
	)
	var logs bytes.Buffer
	ctx := observability.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil)))

	decision, err := sidecar.Route(ctx, router.Request{
		Candidates: router.Candidates{
			AutomaticExcludedModels: set(automaticallyWithdrawnModel, "gpt-4.1-mini"),
		},
	})

	require.Equal(t, []string{sidecarRejectedModel}, offeredCatalogIDs(decider.queries[0]),
		"the first offer must reproduce the incident: only the models the sidecar rejects")
	require.NoError(t, err, "a sidecar rejection of the withdrawn pool must not surface as a strategy outage")
	require.NotErrorIs(t, err, router.ErrStrategyUnavailable)
	assert.Equal(t, automaticallyWithdrawnModel, decision.Model)
	assert.Equal(t, providers.ProviderAnthropic, decision.Provider)
	require.Len(t, decider.queries, 2, "exactly one retry with the automatic exclusions relaxed")
	assert.ElementsMatch(t, []string{automaticallyWithdrawnModel, "gpt-4.1-mini", sidecarRejectedModel}, offeredCatalogIDs(decider.queries[1]))
	assert.Equal(t, decider.queries[0].RouteID, decider.queries[1].RouteID, "the retry is the same route")
	assert.ElementsMatch(t, []string{automaticallyWithdrawnModel, "gpt-4.1-mini", sidecarRejectedModel}, decision.Metadata.CandidateModels)

	var entries []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal(line, &entry), "log line %q", line)
		entries = append(entries, entry)
	}
	var relaxed map[string]any
	for _, entry := range entries {
		if entry["msg"] == "Policy router relaxed automatic exclusions after sidecar rejection" {
			relaxed = entry
		}
	}
	require.NotNil(t, relaxed, "the relaxation is logged; got %s", logs.String())
	assert.Equal(t, "WARN", relaxed["level"])
	assert.Equal(t, "hmm", relaxed["strategy"])
	assert.Equal(t, errSidecarRejectsRemainingCandidates.Error(), relaxed["err"])
	assert.EqualValues(t, 1, relaxed["first_candidate_count"])
	assert.EqualValues(t, 3, relaxed["candidate_count"])
	assert.Equal(t, automaticallyWithdrawnModel+","+sidecarRejectedModel+","+gpt41Mini, relaxed["candidates"])
	assert.Equal(t, automaticallyWithdrawnModel+","+gpt41Mini, relaxed["relaxed_automatic_excluded"])
	_, stillWithheld := relaxed["excluded_"+string(policy.ExclusionAutomaticDisabled)]
	assert.False(t, stillWithheld, "the relaxed offer withholds nothing automatically")
}

const gpt41Mini = "gpt-4.1-mini"

func TestSidecarRouterRelaxedRetryKeepsEveryHardExclusion(t *testing.T) {
	const (
		opus          = "claude-opus-4-8"
		olderSonnet   = "claude-sonnet-4-6"
		textOnlyModel = "deepseek/deepseek-v4-flash"
	)
	sidecar, decider := newAutomaticExclusionSidecar(t,
		[]string{automaticallyWithdrawnModel, "claude-sonnet-5", opus, olderSonnet, gpt41Mini, textOnlyModel, sidecarRejectedModel},
		set(providers.ProviderAnthropic, providers.ProviderWafer, providers.ProviderAllModels),
		rejectWhenOnlySidecarRejectedModelsRemain(lowGroupHaikuResult),
	)

	excludedModels := set(opus)
	decision, err := sidecar.Route(context.Background(), router.Request{
		HasImages:        true,
		ImageCount:       1,
		EnabledProviders: set(providers.ProviderAnthropic, providers.ProviderWafer, providers.ProviderAllModels),
		Candidates: router.Candidates{
			AutomaticExcludedModels:       set(automaticallyWithdrawnModel, "claude-sonnet-5", opus, olderSonnet, gpt41Mini, textOnlyModel),
			ExcludedModels:                excludedModels,
			SafetyExcludedModels:          set(olderSonnet),
			UnsignedHistoryExcludedModels: set("claude-sonnet-5"),
		},
	})

	require.Equal(t, []string{sidecarRejectedModel}, offeredCatalogIDs(decider.queries[0]))
	require.NoError(t, err)
	require.Len(t, decider.queries, 2)
	assert.Equal(t, []string{automaticallyWithdrawnModel, sidecarRejectedModel}, offeredCatalogIDs(decider.queries[1]),
		"the retry re-offers only the automatically withdrawn model; hard, safety, unsigned-history, image-ineligible and credential-less exclusions stay")
	assert.Equal(t, automaticallyWithdrawnModel, decision.Model)
	assert.Equal(t, []string{automaticallyWithdrawnModel, sidecarRejectedModel}, decision.Metadata.CandidateModels)
	require.Equal(t, set(opus), excludedModels, "the relaxed retry must not mutate the caller's hard exclusions")
}

func TestSidecarRouterDoesNotRelaxAutomaticExclusionsForPolicyPinFailure(t *testing.T) {
	sidecar, decider := newAutomaticExclusionSidecar(t,
		[]string{automaticallyWithdrawnModel, sidecarRejectedModel},
		set(providers.ProviderAnthropic, providers.ProviderAllModels),
		func(policy.Query) (policy.Result, error) {
			return policy.Result{}, fmt.Errorf("policy sidecar status 400: %w", router.ErrPolicyPinUnavailable)
		},
	)

	_, err := sidecar.Route(context.Background(), router.Request{
		Candidates: router.Candidates{AutomaticExcludedModels: set(automaticallyWithdrawnModel)},
	})

	require.ErrorIs(t, err, router.ErrPolicyPinUnavailable)
	require.NotErrorIs(t, err, router.ErrStrategyUnavailable)
	require.Len(t, decider.queries, 1, "a policy pin failure is not a candidate-set problem")
}

func TestSidecarRouterDoesNotRetryWithoutAutomaticExclusionDiagnostics(t *testing.T) {
	t.Run("withdrawn model is also hard excluded", func(t *testing.T) {
		sidecar, decider := newAutomaticExclusionSidecar(t,
			[]string{automaticallyWithdrawnModel, sidecarRejectedModel},
			set(providers.ProviderAnthropic, providers.ProviderAllModels),
			rejectWhenOnlySidecarRejectedModelsRemain(lowGroupHaikuResult),
		)

		_, err := sidecar.Route(context.Background(), router.Request{
			Candidates: router.Candidates{
				ExcludedModels:          set(automaticallyWithdrawnModel),
				AutomaticExcludedModels: set(automaticallyWithdrawnModel),
			},
		})

		require.ErrorIs(t, err, router.ErrStrategyUnavailable)
		require.Len(t, decider.queries, 1, "nothing was withdrawn by the automatic exclusion, so there is nothing to relax")
	})

	t.Run("automatically excluded model is not deployed", func(t *testing.T) {
		sidecar, decider := newAutomaticExclusionSidecar(t,
			[]string{automaticallyWithdrawnModel, sidecarRejectedModel},
			set(providers.ProviderAnthropic, providers.ProviderAllModels),
			rejectWhenOnlySidecarRejectedModelsRemain(lowGroupHaikuResult),
		)

		_, err := sidecar.Route(context.Background(), router.Request{
			Candidates: router.Candidates{
				ExcludedModels:          set(automaticallyWithdrawnModel),
				AutomaticExcludedModels: set("not-a-deployed-model"),
			},
		})

		require.ErrorIs(t, err, router.ErrStrategyUnavailable)
		require.Len(t, decider.queries, 1)
	})
}

func TestSidecarRouterDoesNotRetryWhenRelaxingAddsNoCandidate(t *testing.T) {
	sharedRoster := func(catalog.Model) string { return "shared-roster" }
	decider := &scriptedDecider{decide: func(policy.Query) (policy.Result, error) {
		return policy.Result{}, errSidecarRejectsRemainingCandidates
	}}
	sidecar := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: router.StrategyHMM}, decider,
		policy.NewResolver(set(automaticallyWithdrawnModel, "claude-sonnet-5"), set(providers.ProviderAnthropic), sharedRoster, policy.ManagedProviderPolicy()))

	_, err := sidecar.Route(context.Background(), router.Request{
		Candidates: router.Candidates{AutomaticExcludedModels: set(automaticallyWithdrawnModel)},
	})

	require.ErrorIs(t, err, router.ErrStrategyUnavailable)
	require.Len(t, decider.queries, 1, "re-admitting the withdrawn model would only yield an ambiguous roster, so the sidecar is not asked again")
}
