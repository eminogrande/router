package auth_test

import (
	"context"
	"testing"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/flags"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestService_SetInstallationReplyGuidanceActionFirst(t *testing.T) {
	t.Run("opts in preserves unrelated overrides and invalidates the cache", func(t *testing.T) {
		repo := &fakeInstallationRepository{flagOverridesByID: map[string]flags.Overrides{
			"inst-1": {Bools: map[flags.Key]bool{
				flags.KeyReplyGuidanceTerse: true,
				flags.KeyPlannerEnabled:     false,
			}},
		}}
		cache := newRecordingAPIKeyCache()
		notifier := &recordingNotifier{}
		svc := auth.NewService(repo, &fakeAPIKeyRepository{byHash: map[string]fakeKeyRow{}}, nil, nil, cache, nil, frozenClock()).WithInstallationChangeNotifier(notifier)

		enabled := true
		require.NoError(t, svc.SetInstallationReplyGuidanceActionFirst(context.Background(), "ext-1", "inst-1", &enabled))

		stored := repo.flagOverridesByID["inst-1"]
		assert.Equal(t, map[flags.Key]bool{
			flags.KeyReplyGuidanceActionFirst: true,
			flags.KeyReplyGuidanceTerse:       true,
			flags.KeyPlannerEnabled:           false,
		}, stored.Bools)
		assert.Equal(t, "ext-1", repo.boolFlagOverrideExternalByID["inst-1"])
		assert.Equal(t, []string{"inst-1"}, cache.invalidationSnapshot())
		assert.Equal(t, []string{"inst-1"}, notifier.snapshot())
	})

	t.Run("nil clears the action-first key while preserving unrelated flags", func(t *testing.T) {
		repo := &fakeInstallationRepository{flagOverridesByID: map[string]flags.Overrides{
			"inst-1": {Bools: map[flags.Key]bool{
				flags.KeyReplyGuidanceActionFirst:    true,
				flags.KeyReplyGuidanceMinimalChanges: true,
			}},
		}}
		svc := auth.NewService(repo, &fakeAPIKeyRepository{byHash: map[string]fakeKeyRow{}}, nil, nil, auth.NoOpAPIKeyCache{}, nil, frozenClock())

		require.NoError(t, svc.SetInstallationReplyGuidanceActionFirst(context.Background(), "ext-1", "inst-1", nil))

		stored := repo.flagOverridesByID["inst-1"]
		_, hasActionFirst := stored.Bools[flags.KeyReplyGuidanceActionFirst]
		assert.False(t, hasActionFirst)
		assert.Equal(t, map[flags.Key]bool{
			flags.KeyReplyGuidanceMinimalChanges: true,
		}, stored.Bools)
	})

	t.Run("returns disabled error without writing or invalidating", func(t *testing.T) {
		repo := &fakeInstallationRepository{flagOverridesByID: map[string]flags.Overrides{
			"inst-1": {Bools: map[flags.Key]bool{flags.KeyReplyGuidanceActionFirst: true}},
		}}
		cache := newRecordingAPIKeyCache()
		notifier := &recordingNotifier{}
		svc := auth.NewService(repo, &fakeAPIKeyRepository{byHash: map[string]fakeKeyRow{}}, nil, nil, cache, nil, frozenClock()).WithInstallationChangeNotifier(notifier).WithFlagOverridesDisabled(true)

		enabled := false
		err := svc.SetInstallationReplyGuidanceActionFirst(context.Background(), "ext-1", "inst-1", &enabled)

		require.ErrorIs(t, err, auth.ErrFlagOverridesDisabled)
		assert.Equal(t, map[flags.Key]bool{flags.KeyReplyGuidanceActionFirst: true}, repo.flagOverridesByID["inst-1"].Bools)
		assert.Empty(t, cache.invalidationSnapshot())
		assert.Empty(t, notifier.snapshot())
	})

	t.Run("propagates not found without invalidating", func(t *testing.T) {
		repo := &fakeInstallationRepository{updateErr: auth.ErrInstallationNotFound}
		cache := newRecordingAPIKeyCache()
		notifier := &recordingNotifier{}
		svc := auth.NewService(repo, &fakeAPIKeyRepository{byHash: map[string]fakeKeyRow{}}, nil, nil, cache, nil, frozenClock()).WithInstallationChangeNotifier(notifier)

		enabled := true
		err := svc.SetInstallationReplyGuidanceActionFirst(context.Background(), "ext-1", "missing-inst", &enabled)

		require.ErrorIs(t, err, auth.ErrInstallationNotFound)
		assert.Empty(t, cache.invalidationSnapshot())
		assert.Empty(t, notifier.snapshot())
	})
}
