package policy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmptyCandidateError_NamesTheGatewayCase(t *testing.T) {
	err := emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "claude-opus-5", Reason: ExclusionGatewayNotServed},
		{CatalogID: "gpt-5.5", Reason: ExclusionGatewayNotServed},
	}})

	require.ErrorIs(t, err, ErrGatewayServesNoDeployedModel)
	assert.ErrorIs(t, err, ErrNoRoutableModels)
}

func TestEmptyCandidateError_MixedReasonsStayGeneric(t *testing.T) {
	// One non-gateway drop means aliases are not the whole story, so pointing
	// the caller at them would send them to fix the wrong setting.
	err := emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "claude-opus-5", Reason: ExclusionGatewayNotServed},
		{CatalogID: "gpt-5.5", Reason: ExclusionRequested},
	}})

	require.ErrorIs(t, err, ErrNoRoutableModels)
	assert.NotErrorIs(t, err, ErrGatewayServesNoDeployedModel)
}

func TestEmptyCandidateError_NoDiagnostics(t *testing.T) {
	assert.ErrorIs(t, emptyCandidateError(ResolvedCandidates{}), ErrNoRoutableModels)
}

func TestEmptyCandidateError_SizeIsNotConfiguration(t *testing.T) {
	// The window error is returned only when a window-excluded model had a
	// binding, so compaction is the client's next step and it can succeed.
	err := emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "claude-opus-5", Reason: ExclusionContextWindow},
		{CatalogID: "gpt-5.5", Reason: ExclusionRequested},
	}, WindowDecisive: true})
	require.ErrorIs(t, err, ErrContextWindowExceeded)
	require.NotErrorIs(t, err, ErrNoRoutableModels)

	// An overflow-admitted model that is unavailable for another reason is
	// not a context-window failure; compaction cannot fix its missing roster.
	err = emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "gpt-6-luna", Reason: ExclusionUnmappedRoster},
	}})
	require.ErrorIs(t, err, ErrNoRoutableModels)
	require.NotErrorIs(t, err, ErrContextWindowExceeded)

	err = emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "gemini-3.1-pro-preview", Reason: ExclusionUnsignedHistory},
	}})
	require.ErrorIs(t, err, ErrNoRoutableModels)
	require.NotErrorIs(t, err, ErrContextWindowExceeded)

	err = emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "gpt-6-luna", Reason: ExclusionGatewayNotServed},
	}})
	assert.ErrorIs(t, err, ErrGatewayServesNoDeployedModel, "a gateway serving nothing is empty at any size")
}

func TestCandidateLogFields_GroupsExclusionsByReason(t *testing.T) {
	fields := candidateLogFields(ResolvedCandidates{
		Candidates: []Candidate{{CatalogID: "gpt-4.1-mini"}, {CatalogID: "gemini-2.5-flash"}},
		Diagnostics: []Diagnostic{
			{CatalogID: "claude-opus-5", Reason: ExclusionRequested},
			{CatalogID: "z-ai/glm-5", Reason: ExclusionContextWindow},
			{CatalogID: "gpt-5.6-terra", Reason: ExclusionRequested},
		},
	})

	assert.Equal(t, []any{
		"candidate_count", 2,
		"candidates", "gpt-4.1-mini,gemini-2.5-flash",
		"excluded_" + string(ExclusionContextWindow), "z-ai/glm-5",
		"excluded_" + string(ExclusionRequested), "claude-opus-5,gpt-5.6-terra",
	}, fields)
}

func TestEmptyCandidateError_NamesMissingProviderCredentials(t *testing.T) {
	// Unkeyed deployments drop every model for want of a provider; telling
	// the caller to widen a model selection would send them to the wrong setting.
	err := emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "claude-opus-5", Reason: ExclusionNoProvider},
		{CatalogID: "deepseek/deepseek-v4.1-flash", Reason: ExclusionProviderPolicy},
		{CatalogID: "gpt-6-luna", Reason: ExclusionUnmappedRoster},
	}})
	require.ErrorIs(t, err, ErrNoProviderCredentials)
	require.ErrorIs(t, err, ErrNoRoutableModels)

	err = emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "claude-opus-5", Reason: ExclusionNoProvider},
		{CatalogID: "gpt-5.5", Reason: ExclusionRequested},
	}})
	require.ErrorIs(t, err, ErrNoRoutableModels)
	require.NotErrorIs(t, err, ErrNoProviderCredentials, "an org exclusion is a model-selection cause")

	err = emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "gpt-6-luna", Reason: ExclusionUnmappedRoster},
	}})
	assert.NotErrorIs(t, err, ErrNoProviderCredentials)
}

func TestEmptyCandidateError_NotAllowlistedIsNotContextWindowExceeded(t *testing.T) {
	err := emptyCandidateError(ResolvedCandidates{Diagnostics: []Diagnostic{
		{CatalogID: "claude-opus-4-8", Reason: ExclusionNotAllowlisted},
		{CatalogID: "claude-haiku-4-5", Reason: ExclusionNotAllowlisted},
	}})
	require.ErrorIs(t, err, ErrNoRoutableModels)
	assert.NotErrorIs(t, err, ErrContextWindowExceeded)
}
