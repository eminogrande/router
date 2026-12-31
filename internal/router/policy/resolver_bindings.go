package policy

import (
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func (r *Resolver) hasBinding(req router.Request, id string, providerSet, gateways map[string]struct{}) bool {
	return len(r.bindingsFor(req, id, providerSet, gateways)) > 0
}

func (r *Resolver) bindingsFor(req router.Request, id string, providerSet, gateways map[string]struct{}) []catalog.IndexedBinding {
	if len(gateways) > 0 {
		return gatewayBindings(id, gateways, req.CustomBindings)
	}
	allowedBindings, _ := r.providerBindings(id, providerSet, r.allowedProviders(providerSet), req)
	return allowedBindings
}

func (r *Resolver) rejectsImages(req router.Request, id string, bindings []catalog.IndexedBinding) bool {
	if len(bindings) == 0 || (req.ImageCount <= 0 && !req.HasImages) {
		return false
	}
	if _, textOnly := r.imageLow[id]; textOnly {
		return true
	}
	return len(imageEligibleBindings(bindings, req.ImageCount)) == 0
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

func (r *Resolver) windowExclusionReason(req router.Request, id string, imageLimitExcluded bool, providerSet, gateways map[string]struct{}) ExclusionReason {
	if imageLimitExcluded || r.rejectsImages(req, id, r.bindingsFor(req, id, providerSet, gateways)) {
		return ExclusionImageLimit
	}
	return ExclusionContextWindow
}

func (r *Resolver) appendWindowExclusionDiagnostics(diagnostics []Diagnostic, req router.Request, id, rosterID string, imageLimitExcluded bool, providerSet, gateways map[string]struct{}) []Diagnostic {
	reason := r.windowExclusionReason(req, id, imageLimitExcluded, providerSet, gateways)
	diagnostics = append(diagnostics, Diagnostic{CatalogID: id, RosterID: rosterID, Reason: reason})
	if reason != ExclusionContextWindow {
		return diagnostics
	}
	if len(gateways) > 0 {
		if len(gatewayBindings(id, gateways, req.CustomBindings)) == 0 {
			return append(diagnostics, Diagnostic{CatalogID: id, RosterID: rosterID, Reason: ExclusionGatewayNotServed})
		}
		return diagnostics
	}
	if _, bindingReason := r.providerBindings(id, providerSet, r.policyAllowedFor(providerSet, gateways), req); bindingReason != "" {
		return append(diagnostics, Diagnostic{CatalogID: id, RosterID: rosterID, Reason: bindingReason})
	}
	return diagnostics
}

func (r *Resolver) windowDecisive(req router.Request, diagnostics []Diagnostic, providerSet, gateways map[string]struct{}) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Reason == ExclusionContextWindow && r.hasBinding(req, diagnostic.CatalogID, providerSet, gateways) {
			return true
		}
	}
	return false
}
