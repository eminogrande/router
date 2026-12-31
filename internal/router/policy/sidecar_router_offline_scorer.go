package policy

import (
	"context"
	"errors"
	"fmt"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/router"
)

const OfflineScorerSoleCandidateReason = "offline_scorer_sole_candidate"

type SidecarStatusError interface {
	error
	SidecarStatus() (int, bool)
}

type SidecarProtocolError interface {
	error
	SidecarProtocol() bool
}

func (r *SidecarRouter) decideFailure(ctx context.Context, req router.Request, strict ResolvedCandidates, err error) (router.Decision, error) {
	if decision, served := r.offlineScorerDecision(ctx, req, strict, err); served {
		return decision, nil
	}
	if errors.Is(err, router.ErrPolicyPinUnavailable) {
		return router.Decision{}, fmt.Errorf("%s: sidecar decide: %w", r.config.Strategy, err)
	}
	return router.Decision{}, fmt.Errorf("%s: sidecar decide: %w: %w", r.config.Strategy, err, r.config.Unavailable)
}

func isScorerOutage(ctx context.Context, req router.Request, err error) bool {
	if ctx.Err() != nil || isScorerAnswer(err) {
		return false
	}
	return !scorerOwnsTurn(ctx, req)
}

func isScorerAnswer(err error) bool {
	if IsPolicyRejection(err) || errors.Is(err, ErrClassifierWarming) {
		return true
	}
	var answered SidecarStatusError
	if errors.As(err, &answered) {
		return true
	}
	var protocol SidecarProtocolError
	return errors.As(err, &protocol)
}

func keepScorerAnswer(earlier, failure error) error {
	if !isScorerAnswer(earlier) {
		return failure
	}
	return fmt.Errorf("%w (earlier scorer answer: %w)", failure, earlier)
}

func scorerOwnsTurn(ctx context.Context, req router.Request) bool {
	if _, pinned := router.HonouredPolicyPin(ctx); pinned {
		return true
	}
	return req.ForceModel != "" || req.ForceCluster != "" || len(req.ClusterArmOverrides) > 0 ||
		req.ShadowMode || req.Escalation != nil
}

func (r *SidecarRouter) offlineScorerDecision(ctx context.Context, req router.Request, strict ResolvedCandidates, err error) (router.Decision, bool) {
	if !isScorerOutage(ctx, req, err) || len(strict.Candidates) != 1 {
		return router.Decision{}, false
	}
	candidate := strict.Candidates[0]
	binding, ok := strict.BindingForSelection(candidate.ArmID, candidate.RosterID)
	if !ok {
		return router.Decision{}, false
	}
	observability.FromContext(ctx).Warn("Policy scorer is unreachable; serving the sole eligible candidate",
		"strategy", r.config.Strategy,
		"err", err,
		"model", binding.CatalogID,
		"provider", binding.Provider,
		"requested_model", req.RequestedModel,
		"installation_id", req.InstallationID,
	)
	return router.Decision{
		Provider: binding.Provider,
		Model:    binding.CatalogID,
		Effort:   binding.Effort,
		Reason:   OfflineScorerSoleCandidateReason,
		Metadata: &router.RoutingMetadata{
			Strategy:            string(r.config.Strategy),
			CandidateModels:     strict.CandidateModels(),
			CandidateProviders:  strict.CandidateProviders(),
			CandidateArmIDs:     strict.CandidateArmIDs(),
			SelectedArmID:       binding.ArmID,
			SelectedRosterArmID: candidate.RosterID,
			SelectedUpstreamID:  binding.UpstreamID,
			BindingIndex:        binding.BindingIndex,
		},
	}, true
}
