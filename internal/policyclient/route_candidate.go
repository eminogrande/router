package policyclient

import (
	"weave-os/router/internal/router/policy"
)

type routeCandidate struct {
	RosterID                  string                       `json:"roster_id"`
	CatalogID                 string                       `json:"catalog_id"`
	Provider                  string                       `json:"provider"`
	UpstreamID                string                       `json:"upstream_id"`
	EndpointPlan              string                       `json:"endpoint_plan,omitempty"`
	PreferenceRank            *int                         `json:"preference_rank,omitempty"`
	InputUSDPer1M             float64                      `json:"input_usd_per_1m"`
	OutputUSDPer1M            float64                      `json:"output_usd_per_1m"`
	EstimatedCostUSD          float64                      `json:"estimated_cost_usd"`
	CacheReadMultiplier       float64                      `json:"cache_read_multiplier"`
	MarginalCostFactor        float64                      `json:"marginal_cost_factor"`
	EffectiveInputUSDPer1M    float64                      `json:"effective_input_usd_per_1m"`
	EffectiveOutputUSDPer1M   float64                      `json:"effective_output_usd_per_1m"`
	EffectiveEstimatedCostUSD float64                      `json:"effective_estimated_cost_usd"`
	Capabilities              policy.CandidateCapabilities `json:"capabilities"`

	ArmID                        string `json:"arm_id,omitempty"`
	BindingIndex                 *int   `json:"binding_index,omitempty"`
	Endpoint                     string `json:"endpoint,omitempty"`
	ModelRevision                string `json:"model_revision,omitempty"`
	ReasoningConfigurationSHA256 string `json:"reasoning_configuration_sha256,omitempty"`
	ToolConfigurationSHA256      string `json:"tool_configuration_sha256,omitempty"`
}

func routeCandidates(candidates []policy.Candidate) []routeCandidate {
	result := make([]routeCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		wireCandidate := routeCandidate{
			RosterID:                  candidate.RosterID,
			CatalogID:                 candidate.CatalogID,
			Provider:                  candidate.Provider,
			UpstreamID:                candidate.UpstreamID,
			EndpointPlan:              candidate.EndpointPlan,
			PreferenceRank:            candidate.PreferenceRank,
			InputUSDPer1M:             candidate.InputUSDPer1M,
			OutputUSDPer1M:            candidate.OutputUSDPer1M,
			EstimatedCostUSD:          candidate.EstimatedCostUSD,
			CacheReadMultiplier:       candidate.CacheReadMultiplier,
			MarginalCostFactor:        candidate.MarginalCostFactor,
			EffectiveInputUSDPer1M:    candidate.EffectiveInputUSDPer1M,
			EffectiveOutputUSDPer1M:   candidate.EffectiveOutputUSDPer1M,
			EffectiveEstimatedCostUSD: candidate.EffectiveEstimatedCostUSD,
			Capabilities:              candidate.Capabilities,
		}
		result = append(result, wireCandidate)
	}
	return result
}
