package policy

import (
	"maps"
	"slices"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func (r *Resolver) modelIDs(req router.Request) []string {
	ids := r.deployed
	if len(req.CustomBindings) > 0 && len(req.GatewayProviders) == 0 {
		ids = make(map[string]struct{}, len(r.deployed)+len(req.CustomBindings))
		maps.Copy(ids, r.deployed)
		catalog.AddEndpointModels(ids, req.EnabledProviders, req.CustomBindings)
	}
	return slices.Sorted(maps.Keys(ids))
}

func modelForRequest(id string, req router.Request) (catalog.Model, bool) {
	m, known := catalog.ByID(id)
	if known && m.ID == id {
		return m, true
	}
	if len(req.CustomBindings[id]) > 0 && !req.ProductEligibility.Restricts() && len(req.GatewayProviders) == 0 {
		return catalog.Model{ID: id, Source: catalog.SourceUnknown}, true
	}
	return m, known
}
