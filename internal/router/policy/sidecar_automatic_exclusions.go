package policy

import (
	"context"
	"errors"
	"slices"
	"strings"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/router"
)

func (r *SidecarRouter) decide(ctx context.Context, req router.Request, query Query, resolved ResolvedCandidates) (Result, ResolvedCandidates, error) {
	res, err := r.decider.Decide(ctx, query)
	if err != nil {
		observability.FromContext(ctx).Error("Policy router sidecar decision failed",
			append([]any{"strategy", r.config.Strategy, "err", err}, candidateLogFields(resolved)...)...)
	}
	relaxed, withheld, retry := r.resolveWithoutAutomaticExclusions(req, resolved)
	if err == nil || errors.Is(err, router.ErrPolicyPinUnavailable) || !retry {
		return res, resolved, err
	}
	observability.FromContext(ctx).Warn("Policy router relaxed automatic exclusions after sidecar rejection",
		append([]any{"strategy", r.config.Strategy, "err", err, "first_candidate_count", len(resolved.Candidates),
			"relaxed_automatic_excluded", strings.Join(withheld, ",")}, candidateLogFields(relaxed)...)...)
	query.Candidates = relaxed.Candidates
	res, retryErr := r.decider.Decide(ctx, query)
	if retryErr != nil {
		return res, relaxed, retryErr
	}
	return res, relaxed, nil
}

func (r *SidecarRouter) resolveWithoutAutomaticExclusions(req router.Request, resolved ResolvedCandidates) (ResolvedCandidates, []string, bool) {
	withheld := automaticallyWithdrawnModels(resolved.Diagnostics)
	if len(withheld) == 0 {
		return resolved, nil, false
	}
	req.Candidates.AutomaticExcludedModels = nil
	relaxed := r.resolver.Resolve(req)
	if len(relaxed.Candidates) <= len(resolved.Candidates) {
		return resolved, nil, false
	}
	return relaxed, withheld, true
}

func automaticallyWithdrawnModels(diagnostics []Diagnostic) []string {
	var withheld []string
	for _, diagnostic := range diagnostics {
		if diagnostic.Reason == ExclusionAutomaticDisabled {
			withheld = append(withheld, diagnostic.CatalogID)
		}
	}
	slices.Sort(withheld)
	return withheld
}
