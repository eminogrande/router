package paymentedge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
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
		value := values[i]
		switch p := d.(type) {
		case *string:
			v, ok := value.(string)
			if !ok {
				return fmt.Errorf("scan destination %d: got %T, want string", i, value)
			}
			*p = v
		case *[]byte:
			v, ok := value.([]byte)
			if !ok {
				return fmt.Errorf("scan destination %d: got %T, want []byte", i, value)
			}
			*p = v
		case *time.Time:
			v, ok := value.(time.Time)
			if !ok {
				return fmt.Errorf("scan destination %d: got %T, want time.Time", i, value)
			}
			*p = v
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

// A stale settling row whose first /settle was served but whose answer never
// arrived must not reach a second /settle once /verify rejects the spent proof:
// the reclaim stops at verification and leaves the row for reconciliation.
func TestSettlingReclaimVerifyFailureNeverSettlesTwice(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	const path = "/v1/messages"
	var settleCalls atomic.Int32
	fx.ambiguous.Store(true)
	transport := fx.server.Client().Transport
	fx.server.Client().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/settle" {
			settleCalls.Add(1)
		}
		return transport.RoundTrip(r)
	})
	proof := paidProof(t, 93)
	first := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-verify-failure", paidInput)
	require.Contains(t, first.Body.String(), "settlement_unknown")
	require.EqualValues(t, 1, settleCalls.Load())
	verifiesBefore := fx.verifies.Load()

	// The facilitator keeps the spent authorization, so /verify now fails.
	fx.decline.Store(true)
	_, err := fx.pool.Exec(t.Context(), `UPDATE router.x402_payments
		SET settling_at=now()-interval '10 minutes'
		WHERE state='settling'`)
	require.NoError(t, err)
	replay := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-verify-failure", paidInput)
	require.Equal(t, http.StatusConflict, replay.Code, replay.Body.String())
	require.Contains(t, replay.Body.String(), "settlement_unknown")
	// The reclaim reached /verify, was refused there, and went no further.
	require.Equal(t, verifiesBefore+1, fx.verifies.Load())
	require.EqualValues(t, 1, settleCalls.Load())
	require.EqualValues(t, 1, fx.generations.Load())
	var state string
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT state FROM router.x402_payments WHERE state IN ('settling','paid')`).Scan(&state))
	require.Equal(t, "settling", state)
}
