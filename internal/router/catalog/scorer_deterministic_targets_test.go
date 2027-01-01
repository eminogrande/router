package catalog

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"weave-os/router/internal/router/eligibility"
)

// scorerTarget reads a plain string constant out of the Nuri scorer's source.
// The scorer names its deterministic targets by catalog id, and Go filters
// candidates before the sidecar runs, so a target the open-only product cannot
// offer is an absent candidate that silently degrades to the best eligible
// utility (#662).
func scorerTarget(t *testing.T, file, constant string) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "sidecars", "nuri-scorer", file))
	require.NoError(t, err)
	pattern := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(constant) + ` = "([^"]+)"$`)
	match := pattern.FindStringSubmatch(string(source))
	require.NotNilf(t, match, "%s must name %s as a plain string constant", file, constant)
	return match[1]
}

// Every deterministic scorer target is pinned to the same evidence the open
// pool requires, so neither the Stage-1 greeting rule nor the regressor
// fallback can drift back onto an unpublished-weight model.
func TestScorerDeterministicTargetsAreInTheOpenPool(t *testing.T) {
	targets := map[string]string{
		"stage1.GREETING_MODEL":          scorerTarget(t, "stage1.py", "GREETING_MODEL"),
		"capability_table.DEFAULT_MODEL": scorerTarget(t, "capability_table.py", "DEFAULT_MODEL"),
	}
	for name, target := range targets {
		t.Run(name, func(t *testing.T) {
			model, known := ByID(target)
			require.Truef(t, known, "%s %q must be a catalog model", name, target)
			require.Equalf(t, SourceOpenSource, model.Source, "%s %q must be open-source; a closed target is absent from the open-only pool", name, target)
			require.True(t, PermittedBy(eligibility.MaxOpenSourceOnly, target), "%s %q must pass the Max open-only boundary", name, target)
			evidence, published := publishedWeights[target]
			require.Truef(t, published, "%s %q needs dated published-weight evidence (open_weights_evidence.go)", name, target)
			require.NotEmpty(t, evidence.Repo)
			_, unpublished := unpublishedWeights[target]
			require.False(t, unpublished, "%s %q has unpublished-weight evidence and must not be a scorer target", name, target)
		})
	}
}
