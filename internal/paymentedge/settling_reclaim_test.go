package paymentedge

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

const reclaimPayer = "0x1000000000000000000000000000000000000001"

type settlingLookupRow struct {
	id, state, receipt string
	result             []byte
	settlingAt         time.Time
	settleAttempted    bool
}

func (r *settlingLookupRow) Scan(dest ...any) error {
	values := []any{r.id, r.state, r.receipt, r.result, r.settlingAt, r.state == "settling" || r.settleAttempted}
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
		case *bool:
			v, ok := value.(bool)
			if !ok {
				return fmt.Errorf("scan destination %d: got %T, want bool", i, value)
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

// lookupExact only hands a settled-or-ambiguous row back to the request path
// when a stale reclaim may verify it again; every other settled row is fenced
// behind 409 settlement_unknown, and a fenced row that is back in generating
// is still marked settled so the caller never falls back to the 402 path.
func TestLookupExactReclaimsOnlyStaleSettling(t *testing.T) {
	for _, tc := range []struct {
		name       string
		row        settlingLookupRow
		handled    bool
		settled    bool
		wantStatus int
	}{
		{name: "active settlement stays fenced", row: settlingLookupRow{id: "synthetic-id", state: "settling", settlingAt: time.Now().Add(-10 * time.Second)},
			handled: true, settled: true, wantStatus: http.StatusConflict},
		{name: "stale settlement is reclaimable", row: settlingLookupRow{id: "synthetic-id", state: "settling", settlingAt: time.Now().Add(-45 * time.Second)},
			settled: true},
		{name: "pre-upgrade settling row is fenced", row: settlingLookupRow{id: "synthetic-id", state: "settling"},
			handled: true, settled: true, wantStatus: http.StatusConflict},
		{name: "in-flight reclaim never returns to the ordinary path", row: settlingLookupRow{id: "synthetic-id", state: "generating", settlingAt: time.Now(), settleAttempted: true},
			settled: true},
		{name: "ordinary generation is not fenced", row: settlingLookupRow{id: "synthetic-id", state: "generating", settlingAt: time.Now()}},
		{name: "ordinary retry is not fenced", row: settlingLookupRow{id: "synthetic-id", state: "retry", settlingAt: time.Now()}},
		{name: "retry row of a failed reclaim stays fenced", row: settlingLookupRow{id: "synthetic-id", state: "retry", settlingAt: time.Now(), settleAttempted: true},
			settled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journal := &PostgresJournal{db: &settlingLookupDB{row: &tc.row}}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
			rec, handled := lookupExact(c, journal, exactRequest{binding: []byte("synthetic-binding")})
			require.Equal(t, tc.handled, handled)
			require.Equal(t, tc.settled, rec.settleAttempted)
			if tc.handled {
				require.Equal(t, tc.wantStatus, w.Code)
				require.Contains(t, w.Body.String(), "settlement_unknown")
				require.Equal(t, "synthetic-id", w.Header().Get("X-Request-ID"))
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

	ageSettlingRows(t, fx, `settling_at=now()-interval '10 minutes'`)
	failSettle = false
	replay := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-reclaim", paidInput)
	require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
	require.Equal(t, paidMessage, replay.Body.String())
	require.Equal(t, active.Header().Get("X-Request-ID"), replay.Header().Get("X-Request-ID"))
	require.EqualValues(t, 2, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())

	// A paid row older than the reclaim age stays paid and is replayed as-is.
	fx.decline.Store(true)
	ageSettlingRows(t, fx, `settling_at=now()-interval '10 minutes'`)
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
	ageSettlingRows(t, fx, `settling_at=NULL`)
	replay := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-spent", paidInput)
	require.Equal(t, http.StatusConflict, replay.Code, replay.Body.String())
	require.Contains(t, replay.Body.String(), "settlement_unknown")
	require.Equal(t, lost.Header().Get("X-Request-ID"), replay.Header().Get("X-Request-ID"))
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
	ageSettlingRows(t, fx, `settling_at=now()-interval '10 minutes'`)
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

// A reclaim whose generation fails must not drop the settled-or-ambiguous
// fence: the row returns to settling under its original request ID with the
// original sealed result, so a replay whose proof no longer verifies still
// sees 409 settlement_unknown rather than a 402 that could prompt a second
// payment, and a later verified replay recovers exactly once.
func TestSettlingReclaimFailedGenerationStaysFenced(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	const path = "/v1/messages"
	transport := fx.server.Client().Transport
	failSettle := true
	fx.server.Client().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/settle" && failSettle {
			return nil, context.DeadlineExceeded
		}
		return transport.RoundTrip(r)
	})
	proof := paidProof(t, 94)
	first := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-failed-reclaim", paidInput)
	require.Contains(t, first.Body.String(), "settlement_unknown")
	original := first.Header().Get("X-Request-ID")
	var sealed []byte
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT result FROM router.x402_payments WHERE state='settling' AND request_id=$1`, original).Scan(&sealed))
	require.NotEmpty(t, sealed)

	ageSettlingRows(t, fx, `settling_at=now()-interval '10 minutes'`)
	var staleSettlingAt time.Time
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT settling_at FROM router.x402_payments WHERE request_id=$1`, original).Scan(&staleSettlingAt))
	failSettle = false
	empty := fx.start(func(c *gin.Context) {
		fx.generations.Add(1)
		c.JSON(http.StatusOK, gin.H{})
	})
	failed := paidPost(t.Context(), empty, path, proof, "settling-failed-reclaim", paidInput)
	require.Equal(t, http.StatusBadGateway, failed.Code)
	require.Contains(t, failed.Body.String(), `"generation_failed"`)
	require.EqualValues(t, 2, fx.generations.Load())
	require.EqualValues(t, 0, fx.settles.Load())
	type row struct {
		state, requestID string
		result           []byte
		settlingAt       time.Time
	}
	var after row
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT state, request_id, result, settling_at FROM router.x402_payments`).Scan(&after.state, &after.requestID, &after.result, &after.settlingAt))
	require.Equal(t, "settling", after.state)
	require.Equal(t, original, after.requestID)
	require.Equal(t, sealed, after.result)
	require.True(t, staleSettlingAt.Equal(after.settlingAt), "a failed reclaim must keep the original settling_at")

	// The proof no longer verifies: the identical replay stays fenced.
	fx.decline.Store(true)
	fenced := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-failed-reclaim", paidInput)
	require.Equal(t, http.StatusConflict, fenced.Code, fenced.Body.String())
	require.Contains(t, fenced.Body.String(), "settlement_unknown")
	require.NotContains(t, fenced.Body.String(), "check_payment")
	require.Equal(t, original, fenced.Header().Get("X-Request-ID"))
	require.EqualValues(t, 2, fx.generations.Load())
	require.EqualValues(t, 0, fx.settles.Load())

	// With verification available again the same replay recovers once and
	// delivers under the original reconciliation identity.
	fx.decline.Store(false)
	recovered := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-failed-reclaim", paidInput)
	require.Equal(t, http.StatusOK, recovered.Code, recovered.Body.String())
	require.Equal(t, paidMessage, recovered.Body.String())
	require.Equal(t, original, recovered.Header().Get("X-Request-ID"))
	require.EqualValues(t, 3, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())
	var paid int
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM router.x402_payments WHERE state='paid' AND request_id=$1 AND payer=$2`, original, reclaimPayer).Scan(&paid))
	require.Equal(t, 1, paid)
}

// A reclaim that dies between claim and prepare leaves the row in generating
// with the original settlement still ambiguous. While the generation lease is
// live, identical replays are told to retry or stay fenced, never 402; once
// the lease expires the row is still reclaimed only behind verification.
func TestSettlingReclaimCrashStaysFenced(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	const path = "/v1/messages"
	fx.ambiguous.Store(true)
	proof := paidProof(t, 96)
	lost := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-crash", paidInput)
	require.Contains(t, lost.Body.String(), "settlement_unknown")
	original := lost.Header().Get("X-Request-ID")

	// Crash during a reclaim: the claim is taken and nothing follows it.
	ageSettlingRows(t, fx, `settling_at=now()-interval '10 minutes'`)
	journal, err := NewPostgresJournal(t.Context(), fx.pool)
	require.NoError(t, err)
	crashed := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil)
	crashed.Header.Set("Idempotency-Key", "settling-crash")
	req := bindExact(crashed, path, proof, []byte(paidInput))
	owner, owned, err := journal.claim(t.Context(), req, reclaimPayer, fmt.Sprintf("0x%064x", 96), "crashed-reclaim")
	require.NoError(t, err)
	require.True(t, owned)
	require.Equal(t, original, owner)
	var settlingAt time.Time
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT settling_at FROM router.x402_payments WHERE request_id=$1`, original).Scan(&settlingAt))
	require.Greater(t, time.Since(settlingAt), settlingReclaimAge, "a crashed reclaim keeps the original settling_at")

	inFlight := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-crash", paidInput)
	require.Equal(t, http.StatusConflict, inFlight.Code, inFlight.Body.String())
	require.Contains(t, inFlight.Body.String(), "payment_in_progress")
	require.Equal(t, original, inFlight.Header().Get("X-Request-ID"))
	fx.decline.Store(true)
	declined := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-crash", paidInput)
	require.Equal(t, http.StatusConflict, declined.Code, declined.Body.String())
	require.Contains(t, declined.Body.String(), "settlement_unknown")
	require.NotContains(t, declined.Body.String(), "check_payment")

	// The expired lease alone is not evidence: verification still gates it.
	_, err = fx.pool.Exec(t.Context(), `UPDATE router.x402_payments SET started=now()-interval '10 minutes' WHERE request_id=$1`, original)
	require.NoError(t, err)
	expired := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-crash", paidInput)
	require.Equal(t, http.StatusConflict, expired.Code, expired.Body.String())
	require.Contains(t, expired.Body.String(), "settlement_unknown")
	require.Equal(t, original, expired.Header().Get("X-Request-ID"))
	require.EqualValues(t, 1, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())

	// A verified replay after the crash settles once under the original ID.
	fx.ambiguous.Store(false)
	fx.decline.Store(false)
	recovered := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-crash", paidInput)
	require.Equal(t, http.StatusOK, recovered.Code, recovered.Body.String())
	require.Equal(t, paidMessage, recovered.Body.String())
	require.Equal(t, original, recovered.Header().Get("X-Request-ID"))
	require.EqualValues(t, 2, fx.settles.Load())
	var state string
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT state FROM router.x402_payments WHERE request_id=$1`, original).Scan(&state))
	require.Equal(t, "paid", state)
}

// Two or more identical replays of one stale settling row recover it exactly
// once: a single generation, a single settlement, one paid row under the
// original request ID; the losers are told to retry or receive the same result.
func TestSettlingReclaimConcurrentRecoverySettlesOnce(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	const path = "/v1/messages"
	transport := fx.server.Client().Transport
	failSettle := true
	fx.server.Client().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/settle" && failSettle {
			return nil, context.DeadlineExceeded
		}
		return transport.RoundTrip(r)
	})
	proof := paidProof(t, 97)
	first := paidPost(t.Context(), fx.start(fx.generate), path, proof, "settling-concurrent", paidInput)
	require.Contains(t, first.Body.String(), "settlement_unknown")
	original := first.Header().Get("X-Request-ID")
	ageSettlingRows(t, fx, `settling_at=now()-interval '10 minutes'`)
	failSettle = false

	const peers = 6
	engine := fx.start(fx.generate)
	results := make(chan *httptest.ResponseRecorder, peers)
	var wg sync.WaitGroup
	for range peers {
		wg.Go(func() { results <- paidPost(t.Context(), engine, path, proof, "settling-concurrent", paidInput) })
	}
	wg.Wait()
	close(results)
	var ok, fenced int
	for w := range results {
		require.Equal(t, original, w.Header().Get("X-Request-ID"))
		switch w.Code {
		case http.StatusOK:
			ok++
			require.Equal(t, paidMessage, w.Body.String())
		case http.StatusConflict:
			fenced++
			require.Regexp(t, `"code":"(payment_in_progress|settlement_unknown)"`, w.Body.String())
			require.Empty(t, w.Header().Get(PaymentResponseHeader))
		default:
			t.Fatalf("unexpected peer response %d: %s", w.Code, w.Body.String())
		}
	}
	require.Positive(t, ok)
	require.Equal(t, peers, ok+fenced)
	require.EqualValues(t, 2, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())
	var rows, paid int
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE state='paid' AND request_id=$1) FROM router.x402_payments`, original).Scan(&rows, &paid))
	require.Equal(t, 1, rows)
	require.Equal(t, 1, paid)
}

// Journal-level state invariants for a binding whose settlement was attempted:
// the request ID never changes, a failed generation returns to settling with
// the original settling_at and sealed result, concurrent claims have exactly
// one owner, and settlement is finished exactly once.
func TestJournalSettledRowStateInvariants(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	journal, err := NewPostgresJournal(t.Context(), fx.pool)
	require.NoError(t, err)
	ctx := t.Context()
	req := bindExact(httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil), "/v1/messages", "synthetic", []byte(paidInput))
	nonce := fmt.Sprintf("0x%064x", 98)
	owner, owned, err := journal.claim(ctx, req, reclaimPayer, nonce, "original")
	require.NoError(t, err)
	require.True(t, owned)
	require.Equal(t, "original", owner)
	require.True(t, journal.prepare(ctx, req, owner, []byte("first\x00result")))
	var settlingAt time.Time
	require.NoError(t, fx.pool.QueryRow(ctx, `SELECT settling_at FROM router.x402_payments WHERE request_id='original'`).Scan(&settlingAt))

	// An active settling row is not claimable.
	_, owned, err = journal.claim(ctx, req, reclaimPayer, nonce, "reclaim-1")
	require.NoError(t, err)
	require.False(t, owned)

	// A stale reclaim keeps the identity and the original settling_at...
	_, err = fx.pool.Exec(ctx, `UPDATE router.x402_payments SET settling_at=settling_at-interval '10 minutes' WHERE request_id='original'`)
	require.NoError(t, err)
	stale := settlingAt.Add(-10 * time.Minute)
	owner, owned, err = journal.claim(ctx, req, reclaimPayer, nonce, "reclaim-2")
	require.NoError(t, err)
	require.True(t, owned)
	require.Equal(t, "original", owner)
	type row struct {
		state  string
		at     time.Time
		result []byte
	}
	var current row
	read := func() row {
		t.Helper()
		require.NoError(t, fx.pool.QueryRow(ctx, `SELECT state, settling_at, result FROM router.x402_payments WHERE request_id='original'`).Scan(&current.state, &current.at, &current.result))
		return current
	}
	require.Equal(t, "generating", read().state)
	require.True(t, stale.Equal(read().at))
	// ...and a failed generation returns to settling, never to retry, with
	// the first sealed result left in place for reconciliation.
	journal.release(ctx, owner)
	current = read()
	require.Equal(t, "settling", current.state)
	require.True(t, stale.Equal(current.at))
	opened, err := req.cipher.Open(nil, nil, current.result, req.binding)
	require.NoError(t, err)
	require.Equal(t, "first\x00result", string(opened))

	// Concurrent claims of the stale fenced row: exactly one owner.
	const peers = 8
	owners := make(chan string, peers)
	errs := make(chan error, peers)
	var wg sync.WaitGroup
	for range peers {
		wg.Go(func() {
			owner, owned, err := journal.claim(ctx, req, reclaimPayer, nonce, "concurrent")
			if err != nil {
				errs <- err
				return
			}
			if owned {
				owners <- owner
			}
		})
	}
	wg.Wait()
	close(owners)
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Len(t, owners, 1)
	for owner := range owners {
		require.Equal(t, "original", owner)
		require.True(t, journal.prepare(ctx, req, owner, []byte("second\x00result")))
	}
	require.NoError(t, fx.pool.QueryRow(ctx, `SELECT state, settling_at FROM router.x402_payments WHERE request_id='original'`).Scan(&current.state, &current.at))
	require.Equal(t, "settling", current.state)
	require.False(t, current.at.Equal(stale), "a second preparation starts a new settlement window")

	receipt := base64.StdEncoding.EncodeToString([]byte(settleOK))
	require.True(t, journal.finish(ctx, "original", receipt))
	require.False(t, journal.finish(ctx, "original", receipt))
	journal.release(ctx, "original")
	require.Equal(t, "paid", read().state)
	_, owned, err = journal.claim(ctx, req, reclaimPayer, nonce, "after-paid")
	require.NoError(t, err)
	require.False(t, owned)
	require.Equal(t, "paid", read().state)
}

func ageSettlingRows(t *testing.T, fx *exactRecoveryFixture, assignment string) {
	t.Helper()
	_, err := fx.pool.Exec(t.Context(), `UPDATE router.x402_payments SET started=now()-interval '10 minutes', `+assignment+` WHERE state IN ('settling','paid')`)
	require.NoError(t, err)
}
