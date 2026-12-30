package paymentedge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

type settlingLookupRow struct {
	id, state, receipt string
	result             []byte
	settlingAt         time.Time
}

func (r *settlingLookupRow) Scan(dest ...any) error {
	values := []any{r.id, r.state, r.receipt, r.result, r.settlingAt}
	for i, d := range dest {
		if i >= len(values) {
			return fmt.Errorf("unexpected scan destination %d", i)
		}
		switch p := d.(type) {
		case *string:
			*p = values[i].(string)
		case *[]byte:
			*p = values[i].([]byte)
		case *time.Time:
			*p = values[i].(time.Time)
		default:
			return fmt.Errorf("unexpected scan destination %T", d)
		}
	}
	return nil
}

type settlingLookupDB struct {
	PostgresDB
	row *settlingLookupRow
}

func (db *settlingLookupDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return db.row
}

func TestLookupExactReclaimsOnlyStaleSettling(t *testing.T) {
	for _, tc := range []struct {
		name       string
		settlingAt time.Time
		handled    bool
	}{
		{name: "active settlement stays fenced", settlingAt: time.Now().Add(-10 * time.Second), handled: true},
		{name: "stale settlement is reclaimable", settlingAt: time.Now().Add(-45 * time.Second), handled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &settlingLookupRow{id: "synthetic-id", state: "settling", settlingAt: tc.settlingAt}
			journal := &PostgresJournal{db: &settlingLookupDB{row: row}}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
			_, handled := lookupExact(c, journal, exactRequest{binding: []byte("synthetic-binding")})
			require.Equal(t, tc.handled, handled)
			if tc.handled {
				require.Equal(t, http.StatusConflict, w.Code)
				require.Contains(t, w.Body.String(), "settlement_unknown")
			} else {
				require.Empty(t, w.Body.String())
			}
		})
	}
}

func TestSettlingReclaimRecoversAndIsNeverPremature(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	const path = "/v1/messages"
	proof := paidProof(t, 91)
	transport := fx.server.Client().Transport
	failSettle := true
	fx.server.Client().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/settle" && failSettle {
			return nil, context.DeadlineExceeded
		}
		return transport.RoundTrip(r)
	})
	engine := fx.start(fx.generate)
	first := paidPost(t.Context(), engine, path, proof, "settling-reclaim", paidInput)
	require.Contains(t, first.Body.String(), "settlement_unknown")
	require.EqualValues(t, 1, fx.generations.Load())
	require.EqualValues(t, 0, fx.settles.Load())

	// An active settlement must stay fenced and must not be reclaimed.
	active := paidPost(t.Context(), engine, path, proof, "settling-reclaim", paidInput)
	require.Equal(t, http.StatusConflict, active.Code)
	require.Contains(t, active.Body.String(), "settlement_unknown")
	require.EqualValues(t, 1, fx.generations.Load())

	_, err := fx.pool.Exec(t.Context(), `UPDATE router.x402_payments
		SET started=now()-interval '10 minutes', settling_at=now()-interval '10 minutes'
		WHERE state='settling'`)
	require.NoError(t, err)
	failSettle = false
	replay := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-reclaim", paidInput)
	require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
	require.Equal(t, paidMessage, replay.Body.String())
	require.EqualValues(t, 2, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())

	// A paid row older than the reclaim age stays paid and is replayed as-is.
	fx.decline.Store(true)
	_, err = fx.pool.Exec(t.Context(), `UPDATE router.x402_payments
		SET started=now()-interval '10 minutes', settling_at=now()-interval '10 minutes'
		WHERE state='paid'`)
	require.NoError(t, err)
	paidReplay := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-reclaim", paidInput)
	require.Equal(t, http.StatusOK, paidReplay.Code, paidReplay.Body.String())
	require.Equal(t, paidMessage, paidReplay.Body.String())
	require.EqualValues(t, 2, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())
	var paid int
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM router.x402_payments WHERE state='paid'`).Scan(&paid))
	require.Equal(t, 1, paid)
}

func TestSettlingReclaimNeverSettlesSpentProofAgain(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	const path = "/v1/messages"
	fx.ambiguous.Store(true)
	proof := paidProof(t, 92)
	lost := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-spent", paidInput)
	require.Contains(t, lost.Body.String(), "settlement_unknown")
	require.EqualValues(t, 1, fx.settles.Load())

	// The first settlement reached the facilitator; verification now rejects
	// the spent authorization. A stale reclaim must not generate or settle again.
	fx.decline.Store(true)
	_, err := fx.pool.Exec(t.Context(), `UPDATE router.x402_payments
		SET started=now()-interval '10 minutes', settling_at=NULL
		WHERE state='settling'`)
	require.NoError(t, err)
	replay := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-spent", paidInput)
	require.Equal(t, http.StatusConflict, replay.Code, replay.Body.String())
	require.Contains(t, replay.Body.String(), "settlement_unknown")
	require.EqualValues(t, 1, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())
	var state string
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT state FROM router.x402_payments WHERE state IN ('settling','paid')`).Scan(&state))
	require.Equal(t, "settling", state)
}
