package credentials

import (
	"sort"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"
)

func GatewayProviders(keys []*auth.ExternalAPIKey) map[string]struct{} {
	var out map[string]struct{}
	for _, key := range keys {
		if len(key.Plaintext) == 0 || !providers.IsGateway(key.Provider) {
			continue
		}
		if out == nil {
			out = make(map[string]struct{}, len(keys))
		}
		out[key.Provider] = struct{}{}
	}
	return out
}

func CustomBindings(keys []*auth.ExternalAPIKey) map[string][]string {
	return AliasedBindings(keys, false)
}

func AliasedBindings(keys []*auth.ExternalAPIKey, includeRetired bool) map[string][]string {
	var out map[string][]string
	for _, key := range keys {
		if len(key.Plaintext) == 0 || providers.IsRetired(key.Provider) {
			continue
		}
		for model := range key.ModelAliases {
			id, ok := bindingID(key.Provider, model, includeRetired)
			if !ok {
				continue
			}
			if out == nil {
				out = make(map[string][]string)
			}
			out[id] = append(out[id], key.Provider)
		}
	}
	for _, provs := range out {
		sort.Strings(provs)
	}
	return out
}

func bindingID(provider, id string, retired bool) (string, bool) {
	model, known := catalog.ByID(id)
	if providers.CustomProtocol(provider) != "" {
		return id, !known || model.ID != id || !model.ForceModelOnly && model.Tier != catalog.TierUnknown
	}
	return model.ID, known && (retired || model.Tier != catalog.TierUnknown)
}
