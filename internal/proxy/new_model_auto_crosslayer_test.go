package proxy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/modeldiscovery"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
)

type newModelAutoBaseline struct {
	Tasks []struct {
		Name       string `json:"name"`
		Prompt     string `json:"prompt"`
		Domain     string `json:"domain"`
		Unmeasured struct {
			Selected         string   `json:"selected"`
			Served           string   `json:"served"`
			SelectedProvider string   `json:"selected_provider"`
			ServedProvider   string   `json:"served_provider"`
			Attempts         []string `json:"attempts"`
		} `json:"unmeasured"`
		Measured struct {
			Selected         string   `json:"selected"`
			Served           string   `json:"served"`
			SelectedProvider string   `json:"selected_provider"`
			ServedProvider   string   `json:"served_provider"`
			Attempts         []string `json:"attempts"`
		} `json:"measured"`
	} `json:"tasks"`
}

func TestNewModelAutoBaselineReplay(t *testing.T) {
	var baseline newModelAutoBaseline
	newModelAutoFixture(t, "baseline.json", &baseline)
	keys := newModelAutoKeys(newModelAutoCandidate, "route:vendor/new-model-1017:nitro", nil)
	changedWinners := make([]string, 0, 1)

	for _, table := range []string{"pool_unmeasured.json", "pool_measured.json"} {
		t.Run(table, func(t *testing.T) {
			h := startNewModelAutoHarness(t, newModelAutoOptions{table: table, customClient: true})
			for _, task := range baseline.Tasks {
				t.Run(task.Name, func(t *testing.T) {
					want := task.Unmeasured
					if table == "pool_measured.json" {
						want = task.Measured
					}
					result := h.serve(t, task.Prompt, keys)
					require.NoError(t, result.Err)
					require.Len(t, result.Routes, 1)
					require.Empty(t, result.Routes[0].Err)
					require.Equal(t, want.Selected, result.Routes[0].Model)
					require.Equal(t, want.SelectedProvider, result.Routes[0].Provider)
					require.Equal(t, want.Attempts, newModelAutoAttemptProviders(result.Attempts))
					require.Equal(t, want.ServedProvider, result.Response.Header().Get(requestcontext.HeaderRouterProvider))
					require.Equal(t, want.Served, result.Response.Header().Get(requestcontext.HeaderRouterModel))

					require.NotEmpty(t, result.Exchanges)
					initial := result.Exchanges[0]
					require.Equal(t, "auto", initial.Request.RequestedModel)
					require.Empty(t, initial.Request.PreferredModels, "Auto must not be narrowed to a predetermined winner")
					require.Equal(t, []string{newModelAutoIncumbent, newModelAutoCandidate}, newModelAutoCandidateIDs(initial))
					require.Equal(t, want.Selected, initial.Response.Model)
					require.Equal(t, want.SelectedProvider, initial.Response.SelectedProvider)
					require.Equal(t, task.Domain, initial.Response.Debug.Domain)
					require.Contains(t, initial.Response.CandidateScores, newModelAutoCandidate)
					require.Contains(t, initial.Response.CandidateScores, newModelAutoIncumbent)
					require.GreaterOrEqual(t, initial.Response.Timings.RouteMS, initial.Response.Timings.SelectMS)
					require.Zero(t, initial.Response.Timings.EmbedMS)
					require.GreaterOrEqual(t, initial.Response.Debug.Quality, 0.0)

					candidate := newModelAutoCandidateByID(t, initial, newModelAutoCandidate)
					require.Equal(t, newModelAutoCandidate, candidate.RosterID)
					require.Equal(t, newModelAutoCandidate, candidate.UpstreamID)
					require.Equal(t, newModelAutoProviderA, candidate.Provider)
					require.Equal(t, "unknown", candidate.Capabilities.Tier)

					require.Len(t, result.Debits, 1, "a rescued or direct turn is accounted exactly once")
					require.Equal(t, want.Served, newModelAutoRecordField(t, result.Debits[0], "RouterModel"))
					require.Len(t, result.Telemetry, 1)
					require.Equal(t, want.Served, newModelAutoRecordField(t, result.Telemetry[0], "DecisionModel"))
					h.requireNoSecrets(t, result)
				})
			}
		})
	}

	for _, task := range baseline.Tasks {
		if task.Unmeasured.Selected != task.Measured.Selected {
			changedWinners = append(changedWinners, task.Name)
		}
	}
	require.Equal(t, []string{"coding_measurement_changes_the_winner"}, changedWinners,
		"measurement may change only the coding winner; the easy newcomer win and hard incumbent control stay fixed")
}

func TestNewModelAutoInitialEligibilityAndRescueBoundaries(t *testing.T) {
	const easy = "Summarize this short note."
	keys := newModelAutoKeys(newModelAutoCandidate, "route:vendor/new-model-1017:nitro", nil)

	t.Run("excluded_before_scorer", func(t *testing.T) {
		h := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_unmeasured.json", customClient: true})
		result := h.serve(t, easy, keys, newModelAutoExcluded(newModelAutoCandidate))
		require.NoError(t, result.Err)
		require.Equal(t, newModelAutoIncumbent, result.Routes[0].Model)
		require.Equal(t, []string{newModelAutoIncumbent}, newModelAutoCandidateIDs(result.Exchanges[0]))
		require.Equal(t, []string{providers.ProviderMiniMax}, newModelAutoAttemptProviders(result.Attempts))
		h.requireNoSecrets(t, result)
	})

	t.Run("disabled_by_pool_after_go_eligibility", func(t *testing.T) {
		h := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_disabled.json", customClient: true})
		result := h.serve(t, easy, keys)
		require.NoError(t, result.Err)
		require.Equal(t, []string{newModelAutoIncumbent, newModelAutoCandidate}, newModelAutoCandidateIDs(result.Exchanges[0]),
			"Go still offers the binding; the pool owns the explicit disable")
		require.NotContains(t, result.Exchanges[0].Response.CandidateScores, newModelAutoCandidate)
		require.Equal(t, newModelAutoIncumbent, result.Exchanges[0].Response.Model)
		require.Equal(t, []string{providers.ProviderMiniMax}, newModelAutoAttemptProviders(result.Attempts))
		h.requireNoSecrets(t, result)
	})

	t.Run("unavailable_client_is_never_called_and_rescue_serves_incumbent", func(t *testing.T) {
		h := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_unmeasured.json"})
		result := h.serve(t, easy, keys)
		require.NoError(t, result.Err)
		require.Equal(t, newModelAutoCandidate, result.Routes[0].Model, "initial eligibility is binding-based")
		require.Equal(t, []string{providers.ProviderMiniMax}, newModelAutoAttemptProviders(result.Attempts),
			"a route without a client is skipped, then Auto rescues to a callable route")
		require.Equal(t, newModelAutoIncumbent, result.Response.Header().Get(requestcontext.HeaderRouterModel))
		require.Len(t, result.Debits, 1)
		h.requireNoSecrets(t, result)
	})

	t.Run("unavailable_client_rescues_from_anthropic_messages", func(t *testing.T) {
		h := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_unmeasured.json"})
		result := h.serveMessages(t, easy, keys)
		require.NoError(t, result.Err)
		require.Equal(t, newModelAutoCandidate, result.Routes[0].Model)
		require.Equal(t, []string{providers.ProviderMiniMax}, newModelAutoAttemptProviders(result.Attempts))
		require.Equal(t, newModelAutoIncumbent, result.Response.Header().Get(requestcontext.HeaderRouterModel))
		require.Len(t, result.Debits, 1)
		h.requireNoSecrets(t, result)
	})

	t.Run("wrong_credential_fails_closed_without_crossing_bindings", func(t *testing.T) {
		h := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_unmeasured.json", customClient: true})
		result := h.serve(t, easy, newModelAutoKeys("wire-a", "wire-b", dispatch.ErrAuthorizationDenied))
		require.ErrorIs(t, result.Err, dispatch.ErrAuthorizationDenied)
		require.Equal(t, newModelAutoProviderA, result.Routes[0].Provider)
		require.Equal(t, []string{newModelAutoProviderA}, newModelAutoAttemptProviders(result.Attempts))
		require.Equal(t, "new-model-key-a", result.Attempts[0].ExternalKeyID)
		require.Equal(t, "new_model_binding_a", result.Attempts[0].Credential)
		require.Contains(t, result.Attempts[0].Outcome, "authorization denied")
		require.Empty(t, result.Debits, "a pre-I/O funding denial is not a served turn")
		h.requireNoSecrets(t, result)
	})

	t.Run("upstream_failure_rescues_to_independent_binding", func(t *testing.T) {
		h := startNewModelAutoHarness(t, newModelAutoOptions{
			table: "pool_unmeasured.json", customClient: true,
			failures: map[string]error{newModelAutoProviderA: newModelAutoServiceUnavailable()},
		})
		result := h.serve(t, easy, keys)
		require.NoError(t, result.Err)
		require.Equal(t, newModelAutoProviderA, result.Routes[0].Provider)
		require.Equal(t, []string{newModelAutoProviderA, newModelAutoProviderB}, newModelAutoAttemptProviders(result.Attempts))
		require.Equal(t, "upstream_status_503", result.Attempts[0].Outcome)
		require.Equal(t, "ok", result.Attempts[1].Outcome)
		require.Equal(t, newModelAutoCandidate, result.Attempts[0].WireModel)
		require.Equal(t, "route:vendor/new-model-1017:nitro", result.Attempts[1].WireModel)
		require.Equal(t, newModelAutoProviderB, result.Response.Header().Get(requestcontext.HeaderRouterProvider))
		require.Len(t, result.Debits, 1)
		require.Len(t, result.Telemetry, 1)
		h.requireNoSecrets(t, result)
	})
}

func TestNewModelAutoHealthyAliasKeepsTheScore(t *testing.T) {
	const coding = "Refactor this Python function and fix the failing test."
	h := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_measured.json", customClient: true})
	first := h.serve(t, coding, newModelAutoKeys("healthy-alias-a", "healthy-alias-b", nil))
	second := h.serve(t, coding, newModelAutoKeys("route:vendor/new-model-1017:nitro", "healthy-alias-b-2", nil))
	require.NoError(t, first.Err)
	require.NoError(t, second.Err)
	require.Equal(t, first.Exchanges[0].Response.CandidateScores, second.Exchanges[0].Response.CandidateScores)
	require.Equal(t, first.Exchanges[0].Response.Debug.Quality, second.Exchanges[0].Response.Debug.Quality)
	require.Equal(t, first.Routes[0].Model, second.Routes[0].Model)
	require.Equal(t, "healthy-alias-a", first.Attempts[0].WireModel)
	require.Equal(t, "route:vendor/new-model-1017:nitro", second.Attempts[0].WireModel)
	require.Equal(t, newModelAutoCandidate, newModelAutoCandidateByID(t, second.Exchanges[0], newModelAutoCandidate).CatalogID)
}

func TestNewModelAutoBuildsNeverShareAScore(t *testing.T) {
	const easy = "Summarize this short note."
	models := []string{newModelAutoIncumbent, newModelAutoCandidate, newModelAutoOtherBuild}
	keys := []*auth.ExternalAPIKey{
		{ID: "build-key-a", InstallationID: newModelAutoInstallationID, Provider: newModelAutoProviderA, Plaintext: []byte(newModelAutoSecretA),
			BaseURL: "https://binding-a.invalid/v1", ModelAliases: map[string]string{newModelAutoCandidate: "wire-1017-a", newModelAutoOtherBuild: "wire-1214-a"}},
		{ID: "build-key-b", InstallationID: newModelAutoInstallationID, Provider: newModelAutoProviderB, Plaintext: []byte(newModelAutoSecretB),
			BaseURL: "https://binding-b.invalid/v1", ModelAliases: map[string]string{newModelAutoCandidate: "wire-1017-b", newModelAutoOtherBuild: "wire-1214-b"}},
	}
	measured := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_measured.json", models: models, customClient: true})
	unmeasured := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_unmeasured.json", models: models, customClient: true})
	measuredResult := measured.serve(t, easy, keys)
	unmeasuredResult := unmeasured.serve(t, easy, keys)
	require.NoError(t, measuredResult.Err)
	require.NoError(t, unmeasuredResult.Err)

	measuredScores := measuredResult.Exchanges[0].Response.CandidateScores
	unmeasuredScores := unmeasuredResult.Exchanges[0].Response.CandidateScores
	require.NotEqual(t, measuredScores[newModelAutoCandidate], measuredScores[newModelAutoOtherBuild])
	require.Equal(t, unmeasuredScores[newModelAutoOtherBuild], measuredScores[newModelAutoOtherBuild],
		"the unmeasured build keeps the newcomer default instead of inheriting the measured build")
	require.Equal(t, unmeasuredScores[newModelAutoCandidate], unmeasuredScores[newModelAutoOtherBuild],
		"with neither build measured, both receive the same newcomer default")
	measured.requireNoSecrets(t, measuredResult)
	unmeasured.requireNoSecrets(t, unmeasuredResult)
}

func TestNewModelAutoDiscoveryCanonicalizesAliasesButNotBuilds(t *testing.T) {
	offered := []struct {
		Provider string `json:"provider"`
		ID       string `json:"id"`
	}{
		{Provider: "binding_a", ID: newModelAutoCandidate},
		{Provider: "binding_b", ID: "route:vendor/new-model-1017:nitro"},
		{Provider: "binding_a", ID: newModelAutoOtherBuild},
	}
	for _, entry := range offered {
		findings := modeldiscovery.Compare(entry.Provider, []modeldiscovery.Offered{{ID: entry.ID}}, nil)
		require.Len(t, findings.Unbound, 1, "a synthetic model has no catalog binding before lifecycle adoption")
		require.Equal(t, entry.ID, findings.Unbound[0].Offered.ID)
	}

	h := startNewModelAutoHarness(t, newModelAutoOptions{table: "pool_unmeasured.json", customClient: true})
	payload, err := json.Marshal(map[string]any{"offered": offered})
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, h.serverURL+"/discovery", strings.NewReader(string(payload)))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	var discovered struct {
		Models []struct {
			Provider     string `json:"provider"`
			AdvertisedID string `json:"advertised_id"`
			CatalogID    string `json:"catalog_id"`
			IdentityKey  string `json:"identity_key"`
		} `json:"models"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&discovered))
	require.Len(t, discovered.Models, 3)
	require.Equal(t, newModelAutoCandidate, discovered.Models[0].CatalogID)
	require.Equal(t, newModelAutoCandidate, discovered.Models[1].CatalogID)
	require.Equal(t, discovered.Models[0].IdentityKey, discovered.Models[1].IdentityKey)
	require.Equal(t, newModelAutoOtherBuild, discovered.Models[2].CatalogID)
	require.NotEqual(t, discovered.Models[0].IdentityKey, discovered.Models[2].IdentityKey)
}

func newModelAutoCandidateByID(t *testing.T, exchange newModelAutoExchange, id string) newModelAutoBridgeCandidate {
	t.Helper()
	for _, candidate := range exchange.Request.Candidates {
		if candidate.CatalogID == id {
			return candidate
		}
	}
	t.Fatalf("candidate %q absent from scorer input", id)
	return newModelAutoBridgeCandidate{}
}
