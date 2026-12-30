package catalog

import (
	"weave-os/router/internal/providers"
)

type EndpointPlan string

const (
	EndpointPlanIncluded EndpointPlan = "included_subscription"
	EndpointPlanMetered  EndpointPlan = "metered"
	EndpointPlanUnknown  EndpointPlan = "unknown"
)

func EndpointPlanForBinding(binding ProviderBinding) EndpointPlan {
	if bindingIsCodeFastIncluded(binding) {
		return EndpointPlanIncluded
	}
	if providers.CodeFastBillingPool(binding.Provider) == providers.CodeFastPoolUnlimited {
		return EndpointPlanUnknown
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
	var open []Model
	for _, model := range Models {
		if model.Source == SourceOpenSource {
			open = append(open, model)
		}
	}
	return codeFastIncludedModels(open)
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
