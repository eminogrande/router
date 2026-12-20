package catalog

import "weave-os/router/internal/providers"

func endpointProviders(id string, available map[string]struct{}, custom map[string][]string) []string {
	var ids []string
	for _, provider := range custom[id] {
		if _, ok := available[provider]; ok && providers.CustomProtocol(provider) != "" {
			ids = append(ids, provider)
		}
	}
	return ids
}

func AddEndpointModels(ids map[string]struct{}, available map[string]struct{}, custom map[string][]string) {
	for id := range custom {
		if len(endpointProviders(id, available, custom)) > 0 {
			ids[id] = struct{}{}
		}
	}
}
