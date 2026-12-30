package auth

import (
	"context"
	"errors"

	"weave-os/router/internal/flags"
)

var ErrFlagOverridesDisabled = errors.New("auth: per-installation flag overrides are disabled")

func (s *Service) SetInstallationReplyGuidanceActionFirst(ctx context.Context, externalID, installationID string, enabled *bool) error {
	if s.flagOverridesDisabled {
		return ErrFlagOverridesDisabled
	}
	if err := s.installations.UpdateBoolFlagOverride(ctx, externalID, installationID, flags.KeyReplyGuidanceActionFirst, enabled); err != nil {
		return err
	}
	s.invalidateInstallation(installationID)
	return nil
}
