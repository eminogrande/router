package postgres_test

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"weave-os/router/internal/postgres"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// peopleFixture is one row of either people query: the router-user roster
// rows the existing query returns, and the paid x402 wallets the people list
// must show under their wallet address.
type peopleFixture struct {
	id            string
	linked        bool
	displayName   string
	email         string
	lastRequestAt time.Time
}

// peopleFakeDB answers the dashboard people queries without Postgres. Before
// the fix the adapter only asks the roster query, whose rows attribute every
// x402 turn to the internal router key's user, so the wallet never appears.
type peopleFakeDB struct {
	payerSchema    bool
	roster         []peopleFixture
	payers         []peopleFixture
	payerErr       error
	probeSQL       string
	payerSQL       string
	rosterQueries  int
	payerQueries   int
	payerQueryArgs []any
}

func (db *peopleFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *peopleFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	fixtures := db.roster
	if strings.Contains(sql, "x402_payments") {
		db.payerQueries++
		db.payerSQL = sql
		db.payerQueryArgs = args
		fixtures = db.payers
		if db.payerErr != nil {
			return nil, db.payerErr
		}
	} else {
		db.rosterQueries++
	}
	rows := make([][]any, 0, len(fixtures))
	for _, fixture := range fixtures {
		rows = append(rows, []any{
			fixture.id, fixture.linked, fixture.displayName, fixture.email,
			pgtype.Timestamptz{Time: fixture.lastRequestAt, Valid: true},
		})
	}
	return &fixtureRows{rows: rows}, nil
}

func (db *peopleFakeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "x402_payments") {
		db.probeSQL = sql
		return fixtureRow{value: db.payerSchema}
	}
	return failedRow{err: errors.New("unexpected single-row query: " + sql)}
}

type fixtureRows struct {
	pgx.Rows
	rows [][]any
	read int
}

func (r *fixtureRows) Close()     {}
func (r *fixtureRows) Err() error { return nil }
func (r *fixtureRows) Next() bool {
	if r.read >= len(r.rows) {
		return false
	}
	r.read++
	return true
}
func (r *fixtureRows) Scan(dest ...any) error {
	row := r.rows[r.read-1]
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(row[i]))
	}
	return nil
}

type fixtureRow struct {
	value bool
}

func (r fixtureRow) Scan(dest ...any) error {
	reflect.ValueOf(dest[0]).Elem().SetBool(r.value)
	return nil
}

func TestTelemetryDashboardPeopleListsPaidX402Wallets(t *testing.T) {
	const payer = "0x5b411320a0a33c96aefd0bd77bff0af739269ffb"
	internalKeyUserID := uuid.NewString()
	paidAt := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	db := &peopleFakeDB{
		payerSchema: true,
		roster:      []peopleFixture{{id: internalKeyUserID, linked: true, lastRequestAt: paidAt}},
		payers:      []peopleFixture{{id: payer, displayName: payer, lastRequestAt: paidAt}},
	}
	repo := postgres.NewTelemetryRepo(db)

	people, err := repo.GetTelemetryDashboardPeople(context.Background(), "")
	require.NoError(t, err)

	byID := make(map[string]bool, len(people))
	for _, person := range people {
		byID[person.ID] = true
		if person.ID != payer {
			continue
		}
		assert.False(t, person.Linked)
		assert.Equal(t, payer, person.DisplayName, "the dashboard names the payer after the wallet")
		assert.Empty(t, person.Email)
		require.NotNil(t, person.LastRequestAt)
		assert.True(t, paidAt.Equal(*person.LastRequestAt))
	}
	assert.True(t, byID[payer], "a paid x402 wallet must be listed as a person: got %+v", people)
	assert.True(t, byID[internalKeyUserID], "the router key's user that served the turn stays listed")
	assert.Len(t, people, 2, "the wallet is listed once next to the key user, not counted twice")
}

func TestTelemetryDashboardPeopleScopesPaidWalletsToTheInstallation(t *testing.T) {
	installation := uuid.New()
	db := &peopleFakeDB{payerSchema: true, payers: []peopleFixture{{
		id:            "0x5b411320a0a33c96aefd0bd77bff0af739269ffb",
		displayName:   "0x5b411320a0a33c96aefd0bd77bff0af739269ffb",
		lastRequestAt: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC),
	}}}
	repo := postgres.NewTelemetryRepo(db)

	_, err := repo.GetTelemetryDashboardPeople(context.Background(), installation.String())
	require.NoError(t, err)

	require.Len(t, db.payerQueryArgs, 1)
	filter, ok := db.payerQueryArgs[0].(pgtype.UUID)
	require.True(t, ok, "the payer query takes the installation filter, not a raw string")
	assert.True(t, filter.Valid)
	assert.Equal(t, installation, uuid.UUID(filter.Bytes))
}

func TestTelemetryDashboardPeopleSkipsPayersWhenThePayerSchemaIsUnusable(t *testing.T) {
	internalKeyUserID := uuid.NewString()
	db := &peopleFakeDB{
		payerSchema: false,
		roster:      []peopleFixture{{id: internalKeyUserID, linked: true, lastRequestAt: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}},
		payers:      []peopleFixture{{id: paidX402Wallet, displayName: paidX402Wallet}},
	}
	repo := postgres.NewTelemetryRepo(db)

	people, err := repo.GetTelemetryDashboardPeople(context.Background(), "")
	require.NoError(t, err, "a router without the payment edge, or with an older payment table, lists no payers")
	assert.Equal(t, []string{internalKeyUserID}, personIDs(people), "the roster people stay listed")
	assert.Zero(t, db.payerQueries, "the payer list is never read from a table that cannot answer it")
}

// The payment edge adds payer and paid_at to an older table in one upgrade
// step, so a table without them is the legacy shape. The probe must guard
// every column the payer list reads, or the whole people list fails on it.
func TestX402PayerProbeGuardsEveryColumnThePayerListReads(t *testing.T) {
	db := &peopleFakeDB{payerSchema: true, payers: []peopleFixture{{id: paidX402Wallet, displayName: paidX402Wallet}}}
	repo := postgres.NewTelemetryRepo(db)

	_, err := repo.GetTelemetryDashboardPeople(context.Background(), "")
	require.NoError(t, err)
	require.NotEmpty(t, db.probeSQL, "the people list probes the payer schema before reading it")
	for _, column := range payerListColumns(db.payerSQL) {
		assert.Contains(t, db.probeSQL, "('"+column+"')", "the probe must guard the column the payer list reads")
	}
}

func TestTelemetryDashboardPeopleKeepsTheRosterWhenThePayerSchemaVanishes(t *testing.T) {
	for _, code := range []string{"42P01", "42703"} {
		t.Run(code, func(t *testing.T) {
			internalKeyUserID := uuid.NewString()
			db := &peopleFakeDB{
				payerSchema: true,
				roster:      []peopleFixture{{id: internalKeyUserID, linked: true}},
				payers:      []peopleFixture{{id: paidX402Wallet, displayName: paidX402Wallet}},
				payerErr:    &pgconn.PgError{Code: code, Message: "no such column"},
			}
			repo := postgres.NewTelemetryRepo(db)

			people, err := repo.GetTelemetryDashboardPeople(context.Background(), "")
			require.NoError(t, err, "a payment table that lost its shape between probe and read must not fail the people list")
			assert.Equal(t, []string{internalKeyUserID}, personIDs(people))
		})
	}
}

func TestTelemetryDashboardPeopleStillFailsOnOtherPayerErrors(t *testing.T) {
	db := &peopleFakeDB{
		payerSchema: true,
		roster:      []peopleFixture{{id: uuid.NewString(), linked: true}},
		payers:      []peopleFixture{{id: paidX402Wallet, displayName: paidX402Wallet}},
		payerErr:    errors.New("connection reset"),
	}
	repo := postgres.NewTelemetryRepo(db)

	_, err := repo.GetTelemetryDashboardPeople(context.Background(), "")
	require.ErrorIs(t, err, db.payerErr, "only a missing table or column is tolerated")
}

var payerListColumn = regexp.MustCompile(`\bp\.([a-z_]+)`)

func payerListColumns(payerSQL string) []string {
	seen := make(map[string]bool)
	var columns []string
	for _, match := range payerListColumn.FindAllStringSubmatch(payerSQL, -1) {
		if !seen[match[1]] {
			seen[match[1]] = true
			columns = append(columns, match[1])
		}
	}
	return columns
}

func personIDs(people []turnrecord.TelemetryPerson) []string {
	ids := make([]string, 0, len(people))
	for _, person := range people {
		ids = append(ids, person.ID)
	}
	return ids
}

// The payment edge creates router.x402_payments at boot, never through a
// migration, so these tests create that runtime table themselves in the
// shape they need and drop it again.
const x402PaymentsDDL = `CREATE TABLE router.x402_payments (
	payment BYTEA PRIMARY KEY,
	idempotency BYTEA UNIQUE,
	binding BYTEA NOT NULL UNIQUE,
	request_id TEXT NOT NULL UNIQUE,
	started TIMESTAMPTZ NOT NULL DEFAULT now(),
	state TEXT NOT NULL CHECK (state IN ('generating','retry','settling','paid')),
	result BYTEA,
	receipt TEXT NOT NULL DEFAULT '',
	payer TEXT,
	paid_at TIMESTAMPTZ
)`

func createX402PaymentsTable(ctx context.Context, t *testing.T, pool *pgxpool.Pool, ddl string) {
	t.Helper()
	_, err := pool.Exec(ctx, "DROP TABLE IF EXISTS router.x402_payments")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, ddl)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.WithoutCancel(ctx), "DROP TABLE IF EXISTS router.x402_payments")
	})
}

const (
	paidX402Wallet    = "0x5b411320a0a33c96aefd0bd77bff0af739269ffb"
	pendingX402Wallet = "0x3333333333333333333333333333333333333333"
)

// x402Fixture is one installation with a settled x402 turn served as the
// internal router key's user and an unsettled one, plus another installation
// where the same wallet paid for a turn.
type x402Fixture struct {
	installation, otherInstallation uuid.UUID
	internalUser                    uuid.UUID
	paidAt, otherPaidAt             time.Time
}

func seedPaidX402Wallet(ctx context.Context, t *testing.T, pool *pgxpool.Pool) x402Fixture {
	t.Helper()
	createX402PaymentsTable(ctx, t, pool, x402PaymentsDDL)
	return seedX402Installations(ctx, t, pool)
}

func seedX402Installations(ctx context.Context, t *testing.T, pool *pgxpool.Pool) x402Fixture {
	t.Helper()
	fixture := x402Fixture{
		installation:      uuid.New(),
		otherInstallation: uuid.New(),
		internalUser:      uuid.New(),
		paidAt:            time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC),
	}
	fixture.otherPaidAt = fixture.paidAt.Add(2 * time.Minute)
	cleanup := context.WithoutCancel(ctx)
	for _, id := range []uuid.UUID{fixture.installation, fixture.otherInstallation} {
		_, err := pool.Exec(ctx, "INSERT INTO router.model_router_installations (id, external_id, name) VALUES ($1, $2, $2)", id, id.String()[:30])
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = pool.Exec(cleanup, "DELETE FROM router.model_router_installations WHERE id = $1", id)
		})
	}
	_, err := pool.Exec(ctx, "INSERT INTO router.model_router_users (id, installation_id, email) VALUES ($1, $2, $3)",
		fixture.internalUser, fixture.installation, "key-owner@example.invalid")
	require.NoError(t, err)
	return fixture
}

func insertPaidX402Turns(ctx context.Context, t *testing.T, pool *pgxpool.Pool, fixture x402Fixture) {
	t.Helper()
	repo := postgres.NewTelemetryRepo(pool)
	paidRequest, pendingRequest, otherPaidRequest := uuid.NewString(), uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.WithoutCancel(ctx), "DELETE FROM router.x402_payments WHERE request_id = ANY($1)",
			[]string{paidRequest, pendingRequest, otherPaidRequest})
	})
	turns := []struct {
		installation string
		requestID    string
		routerUser   string
		at           time.Time
	}{
		{fixture.installation.String(), paidRequest, fixture.internalUser.String(), fixture.paidAt},
		{fixture.installation.String(), pendingRequest, fixture.internalUser.String(), fixture.paidAt.Add(time.Minute)},
		{fixture.otherInstallation.String(), otherPaidRequest, "", fixture.otherPaidAt},
	}
	for _, turn := range turns {
		require.NoError(t, repo.InsertRequestTelemetry(ctx, turnrecord.InsertTelemetryParams{
			InstallationID:   turn.installation,
			RouterUserID:     turn.routerUser,
			RequestID:        turn.requestID,
			SpanType:         "router.upstream",
			TraceID:          uuid.NewString(),
			Timestamp:        turn.at,
			RequestedModel:   "model-a",
			DecisionModel:    "model-a",
			DecisionProvider: "anthropic",
		}))
	}
	payments := []struct {
		requestID, state string
		payer            any
		paidAt           any
	}{
		{paidRequest, "paid", paidX402Wallet, fixture.paidAt},
		{pendingRequest, "generating", pendingX402Wallet, nil},
		{otherPaidRequest, "paid", paidX402Wallet, fixture.otherPaidAt},
	}
	for _, payment := range payments {
		_, err := pool.Exec(ctx, `INSERT INTO router.x402_payments (payment, binding, request_id, state, payer, paid_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			[]byte("payment-"+payment.requestID), []byte("binding-"+payment.requestID),
			payment.requestID, payment.state, payment.payer, payment.paidAt)
		require.NoError(t, err)
	}
}

// Gated on ROUTER_TEST_DATABASE_URL (see flag_definitions_test.go).
func TestTelemetryDashboardPeopleListPaidX402WalletAgainstPostgres(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	fixture := seedPaidX402Wallet(ctx, t, pool)
	insertPaidX402Turns(ctx, t, pool, fixture)
	repo := postgres.NewTelemetryRepo(pool)

	scoped, err := repo.GetTelemetryDashboardPeople(ctx, fixture.installation.String())
	require.NoError(t, err)
	walletPerson, found := findPerson(scoped, paidX402Wallet)
	require.True(t, found, "a settled x402 payer must be listed as a person: %+v", scoped)
	assert.False(t, walletPerson.Linked)
	assert.Equal(t, paidX402Wallet, walletPerson.DisplayName)
	assert.Empty(t, walletPerson.Email)
	require.NotNil(t, walletPerson.LastRequestAt)
	assert.True(t, fixture.paidAt.Equal(*walletPerson.LastRequestAt), "only this installation's turn dates the payer")
	_, keyUserFound := findPerson(scoped, fixture.internalUser.String())
	assert.True(t, keyUserFound, "the router key's user stays listed next to the payer")
	assert.False(t, hasPerson(scoped, pendingX402Wallet), "an unsettled payment does not make a person")

	other, err := repo.GetTelemetryDashboardPeople(ctx, fixture.otherInstallation.String())
	require.NoError(t, err)
	otherWallet, otherFound := findPerson(other, paidX402Wallet)
	require.True(t, otherFound)
	require.NotNil(t, otherWallet.LastRequestAt)
	assert.True(t, fixture.otherPaidAt.Equal(*otherWallet.LastRequestAt))

	all, err := repo.GetTelemetryDashboardPeople(ctx, "")
	require.NoError(t, err)
	allWallet, allFound := findPerson(all, paidX402Wallet)
	require.True(t, allFound, "the cross-installation list shows the payer")
	require.NotNil(t, allWallet.LastRequestAt)
	assert.True(t, fixture.otherPaidAt.Equal(*allWallet.LastRequestAt), "one row per payer, dated by its latest turn")
	assert.Equal(t, 1, countPerson(all, paidX402Wallet))

	facts, err := repo.GetTelemetryDashboardIndividualFacts(ctx, fixture.installation.String(),
		fixture.paidAt.Add(-time.Hour), fixture.paidAt.Add(time.Hour), "day")
	require.NoError(t, err)
	for _, fact := range facts {
		assert.NotEqual(t, paidX402Wallet, fact.PersonID, "the payer stays out of the facts so its turn is not counted twice")
	}
	assert.Len(t, facts, 1, "the router key's user keeps the counted turn")
}

func findPerson(people []turnrecord.TelemetryPerson, id string) (turnrecord.TelemetryPerson, bool) {
	for _, person := range people {
		if person.ID == id {
			return person, true
		}
	}
	return turnrecord.TelemetryPerson{}, false
}

func hasPerson(people []turnrecord.TelemetryPerson, id string) bool {
	_, ok := findPerson(people, id)
	return ok
}

func countPerson(people []turnrecord.TelemetryPerson, id string) int {
	count := 0
	for _, person := range people {
		if person.ID == id {
			count++
		}
	}
	return count
}
