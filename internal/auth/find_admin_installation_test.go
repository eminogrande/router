package auth_test

import (
	"context"
	"testing"

	"weave-os/router/internal/auth"

	"github.com/stretchr/testify/require"
)

type recordingInstallationRepo struct {
	auth.InstallationRepository
	created int
}

func (r *recordingInstallationRepo) Create(context.Context, auth.CreateInstallationParams) (*auth.Installation, error) {
	r.created++
	return &auth.Installation{ID: "created"}, nil
}

func (r *recordingInstallationRepo) ListForExternalID(_ context.Context, externalID string) ([]*auth.Installation, error) {
	if externalID != auth.AdminInstallationExternalID {
		return nil, nil
	}
	return []*auth.Installation{{ID: "admin-installation"}}, nil
}

func TestFindAdminInstallationReadsWithoutCreating(t *testing.T) {
	repo := &recordingInstallationRepo{}
	svc := auth.NewService(repo, nil, nil, nil, auth.NoOpAPIKeyCache{}, nil, nil)
	found, ok, err := svc.FindAdminInstallation(context.Background())
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "admin-installation", found.ID)
	require.Zero(t, repo.created, "the read-only lookup must not create an installation")
}

func TestFindAdminInstallationWithoutRepositoryIsUnknown(t *testing.T) {
	svc := auth.NewService(nil, nil, nil, nil, auth.NoOpAPIKeyCache{}, nil, nil)
	found, ok, err := svc.FindAdminInstallation(context.Background())
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, found)
}
