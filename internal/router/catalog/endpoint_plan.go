package catalog

import (
	"slices"

	"weave-os/router/internal/providers"
)

type EndpointPlan string

const (
	EndpointPlanIncluded EndpointPlan = "included_subscription"
	EndpointPlanMetered  EndpointPlan = "metered"
	EndpointPlanUnknown  EndpointPlan = "unknown"
)

func EndpointPlanForBinding(binding ProviderBinding) EndpointPlan {
	unlimited := providers.CodeFastBillingPool(binding.Provider) == providers.CodeFastPoolUnlimited
	if unlimited && !binding.CodeFastIncluded {
		return EndpointPlanUnknown
	}
	if unlimited {
		return EndpointPlanIncluded
	}
	if binding.Price.InputUSDPer1M <= 0 && binding.Price.OutputUSDPer1M <= 0 {
		return EndpointPlanUnknown
	}
	return EndpointPlanMetered
}

func BindingIsVerifiedIncluded(modelID, provider string) bool {
	source, known := SourceFor(modelID)
	if !known || source != SourceOpenSource {
		return false
	}
	binding, known := BindingFor(modelID, provider)
	return known && EndpointPlanForBinding(binding) == EndpointPlanIncluded
}

func VerifiedIncludedOpenModels() []string {
	var ids []string
	for _, model := range Models {
		if model.Source != SourceOpenSource {
			continue
		}
		for _, binding := range model.Providers {
			if EndpointPlanForBinding(binding) == EndpointPlanIncluded {
				ids = append(ids, model.ID)
				break
			}
		}
	}
	slices.Sort(ids)
	return ids
}

func VerifiedIncludedProviders() map[string]struct{} {
	out := map[string]struct{}{}
	for _, model := range Models {
		if model.Source != SourceOpenSource {
			continue
		}
		for _, binding := range model.Providers {
			if EndpointPlanForBinding(binding) == EndpointPlanIncluded {
				out[binding.Provider] = struct{}{}
			}
		}
	}
	return out
}
