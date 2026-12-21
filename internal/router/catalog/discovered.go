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
		model.Providers = append(model.Providers, discoveredBindings[model.ID]...)
		if len(model.Providers) == 0 {
			continue
		}
		out = append(out, model)
	}
	return append(out, discoveredModels...)
}
