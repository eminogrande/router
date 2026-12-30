package catalog

func withoutProviders(bindings []ProviderBinding, dropped []string) []ProviderBinding {
	kept := make([]ProviderBinding, 0, len(bindings))
	for _, binding := range bindings {
		retired := false
		for _, provider := range dropped {
			if binding.Provider == provider {
				retired = true
				break
			}
		}
		if !retired {
			kept = append(kept, binding)
		}
	}
	return kept
}

func withDiscovered(models []Model) []Model {
	out := make([]Model, 0, len(models)+len(discoveredModels))
	for _, model := range models {
		if dropped, ok := retiredBindings[model.ID]; ok {
			model.Providers = withoutProviders(model.Providers, dropped)
		}
		model.Providers = insertDiscovered(model.Providers, discoveredBindings[model.ID])
		if len(model.Providers) == 0 {
			continue
		}
		out = append(out, model)
	}
	return append(out, discoveredModels...)
}

func insertDiscovered(providers, extra []ProviderBinding) []ProviderBinding {
	if len(extra) == 0 {
		return providers
	}
	at := len(providers)
	for index, binding := range providers {
		if binding.SubscriptionOverflowOnly {
			at = index
			break
		}
	}
	out := make([]ProviderBinding, 0, len(providers)+len(extra))
	out = append(out, providers[:at]...)
	out = append(out, extra...)
	out = append(out, providers[at:]...)
	return out
}
