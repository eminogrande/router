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
	"weave-os/router/internal/routingpolicy"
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

// The force-history row has two writers: the /v1/route/usage report, stamped
// with its decision time, and the served turn's own writeback, which carries no
// stamp. A late retry of an older stamped report must not overwrite a newer
// unstamped served turn that landed in between, even though the retry repeats
// the decision the marker still holds. Every intermediate row state is pinned
// against the explicit timeline below (offsets from base):
//
//	+1s  T1 decided            +10s T1 report arrives (stamped, hit the cap)
//	+11s T2 decided            +20s T2 served-turn writeback (unstamped, no cap)
//	                           +30s T1 report retried, arrival-stamped after T2's writeback
//	                           +40s T2 report arrives (stamped)
func TestSessionPinRepo_UpdateUsageRejectsALateRetryOverANewerUnstampedTurn(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	pool := testPool(t)
	type row struct {
		served     string
		input      int
		output     int
		endedAt    time.Time
		limitAt    time.Time
		decidedAt  time.Time
		maxedModel string
	}
	read := func() row {
		var r row
		require.NoError(t, pool.QueryRow(ctx, `SELECT last_served_model, last_input_tokens, last_output_tokens,
			COALESCE(last_turn_ended_at, 'epoch'), COALESCE(last_output_limit_at, 'epoch'), COALESCE(last_usage_decided_at, 'epoch')
			FROM router.session_pins WHERE session_key = $1 AND role = $2`, key[:], sessionpin.DefaultRole).
			Scan(&r.served, &r.input, &r.output, &r.endedAt, &r.limitAt, &r.decidedAt))
		r.endedAt, r.limitAt, r.decidedAt = r.endedAt.UTC(), r.limitAt.UTC(), r.decidedAt.UTC()
		got, found, err := repo.Get(ctx, key, sessionpin.DefaultRole)
		require.NoError(t, err)
		require.True(t, found)
		r.maxedModel = candidates.MaxedOutServedModel(got)
		return r
	}
	write := func(decidedAt time.Time, stamped bool, endedAt time.Time, model string, inputTokens, outputTokens int, outputLimit bool) error {
		usage := sessionpin.Usage{
			Strategy: router.StrategyHMMEmbedding, EndedAt: endedAt, ServedModel: model, ServedProvider: providers.ProviderAnthropic,
			InputTokens: inputTokens, OutputTokens: outputTokens, OutputLimitReached: outputLimit,
		}
		if stamped {
			usage.RouteDecidedAt = decidedAt
		}
		return repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, usage)
	}
	epoch := time.Unix(0, 0).UTC()

	// +10s: T1's report lands first and records its cap on model-a.
	require.NoError(t, write(base.Add(time.Second), true, base.Add(10*time.Second), "model-a", 11, 0, true))
	assert.Equal(t, row{served: "model-a", input: 11, endedAt: base.Add(10 * time.Second), limitAt: base.Add(10 * time.Second), decidedAt: base.Add(time.Second), maxedModel: "model-a"}, read())

	// +20s: T2's served-turn writeback is newer by arrival and replaces the snapshot.
	require.NoError(t, write(time.Time{}, false, base.Add(20*time.Second), "model-b", 24, 9, false))
	assert.Equal(t, row{served: "model-b", input: 24, output: 9, endedAt: base.Add(20 * time.Second), limitAt: epoch, decidedAt: base.Add(time.Second)}, read(),
		"the unstamped writeback advances the turn end and clears the cap but leaves the decision marker alone")

	// +30s: a retry of T1's report repeats the applied decision and arrives after
	// T2's unstamped writeback. In production both writers stamp EndedAt from the
	// server clock at write time, so a retry that lands behind a newer writeback
	// always carries a later ended time; it must still be rejected without
	// touching the row.
	err := write(base.Add(time.Second), true, base.Add(30*time.Second), "model-a", 11, 0, true)
	require.ErrorIs(t, err, sessionpin.ErrUsageSuperseded)
	assert.Equal(t, row{served: "model-b", input: 24, output: 9, endedAt: base.Add(20 * time.Second), limitAt: epoch, decidedAt: base.Add(time.Second)}, read(),
		"a late retry must not restore the older counts or re-attach the older cap")

	// +40s: T2's own report is strictly newer on the decision clock and applies.
	require.NoError(t, write(base.Add(11*time.Second), true, base.Add(40*time.Second), "model-b", 24, 9, false))
	assert.Equal(t, row{served: "model-b", input: 24, output: 9, endedAt: base.Add(40 * time.Second), limitAt: epoch, decidedAt: base.Add(11 * time.Second)}, read())
}

// The normal forced-turn order: the served turn's unstamped writeback lands at
// stream end, then the client's /v1/route/usage report arrives, stamped with
// the earlier decision time. The report is strictly newer than any applied
// decision, so it must still apply even though its stamp predates the writeback.
func TestSessionPinRepo_UpdateUsageAppliesAReportsOwnTurnAfterItsUnstampedWriteback(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	decidedAt := base.Add(time.Second)
	require.NoError(t, repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
		Strategy: router.StrategyHMMEmbedding, EndedAt: base.Add(10 * time.Second), ServedModel: "model-b", ServedProvider: providers.ProviderAnthropic,
		InputTokens: 24, OutputTokens: 9,
	}))
	require.NoError(t, repo.UpdateUsage(ctx, key, sessionpin.DefaultRole, sessionpin.Usage{
		Strategy: router.StrategyHMMEmbedding, EndedAt: base.Add(15 * time.Second), ServedModel: "model-b", ServedProvider: providers.ProviderAnthropic,
		InputTokens: 24, OutputTokens: 9, RouteDecidedAt: decidedAt,
	}))

	got, found, err := repo.Get(ctx, key, sessionpin.DefaultRole)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 24, got.LastInputTokens)
	assert.Equal(t, 9, got.LastOutputTokens)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(15*time.Second)), "the report's arrival advances the turn end")
}

// A report whose apply failed writes nothing, so the decision marker stays
// NULL and the released route decision is retried after its lease. If the next
// turn's served writeback lands before that retry, the retry is a first
// delivery of an older decision rather than a repeat of an applied one: the
// marker alone cannot refuse it, and admitting it overwrites the newer turn's
// snapshot (and re-attaches its cap) until that turn's own report arrives.
// The forced-history row owns both writers, so the order is pinned on it:
//
//	+1s  T1 decided (route_decisions row, decided_at=+1s)
//	+10s T1 report arrives stamped +1s; its apply fails and writes nothing,
//	     the lease is released and the marker stays NULL
//	+11s T2 decided (route_decisions row, decided_at=+11s)
//	+20s T2 served-turn writeback (unstamped) applies
//	+30s T1 lease retry arrives stamped +1s, after T2's writeback
//	+40s T2's own report arrives stamped +11s
func TestSessionPinRepo_UpdateUsageRejectsALateFirstDeliveryAfterAFailedApply(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	pool := testPool(t)
	forceRole := routingpolicy.ForceModelHistoryRole(sessionpin.DefaultRole)
	var installationID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, "SELECT installation_id FROM router.session_pins WHERE session_key = $1 AND role = $2",
		key[:], sessionpin.DefaultRole).Scan(&installationID))
	require.NoError(t, repo.Upsert(ctx, sessionpin.Pin{
		SessionKey: key, Role: forceRole, InstallationID: installationID, Strategy: router.StrategyHMMEmbedding, PinnedUntil: time.Now().Add(time.Hour),
	}))
	var routeIDs []uuid.UUID
	t.Cleanup(func() {
		for _, routeID := range routeIDs {
			_, _ = pool.Exec(context.Background(), "DELETE FROM router.route_decisions WHERE route_id = $1", routeID)
		}
	})
	decision := func(decidedAt time.Time, model string) sessionpin.RouteDecision {
		d := sessionpin.RouteDecision{
			RouteID: uuid.New(), InstallationID: uuid.New(), SessionKey: key, PinRole: sessionpin.DefaultRole,
			Target: sessionpin.RouteDecisionForceHistory, Strategy: router.StrategyHMMEmbedding,
			DecidedModel: model, DecidedProvider: providers.ProviderAnthropic, DecidedAt: decidedAt,
		}
		require.NoError(t, repo.InsertRouteDecision(ctx, d, time.Hour))
		routeIDs = append(routeIDs, d.RouteID)
		return d
	}
	first, second := decision(base.Add(time.Second), "model-a"), decision(base.Add(11*time.Second), "model-b")
	write := func(decidedAt time.Time, stamped bool, endedAt time.Time, model string, inputTokens, outputTokens int, outputLimit bool) error {
		usage := sessionpin.Usage{
			Strategy: router.StrategyHMMEmbedding, EndedAt: endedAt, ServedModel: model, ServedProvider: providers.ProviderAnthropic,
			InputTokens: inputTokens, OutputTokens: outputTokens, OutputLimitReached: outputLimit,
		}
		if stamped {
			usage.RouteDecidedAt = decidedAt
		}
		return repo.UpdateUsage(ctx, key, forceRole, usage)
	}
	read := func() sessionpin.Pin {
		got, found, err := repo.Get(ctx, key, forceRole)
		require.NoError(t, err)
		require.True(t, found)
		return got
	}
	marker := func() time.Time {
		var at time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(last_usage_decided_at, 'epoch') FROM router.session_pins
			WHERE session_key = $1 AND role = $2`, key[:], forceRole).Scan(&at))
		return at.UTC()
	}

	// +10s: T1's report claims the decision, its apply fails and writes nothing,
	// so the claim is released for the retry and the marker is still NULL.
	_, found, err := repo.ConsumeRouteDecision(ctx, first.RouteID, first.InstallationID)
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, repo.ReleaseRouteDecision(ctx, first.RouteID, first.InstallationID))
	assert.True(t, read().LastTurnEndedAt.IsZero(), "the failed apply must leave the row untouched")

	// +20s: T2's served-turn writeback is unstamped and replaces the snapshot.
	require.NoError(t, write(time.Time{}, false, base.Add(20*time.Second), "model-b", 24, 9, false))
	got := read()
	assert.Equal(t, "model-b", got.LastServedModel)
	assert.Equal(t, 24, got.LastInputTokens)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(20*time.Second)))
	assert.Equal(t, time.Unix(0, 0).UTC(), marker(), "an unstamped writeback never moves the decision marker")

	// +30s: T1's lease retry is a first delivery of an older decision that
	// arrives after T2's writeback. It must be refused without touching the row.
	retried, found, err := repo.ConsumeRouteDecision(ctx, first.RouteID, first.InstallationID)
	require.NoError(t, err)
	require.True(t, found, "the released decision is claimable by its retry")
	require.True(t, retried.DecidedAt.Equal(first.DecidedAt))
	err = write(retried.DecidedAt, true, base.Add(30*time.Second), "model-a", 11, 0, true)
	require.ErrorIs(t, err, sessionpin.ErrUsageSuperseded, "a late first delivery for an older decision must not overwrite a newer served turn")
	got = read()
	assert.Equal(t, "model-b", got.LastServedModel, "the newer turn's served model must survive the late delivery")
	assert.Equal(t, 24, got.LastInputTokens)
	assert.Equal(t, 9, got.LastOutputTokens)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(20*time.Second)))
	assert.True(t, got.LastOutputLimitAt.IsZero(), "the older decision's cap must not be re-attached")
	assert.Equal(t, time.Unix(0, 0).UTC(), marker())

	// +40s: T2's own report is the newest decision and still applies after its
	// own unstamped writeback, even though a newer decision was never made.
	require.NoError(t, write(second.DecidedAt, true, base.Add(40*time.Second), "model-b", 24, 9, false))
	got = read()
	assert.Equal(t, 24, got.LastInputTokens)
	assert.Equal(t, 9, got.LastOutputTokens)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(40*time.Second)), "the report's arrival advances the turn end")
	assert.True(t, marker().Equal(second.DecidedAt))
}

// A newer decision that exists but whose turn has not closed yet (no writeback
// has landed after it) does not make the current turn's own report stale: a
// report is only refused when the newer decision's turn was already served.
func TestSessionPinRepo_UpdateUsageAppliesAReportsOwnTurnWhenANewerDecisionIsStillInFlight(t *testing.T) {
	repo, key, ctx, base := decidedUsageFixture(t)
	pool := testPool(t)
	forceRole := routingpolicy.ForceModelHistoryRole(sessionpin.DefaultRole)
	var installationID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, "SELECT installation_id FROM router.session_pins WHERE session_key = $1 AND role = $2",
		key[:], sessionpin.DefaultRole).Scan(&installationID))
	require.NoError(t, repo.Upsert(ctx, sessionpin.Pin{
		SessionKey: key, Role: forceRole, InstallationID: installationID, Strategy: router.StrategyHMMEmbedding, PinnedUntil: time.Now().Add(time.Hour),
	}))
	decidedAt, inFlight := base.Add(time.Second), base.Add(21*time.Second)
	var routeIDs []uuid.UUID
	t.Cleanup(func() {
		for _, routeID := range routeIDs {
			_, _ = pool.Exec(context.Background(), "DELETE FROM router.route_decisions WHERE route_id = $1", routeID)
		}
	})
	for _, d := range []sessionpin.RouteDecision{
		{RouteID: uuid.New(), InstallationID: uuid.New(), SessionKey: key, PinRole: sessionpin.DefaultRole,
			Target: sessionpin.RouteDecisionForceHistory, Strategy: router.StrategyHMMEmbedding,
			DecidedModel: "model-b", DecidedProvider: providers.ProviderAnthropic, DecidedAt: decidedAt},
		{RouteID: uuid.New(), InstallationID: uuid.New(), SessionKey: key, PinRole: sessionpin.DefaultRole,
			Target: sessionpin.RouteDecisionForceHistory, Strategy: router.StrategyHMMEmbedding,
			DecidedModel: "model-c", DecidedProvider: providers.ProviderAnthropic, DecidedAt: inFlight},
	} {
		require.NoError(t, repo.InsertRouteDecision(ctx, d, time.Hour))
		routeIDs = append(routeIDs, d.RouteID)
	}

	require.NoError(t, repo.UpdateUsage(ctx, key, forceRole, sessionpin.Usage{
		Strategy: router.StrategyHMMEmbedding, EndedAt: base.Add(20 * time.Second), ServedModel: "model-b", ServedProvider: providers.ProviderAnthropic,
		InputTokens: 24, OutputTokens: 9,
	}))
	require.NoError(t, repo.UpdateUsage(ctx, key, forceRole, sessionpin.Usage{
		Strategy: router.StrategyHMMEmbedding, EndedAt: base.Add(25 * time.Second), ServedModel: "model-b", ServedProvider: providers.ProviderAnthropic,
		InputTokens: 24, OutputTokens: 9, RouteDecidedAt: decidedAt,
	}))

	got, found, err := repo.Get(ctx, key, forceRole)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 24, got.LastInputTokens)
	assert.True(t, got.LastTurnEndedAt.Equal(base.Add(25*time.Second)))
	var marker time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(last_usage_decided_at, 'epoch') FROM router.session_pins
		WHERE session_key = $1 AND role = $2`, key[:], forceRole).Scan(&marker))
	assert.True(t, marker.UTC().Equal(decidedAt))
}
