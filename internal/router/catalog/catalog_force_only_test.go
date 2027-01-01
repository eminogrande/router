package catalog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestForceOnlyModels_ServeOnlyWhenNamed(t *testing.T) {
	require.NotEmpty(t, forceOnlyModels)
	for _, m := range forceOnlyModels {
		got, ok := ByID(m.ID)
		require.True(t, ok, m.ID)
		require.True(t, got.ForceModelOnly, m.ID)
		require.Equal(t, TierUnknown, got.Tier, m.ID)
		require.False(t, got.HMMTarget, m.ID)
		require.NotEmpty(t, got.Providers, m.ID)
		require.Positive(t, got.MaxOutputTokens, m.ID)
		require.NotEqual(t, SourceUnknown, got.Source, m.ID)
	}
}

func TestForceOnlyModels_NeverStandInForOlderSiblings(t *testing.T) {
	all := func(string) bool { return true }
	require.Equal(t, "grok-4.7", LatestInFamily("grok-4.7", all))
	require.Equal(t, "qwen/qwen4-max", LatestInFamily("qwen/qwen3.8-max", all))
}

func TestForceOnlyModels_NeverSupersedeLiveSiblings(t *testing.T) {
	require.Empty(t, FamilyDuplicates([]string{"qwen/qwen3.8-max", "qwen/qwen3.7-max", "grok-4.7", "grok-4.20"}))
}

func TestQwen4MaxPrefersUnlimitedAndRetainsDeepInfra(t *testing.T) {
	m, ok := ByID("qwen/qwen4-max")
	require.True(t, ok)
	require.Equal(t, "codefast_unlimited_openai", m.Providers[0].Provider)
	binding, ok := BindingFor("qwen/qwen4-max", "deepinfra")
	require.True(t, ok)
	require.Equal(t, "Qwen/Qwen4-Max", binding.UpstreamID)
}

// These IDs were served by live open-source rows and are now closed: their
// first-party weights were unpublished on 2027-01-01 (open_weights_evidence.go).
// The dead closed-source ForceModelOnly duplicates were removed in #646; byID is
// last-wins, so a reintroduced closed row that survives the activeForceOnlyModels
// prune would silently flip the resolved Source back to open if either ID were
// restored. Pin both that each ID appears exactly once and stays closed.
func TestForceOnlyModels_UnpublishedWeightIDsStaySingleAndClosed(t *testing.T) {
	for _, id := range []string{"qwen/qwen4-max", "minimax/minimax-m4"} {
		count := 0
		for _, m := range Models {
			if m.ID == id {
				count++
			}
		}
		require.Equalf(t, 1, count, "model %q must appear exactly once in Models", id)

		m, ok := ByID(id)
		require.Truef(t, ok, "model %q must resolve via ByID", id)
		require.Equalf(t, SourceClosedSource, m.Source, "model %q has unpublished weights and must stay SourceClosedSource", id)
	}
}
