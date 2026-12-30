package policy

import (
	"errors"
	"fmt"
	"slices"

	"weave-os/router/internal/router"
)

var ErrNoRoutableModels = errors.New("policy: configuration leaves no routable model")

var ErrGatewayServesNoDeployedModel = fmt.Errorf(
	"policy: no deployed model is aliased by a gateway key: %w", ErrNoRoutableModels)

var ErrNoProviderCredentials = fmt.Errorf(
	"policy: no enabled provider can dispatch any deployed model: %w", ErrNoRoutableModels)

var ErrContextWindowExceeded = errors.New("policy: request context exceeds every eligible model's window")

var ErrImageLimitExceeded = fmt.Errorf(
	"policy: request images exceed every eligible model's per-request image limit: %w", ErrNoRoutableModels)

func IsRequestLimitRejection(err error) bool {
	return errors.Is(err, ErrContextWindowExceeded) || errors.Is(err, ErrImageLimitExceeded)
}

func IsPolicyRejection(err error) bool {
	return IsRequestLimitRejection(err) ||
		errors.Is(err, ErrNoRoutableModels) ||
		errors.Is(err, ErrNoEligibleArm) ||
		router.IsRoutingRejection(err)
}

func emptyCandidateError(resolved ResolvedCandidates) error {
	diagnostics := resolved.Diagnostics
	if resolved.WindowDecisive && slices.ContainsFunc(diagnostics, func(d Diagnostic) bool { return d.Reason == ExclusionContextWindow }) {
		return ErrContextWindowExceeded
	}
	if slices.ContainsFunc(diagnostics, func(d Diagnostic) bool { return d.Reason == ExclusionImageLimit }) {
		return ErrImageLimitExceeded
	}
	if slices.ContainsFunc(diagnostics, func(d Diagnostic) bool { return d.Reason == ExclusionGatewayNotServed }) &&
		!slices.ContainsFunc(diagnostics, func(d Diagnostic) bool {
			return d.Reason != ExclusionGatewayNotServed && d.Reason != ExclusionContextWindow
		}) {
		return ErrGatewayServesNoDeployedModel
	}
	remaining := slices.DeleteFunc(slices.Clone(diagnostics), func(d Diagnostic) bool { return d.Reason == ExclusionContextWindow })
	if slices.ContainsFunc(remaining, isProviderExclusion) &&
		!slices.ContainsFunc(remaining, func(d Diagnostic) bool {
			structural := d.Reason == ExclusionUnmappedRoster || d.Reason == ExclusionUnknownCatalogModel
			return !isProviderExclusion(d) && !structural
		}) {
		return ErrNoProviderCredentials
	}
	return ErrNoRoutableModels
}

func isProviderExclusion(d Diagnostic) bool {
	return d.Reason == ExclusionNoProvider || d.Reason == ExclusionProviderPolicy
}

func armSelectionError(prefix string, err, unavailable error) error {
	if errors.Is(err, ErrNoEligibleArm) {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	return fmt.Errorf("%s: %w: %w", prefix, err, unavailable)
}
