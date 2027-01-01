package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/postgres"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/hmm/pinstate"
	"weave-os/router/internal/router/sessionpin"
)

// decidedUsageFixture prepares one session pin row and a report helper whose
// reports carry the decision time of the turn they belong to.
func decidedUsageFixture(t *testing.T) (repo *postgres.SessionPinRepo, key [sessionpin.SessionKeyLen]byte, ctx context.Context, base time.Time) {
	t.Helper()
	pool := testPool(t)
	ctx = context.Background()
	installationID := uuid.New()
	_, err := pool.Exec(ctx, "INSERT INTO router.model_router_installations (id, external_id, name) VALUES ($1, $2, $2)", installationID, installationID.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM router.model_router_installations WHERE id = $1", installationID)
	})
	repo = postgres.NewSessionPinRepo(pool, pinstate.Accessor{})
	id := uuid.New()
	copy(key[:], id[:sessionpin.SessionKeyLen])
	require.NoError(t, repo.Upsert(ctx, sessionpin.Pin{
		SessionKey: key, Role: sessionpin.DefaultRole, InstallationID: installationID, Provider: providers.ProviderAnthropic,
		Model: "claude-sonnet-4-5", Reason: "test", Strategy: router.StrategyHMMEmbedding, TurnCount: 1, PinnedUntil: time.Now().Add(time.Hour),
	}))
	return repo, key, ctx, time.Now().UTC().Truncate(time.Microsecond)
}

// A delayed report for an older forced decision must not overwrite the newer
// snapshot. Ported from weave-os/router#3021 (upstream "fix(proxy): ignore
// stale forced route usage reports").
func TestSessionPinRepo_UpdateUsageAppliesOnlyTheNewestDecidedReport(t *testing.T) {
	repo, key, ctx, firstDecision := decidedUsageFixture(t)
	secondDecision := firstDecision.Add(time.Second)
	report := func(decidedAt time.Time, inputTokens int) error {
		return repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
			Strategy: router.StrategyHMMEmbedding, EndedAt: secondDecision.Add(time.Minute), ServedModel: "claude-sonnet-4-5", ServedProvider: providers.ProviderAnthropic,
			InputTokens: inputTokens, RouteDecidedAt: decidedAt,
		})
	}

	require.NoError(t, report(secondDecision, 24))
	require.ErrorIs(t, report(firstDecision, 11), sessionpin.ErrUsageSuperseded)

	got, found, err := repo.Get(ctx, key, sessionpin.DefaultRole)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 24, got.LastInputTokens, "a late report for an older decision must not overwrite the newer counts")
}

func TestSessionPinRepo_UpdateUsageAppliesTheNewestDecisionWhenItArrivesStampedEarlier(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	firstDecision, secondDecision := base, base.Add(time.Second)
	report := func(decidedAt, endedAt time.Time, inputTokens, outputTokens int) error {
		return repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
			Strategy: router.StrategyHMMEmbedding, EndedAt: endedAt, ServedModel: "claude-sonnet-4-5", ServedProvider: providers.ProviderAnthropic,
			InputTokens: inputTokens, OutputTokens: outputTokens, RouteDecidedAt: decidedAt,
		})
	}

	require.NoError(t, report(firstDecision, base.Add(time.Minute), 11, 0))
	require.NoError(t, report(secondDecision, base, 24, 9))

	got, found, err := repo.Get(ctx, key, sessionpin.DefaultRole)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 24, got.LastInputTokens, "the newest decision's counts must apply even though its report arrived stamped earlier")
	assert.Equal(t, 9, got.LastOutputTokens)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(time.Minute)), "last_turn_ended_at must not move backward")
}

func TestSessionPinRepo_UpdateUsageKeepsTheOutputLimitOnTheNewestDecisionStampedEarlier(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	firstDecision, secondDecision := base, base.Add(time.Second)
	report := func(decidedAt, endedAt time.Time, outputLimitReached bool) error {
		return repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
			Strategy: router.StrategyHMMEmbedding, EndedAt: endedAt, ServedModel: "claude-sonnet-4-5", ServedProvider: providers.ProviderAnthropic,
			OutputLimitReached: outputLimitReached, RouteDecidedAt: decidedAt,
		})
	}

	require.NoError(t, report(firstDecision, base.Add(time.Minute), false))
	require.NoError(t, report(secondDecision, base, true))

	got, found, err := repo.Get(ctx, key, sessionpin.DefaultRole)
	require.NoError(t, err)
	require.True(t, found)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(time.Minute)), "last_turn_ended_at must stay at the earlier-decided, later-stamped turn")
	assert.True(t, got.LastOutputLimitAt.Equal(got.LastTurnEndedAt), "the newest decision's output limit must carry the turn end time")
	assert.NotEmpty(t, candidates.MaxedOutServedModel(got))
}

func TestSessionPinRepo_UpdateUsageClearsTheOutputLimitWhenTheNewestDecisionDidNotHitIt(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	firstDecision, secondDecision := base, base.Add(time.Second)
	report := func(decidedAt, endedAt time.Time, outputLimitReached bool) error {
		return repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
			Strategy: router.StrategyHMMEmbedding, EndedAt: endedAt, ServedModel: "claude-sonnet-4-5", ServedProvider: providers.ProviderAnthropic,
			OutputLimitReached: outputLimitReached, RouteDecidedAt: decidedAt,
		})
	}

	require.NoError(t, report(firstDecision, base.Add(time.Minute), true))
	require.NoError(t, report(secondDecision, base, false))

	got, found, err := repo.Get(ctx, key, sessionpin.DefaultRole)
	require.NoError(t, err)
	require.True(t, found)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(time.Minute)), "last_turn_ended_at must stay at the earlier-decided, later-stamped turn")
	assert.True(t, got.LastOutputLimitAt.IsZero(), "the newest decision did not hit the cap, so the stale cap must clear")
	assert.Empty(t, candidates.MaxedOutServedModel(got))
}

func TestSessionPinRepo_UpsertWithANewStrategyClearsTheDecidedMarker(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	upsert := func(strategy router.Strategy) {
		require.NoError(t, repo.Upsert(ctx, sessionpin.Pin{
			SessionKey: key, Role: sessionpin.DefaultRole, Provider: providers.ProviderAnthropic,
			Model: "claude-sonnet-4-5", Reason: "test", Strategy: strategy, TurnCount: 1, PinnedUntil: time.Now().Add(time.Hour),
		}))
	}
	require.NoError(t, repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
		Strategy: router.StrategyHMMEmbedding, EndedAt: base.Add(time.Hour), ServedModel: "claude-sonnet-4-5", ServedProvider: providers.ProviderAnthropic,
		InputTokens: 5, RouteDecidedAt: base.Add(time.Hour),
	}))

	upsert(router.StrategyHMM)
	require.NoError(t, repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
		Strategy: router.StrategyHMM, EndedAt: base, ServedModel: "claude-sonnet-4-5", ServedProvider: providers.ProviderAnthropic,
		InputTokens: 42, OutputTokens: 7, RouteDecidedAt: base,
	}))

	got, found, err := repo.Get(ctx, key, sessionpin.DefaultRole)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 42, got.LastInputTokens, "a new strategy's marker must not block its first report")
	assert.Equal(t, 7, got.LastOutputTokens)
}
