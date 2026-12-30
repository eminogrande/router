package postgres_test

import (
	"context"
	"testing"
	"time"

	"weave-os/router/internal/postgres"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The dashboard's People roster names a linked (bearer) user after the routing
// key that carried their requests when the user row has no display name and no
// email, instead of a blank label. An active user takes the name of the key
// that actually made their telemetry requests; an idle user takes the name of
// a live key sharing their credential subject in the same installation. That
// lookup is bounded (LIMIT 1), so several keys still yield one roster row.
// Gated on ROUTER_TEST_DATABASE_URL (see flag_definitions_test.go).

var peopleWindow = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

// peopleInstallation owns one installation and everything the test creates in
// it. Cleanup runs after the test and follows the foreign keys: keys and users
// reference credential_subject_installations, which references the subjects.
type peopleInstallation struct {
	id       uuid.UUID
	exec     func(context.Context, string, ...any) error
	subjects []uuid.UUID
}

func newPeopleInstallation(ctx context.Context, t *testing.T, exec func(context.Context, string, ...any) error) *peopleInstallation {
	t.Helper()
	inst := &peopleInstallation{id: uuid.New(), exec: exec}
	require.NoError(t, exec(ctx, "INSERT INTO router.model_router_installations (id, external_id, name) VALUES ($1, $2, $2)", inst.id, "installation-"+inst.id.String()[:8]))
	t.Cleanup(func() {
		cleanup := context.WithoutCancel(ctx)
		assert.NoError(t, exec(cleanup, "DELETE FROM router.model_router_request_telemetry WHERE installation_id = $1", inst.id))
		assert.NoError(t, exec(cleanup, "DELETE FROM router.model_router_api_keys WHERE installation_id = $1", inst.id))
		assert.NoError(t, exec(cleanup, "DELETE FROM router.model_router_users WHERE installation_id = $1", inst.id))
		assert.NoError(t, exec(cleanup, "DELETE FROM router.credential_subject_installations WHERE installation_id = $1", inst.id))
		if len(inst.subjects) > 0 {
			assert.NoError(t, exec(cleanup, "DELETE FROM router.credential_subjects WHERE id = ANY($1::uuid[])", inst.subjects))
		}
		assert.NoError(t, exec(cleanup, "DELETE FROM router.model_router_installations WHERE id = $1", inst.id))
	})
	return inst
}

func (inst *peopleInstallation) subject(ctx context.Context, t *testing.T) uuid.UUID {
	t.Helper()
	subject := uuid.New()
	require.NoError(t, inst.exec(ctx, "INSERT INTO router.credential_subjects (id) VALUES ($1)", subject))
	require.NoError(t, inst.exec(ctx, "INSERT INTO router.credential_subject_installations (subject_id, installation_id) VALUES ($1, $2)", subject, inst.id))
	inst.subjects = append(inst.subjects, subject)
	return subject
}

type peopleKey struct {
	id        uuid.UUID
	name      *string
	subject   uuid.UUID
	deleted   bool
	createdAt time.Time
}

func (inst *peopleInstallation) key(ctx context.Context, t *testing.T, key peopleKey) uuid.UUID {
	t.Helper()
	id := key.id
	if id == uuid.Nil {
		id = uuid.New()
	}
	createdAt := key.createdAt
	if createdAt.IsZero() {
		createdAt = peopleWindow
	}
	var deletedAt *time.Time
	if key.deleted {
		deletedAt = &createdAt
	}
	var subject *uuid.UUID
	if key.subject != uuid.Nil {
		subject = &key.subject
	}
	require.NoError(t, inst.exec(ctx, `
		INSERT INTO router.model_router_api_keys (id, installation_id, external_id, name, key_prefix, key_hash, key_suffix, created_at, deleted_at, credential_subject_id)
		VALUES ($1, $2, $3, $4, 'sk-test', $5, '0000', $6, $7, $8)`,
		id, inst.id, "key-"+id.String()[:8], key.name, "hash-"+id.String(), createdAt, deletedAt, subject))
	return id
}

type peopleUser struct {
	displayName *string
	email       *string
	subject     uuid.UUID
}

func (inst *peopleInstallation) user(ctx context.Context, t *testing.T, user peopleUser) uuid.UUID {
	t.Helper()
	id := uuid.New()
	var subject *uuid.UUID
	if user.subject != uuid.Nil {
		subject = &user.subject
	}
	require.NoError(t, inst.exec(ctx, `
		INSERT INTO router.model_router_users (id, installation_id, email, display_name, credential_subject_id)
		VALUES ($1, $2, $3, $4, $5)`,
		id, inst.id, user.email, user.displayName, subject))
	return id
}

func (inst *peopleInstallation) traffic(ctx context.Context, t *testing.T, repo *postgres.TelemetryRepo, userID, keyID uuid.UUID, at time.Time) {
	t.Helper()
	var routerUserID string
	if userID != uuid.Nil {
		routerUserID = userID.String()
	}
	require.NoError(t, repo.InsertRequestTelemetry(ctx, turnrecord.InsertTelemetryParams{
		InstallationID:   inst.id.String(),
		APIKeyID:         keyID.String(),
		RouterUserID:     routerUserID,
		RequestID:        uuid.NewString(),
		SpanType:         "router.upstream",
		TraceID:          uuid.NewString(),
		Timestamp:        at,
		RequestedModel:   "model-a",
		DecisionModel:    "model-a",
		DecisionProvider: "anthropic",
	}))
}

func TestTelemetryDashboardPeopleNameLinkedUsersAfterTheirRoutingKey(t *testing.T) {
	ctx := context.Background()
	cfg := testPool(t).Config()
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	exec := func(ctx context.Context, sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	repo := postgres.NewTelemetryRepo(pool)
	at := peopleWindow.Add(time.Hour)
	strPtr := func(s string) *string { return &s }
	// Holds the scenarios that do not need an empty email (unique per installation).
	shared := newPeopleInstallation(ctx, t, exec)

	// (a) Active linked user with an empty display name and an empty email who
	// routed with a named key: named after that key.
	active := newPeopleInstallation(ctx, t, exec)
	activeSubject := active.subject(ctx, t)
	activeKey := active.key(ctx, t, peopleKey{name: strPtr("synthetic-key-alpha"), subject: activeSubject})
	activeUser := active.user(ctx, t, peopleUser{displayName: strPtr(""), email: strPtr(""), subject: activeSubject})
	active.traffic(ctx, t, repo, activeUser, activeKey, at)

	// (a') Same with NULL display name and NULL email, in the shared
	// installation (email is unique per installation and '' is a value).
	nullSubject := shared.subject(ctx, t)
	nullKey := shared.key(ctx, t, peopleKey{name: strPtr("synthetic-key-beta"), subject: nullSubject})
	nullUser := shared.user(ctx, t, peopleUser{subject: nullSubject})
	shared.traffic(ctx, t, repo, nullUser, nullKey, at)

	// (b) Idle linked user (zero telemetry rows): named after the earliest
	// live key sharing their subject. A newer key and a deleted key with a
	// different name must neither change the name nor add a roster row.
	idle := newPeopleInstallation(ctx, t, exec)
	idleSubject := idle.subject(ctx, t)
	idle.key(ctx, t, peopleKey{name: strPtr("synthetic-key-deleted"), subject: idleSubject, deleted: true, createdAt: at.Add(-3 * time.Hour)})
	idle.key(ctx, t, peopleKey{name: strPtr("synthetic-key-idle-oldest"), subject: idleSubject, createdAt: at.Add(-time.Hour)})
	idle.key(ctx, t, peopleKey{name: strPtr("synthetic-key-idle-newer"), subject: idleSubject, createdAt: at})
	idleUser := idle.user(ctx, t, peopleUser{displayName: strPtr(""), email: strPtr(""), subject: idleSubject})

	// (b'') Equal key timestamps use the stable key ID as a tie-breaker. The
	// higher ID is inserted first so insertion order cannot select the winner.
	tiedSubject := shared.subject(ctx, t)
	tiedAt := at.Add(-2 * time.Hour)
	shared.key(ctx, t, peopleKey{id: uuid.MustParse("00000000-0000-0000-0000-000000000002"), name: strPtr("synthetic-key-tie-high"), subject: tiedSubject, createdAt: tiedAt})
	shared.key(ctx, t, peopleKey{id: uuid.MustParse("00000000-0000-0000-0000-000000000001"), name: strPtr("synthetic-key-tie-low"), subject: tiedSubject, createdAt: tiedAt})
	tiedUser := shared.user(ctx, t, peopleUser{subject: tiedSubject})

	// (b') An idle user whose same-subject keys are all unnamed (NULL and '')
	// has no key name to borrow.
	unnamedSubject := shared.subject(ctx, t)
	shared.key(ctx, t, peopleKey{subject: unnamedSubject})
	shared.key(ctx, t, peopleKey{name: strPtr(""), subject: unnamedSubject})
	unnamedUser := shared.user(ctx, t, peopleUser{subject: unnamedSubject})

	// (c) A display name, then a non-empty email, each beat the key name.
	named := newPeopleInstallation(ctx, t, exec)
	namedSubject := named.subject(ctx, t)
	namedKey := named.key(ctx, t, peopleKey{name: strPtr("synthetic-key-gamma"), subject: namedSubject})
	namedUser := named.user(ctx, t, peopleUser{displayName: strPtr("synthetic-display-name"), email: strPtr(""), subject: namedSubject})
	named.traffic(ctx, t, repo, namedUser, namedKey, at)
	emailSubject := shared.subject(ctx, t)
	emailKey := shared.key(ctx, t, peopleKey{name: strPtr("synthetic-key-delta"), subject: emailSubject})
	emailUser := shared.user(ctx, t, peopleUser{displayName: strPtr(""), email: strPtr("synthetic-email@example.test"), subject: emailSubject})
	shared.traffic(ctx, t, repo, emailUser, emailKey, at)

	// (d) No display name, no email, no named key: an empty name, no error.
	bare := newPeopleInstallation(ctx, t, exec)
	bareSubject := bare.subject(ctx, t)
	bareKey := bare.key(ctx, t, peopleKey{subject: bareSubject})
	bareUser := bare.user(ctx, t, peopleUser{displayName: strPtr(""), email: strPtr(""), subject: bareSubject})
	bare.traffic(ctx, t, repo, bareUser, bareKey, at)

	// (e) Unlinked API key traffic: one row per key, named after the key.
	unlinkedKey := shared.key(ctx, t, peopleKey{name: strPtr("synthetic-key-unlinked")})
	shared.traffic(ctx, t, repo, uuid.Nil, unlinkedKey, at)

	// The roster is read without an installation filter so every scenario
	// appears in one result; only this test's people are counted so leftovers
	// from other tests in the shared database cannot affect the fan-out check.
	all, err := repo.GetTelemetryDashboardPeople(ctx, "")
	require.NoError(t, err)
	ours := []string{activeUser.String(), nullUser.String(), idleUser.String(), tiedUser.String(), unnamedUser.String(), namedUser.String(), emailUser.String(), bareUser.String(), unlinkedKey.String()}
	people := make(map[string]turnrecord.TelemetryPerson, len(ours))
	matchingRows := 0
	for _, person := range all {
		for _, id := range ours {
			if person.ID == id {
				matchingRows++
				people[id] = person
			}
		}
	}
	require.Equal(t, len(ours), matchingRows, "one roster row per linked user plus one per unlinked key; no fan-out from the key lookup")
	require.Len(t, people, len(ours), "every scenario is present in the roster")

	assert.Equal(t, "synthetic-key-alpha", people[activeUser.String()].DisplayName, "(a) empty display name and empty email fall back to the active key name")
	assert.True(t, people[activeUser.String()].Linked)
	assert.Equal(t, "synthetic-key-beta", people[nullUser.String()].DisplayName, "(a') NULL display name and NULL email fall back to the active key name")
	assert.Equal(t, "synthetic-key-idle-oldest", people[idleUser.String()].DisplayName, "(b) idle user is named after the earliest live key sharing their subject")
	assert.Nil(t, people[idleUser.String()].LastRequestAt, "(b) idle user has no activity")
	assert.Equal(t, "synthetic-key-tie-low", people[tiedUser.String()].DisplayName, "(b'') equal timestamps use the stable key ID tie-breaker")
	assert.Empty(t, people[unnamedUser.String()].DisplayName, "(b') no named key leaves the name empty")
	assert.Equal(t, "synthetic-display-name", people[namedUser.String()].DisplayName, "(c) display name wins over the key name")
	assert.Equal(t, "synthetic-email@example.test", people[emailUser.String()].DisplayName, "(c) non-empty email wins over the key name")
	assert.Equal(t, "synthetic-email@example.test", people[emailUser.String()].Email)
	assert.Empty(t, people[bareUser.String()].DisplayName, "(d) unnamed key leaves the name empty")
	unlinked := people[unlinkedKey.String()]
	assert.False(t, unlinked.Linked, "(e) unlinked key traffic stays unlinked")
	assert.Equal(t, "synthetic-key-unlinked", unlinked.DisplayName, "(e) unlinked key keeps its own name")
	assert.Empty(t, unlinked.Email)
	assert.NotNil(t, unlinked.LastRequestAt)
}
