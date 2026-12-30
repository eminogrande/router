package policy

import (
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func (r *Resolver) hasBinding(req router.Request, id string, providerSet, gateways map[string]struct{}) bool {
	if len(gateways) > 0 {
		return len(gatewayBindings(id, gateways, req.CustomBindings)) > 0
	}
	allowedBindings, _ := r.providerBindings(id, providerSet, r.allowedProviders(providerSet), req)
	return len(allowedBindings) > 0
}

func imageEligibleBindings(bindings []catalog.IndexedBinding, imageCount int) []catalog.IndexedBinding {
	if imageCount <= 0 {
		return bindings
	}
	filtered := make([]catalog.IndexedBinding, 0, len(bindings))
	for _, binding := range bindings {
		if binding.AcceptsImageCount(imageCount) {
			filtered = append(filtered, binding)
		}
	}
	return filtered
}

func (r ResolvedCandidates) BindingForSelection(armID, rosterID string) (Binding, bool) {
	if armID != "" {
		lookup, effort := splitEffort(armID)
		if binding, ok := r.ByArmID[lookup]; ok {
			binding.Effort = effort
			return binding, ok
		}
	}
	lookup, effort := splitEffort(rosterID)
	binding, ok := r.ByRosterID[lookup]
	if ok {
		binding.Effort = effort
	}
	return binding, ok
}

func splitEffort(armID string) (string, string) {
	for i := len(armID) - 1; i > 0; i-- {
		if armID[i] == ':' {
			suffix := armID[i+1:]
			if router.CanonicalizeEffort(suffix) == suffix && router.IsValidEffort(suffix) {
				return armID[:i], suffix
			}
			return armID, ""
		}
	}
	return armID, ""
}

func (r *Resolver) providerSets(req router.Request) (enabled, policyAllowed map[string]struct{}) {
	enabled = r.enabledProviders(req)
	policyAllowed = r.policyAllowedFor(enabled, req.GatewayProviders)
	return enabled, policyAllowed
}

func (r *Resolver) policyAllowedFor(providerSet, gateways map[string]struct{}) map[string]struct{} {
	if len(gateways) > 0 {
		return nil
	}
	return r.allowedProviders(providerSet)
}

func (r *Resolver) enabledProviders(req router.Request) map[string]struct{} {
	if req.EnabledProviders != nil {
		return req.EnabledProviders
	}
	return r.available
}

func (r *Resolver) windowDecisive(req router.Request, diagnostics []Diagnostic, providerSet, gateways map[string]struct{}) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Reason == ExclusionContextWindow && r.hasBinding(req, diagnostic.CatalogID, providerSet, gateways) {
			return true
		}
	}
	return false
}
