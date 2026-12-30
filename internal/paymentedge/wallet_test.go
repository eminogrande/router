package paymentedge

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	walletA  = "0x1000000000000000000000000000000000000001"
	walletB  = "0xAbCdEf0000000000000000000000000000000001"
	walletLC = "0xabcdef0000000000000000000000000000000001"
)

type walletFixture struct {
	pool        *pgxpool.Pool
	journal     *PostgresJournal
	engine      *gin.Engine
	validBefore string
}

// newWalletFixture settles against a synthetic facilitator that echoes the
// authorization payer it was handed, as the deployed facilitator does.
func newWalletFixture(t *testing.T) *walletFixture {
	t.Helper()
	pool := paymentDB(t)
	journal, err := NewPostgresJournal(t.Context(), pool)
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		var request facilitatorRequest
		if !assert.NoError(t, json.Unmarshal(body, &request)) {
			return
		}
		var payload x402PaymentPayload
		if !assert.NoError(t, json.Unmarshal(request.PaymentPayload, &payload)) {
			return
		}
		from := payload.Payload.Authorization.From
		if r.URL.Path == "/verify" {
			_, _ = fmt.Fprintf(w, `{"isValid":true,"payer":%q}`, from)
			return
		}
		_, _ = fmt.Fprintf(w, `{"success":true,"transaction":"0xabababababababababababababababababababababababababababababababab","network":"eip155:8453","payer":%q}`, from)
	}))
	t.Cleanup(server.Close)
	engine := paidEngine(t, Config{Journal: journal}, server, func(c *gin.Context) {
		c.JSON(http.StatusOK, json.RawMessage(paidMessage))
	})
	return &walletFixture{pool: pool, journal: journal, engine: engine, validBefore: fmt.Sprintf("%d", time.Now().Unix()+55)}
}

func (fx *walletFixture) pay(t *testing.T, nonce uint64, from, key string) *httptest.ResponseRecorder {
	t.Helper()
	_, payload := validX402Payload(t)
	payload.Payload.Authorization.From = from
	payload.Payload.Authorization.Nonce = fmt.Sprintf("0x%064x", nonce)
	payload.Payload.Authorization.ValidBefore = fx.validBefore
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	return paidPost(t.Context(), fx.engine, "/v1/messages", base64.StdEncoding.EncodeToString(raw), key, paidInput)
}

func requireWallet(t *testing.T, journal *PostgresJournal, address string, payments int64) PaidWallet {
	t.Helper()
	wallet, found, err := journal.PaidWallet(t.Context(), address)
	require.NoError(t, err)
	require.True(t, found, "wallet %s must be paid", address)
	require.Equal(t, payments, wallet.Payments)
	return wallet
}

func TestPaidWalletCreditsEachSettlementOnce(t *testing.T) {
	fx := newWalletFixture(t)

	first := fx.pay(t, 1, walletA, "wallet-a")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	wallet := requireWallet(t, fx.journal, walletA, 1)
	require.WithinDuration(t, time.Now(), wallet.LastPaid, time.Minute)
	var receipt, storedPayer string
	var paidAt time.Time
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT receipt, payer, paid_at FROM router.x402_payments
		WHERE state='paid' AND payer=$1`, walletA).Scan(&receipt, &storedPayer, &paidAt))
	require.NotEmpty(t, receipt)
	require.False(t, paidAt.IsZero())

	// Replaying the identical request returns the stored result without a
	// second settlement, so the wallet aggregate must not move.
	started := time.Now().Add(-time.Hour)
	_, err := fx.pool.Exec(t.Context(), `UPDATE router.x402_payments SET paid_at=$1 WHERE state='paid'`, started)
	require.NoError(t, err)
	replay := fx.pay(t, 1, walletA, "wallet-a")
	require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
	require.Equal(t, first.Body.String(), replay.Body.String())
	require.Equal(t, first.Header().Get(PaymentResponseHeader), replay.Header().Get(PaymentResponseHeader))
	require.WithinDuration(t, started, requireWallet(t, fx.journal, walletA, 1).LastPaid, time.Second)

	// A second, distinct settlement is a second paid wallet event.
	require.Equal(t, http.StatusOK, fx.pay(t, 2, walletA, "wallet-a-2").Code)
	second := requireWallet(t, fx.journal, walletA, 2)
	require.True(t, second.LastPaid.After(started))

	// The stored identity is the lowercase address, so case does not fork wallets.
	require.Equal(t, http.StatusOK, fx.pay(t, 3, walletB, "wallet-b").Code)
	mixed := requireWallet(t, fx.journal, walletB, 1)
	require.Equal(t, walletLC, mixed.Address)
	require.Equal(t, int64(1), mixed.Payments)

	summaries, err := fx.journal.PaidWallets(t.Context(), 10)
	require.NoError(t, err)
	require.Len(t, summaries, 2)
	require.Equal(t, walletLC, summaries[0].Address)
	require.Equal(t, int64(1), summaries[0].Payments)
	require.Equal(t, walletA, summaries[1].Address)
	require.Equal(t, int64(2), summaries[1].Payments)

	bounded, err := fx.journal.PaidWallets(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, bounded, 1)

	// Unknown and non-address text never reaches the database.
	_, found, err := fx.journal.PaidWallet(t.Context(), "0x00000000000000000000000000000000000000ff")
	require.NoError(t, err)
	require.False(t, found)
	for _, junk := range []string{"", "wallet-a", "0x1234", strings.Repeat("a", 42), "0x" + strings.Repeat("z", 40)} {
		_, found, err := fx.journal.PaidWallet(t.Context(), junk)
		require.NoError(t, err)
		require.False(t, found, junk)
	}

	// A settlement that has not reached paid is not wallet income.
	_, err = fx.pool.Exec(t.Context(), `INSERT INTO router.x402_payments(payment,binding,request_id,state,payer)
		VALUES ($1,$2,$3,'settling',$4)`, []byte{7}, []byte{7}, "wallet-settling", walletA)
	require.NoError(t, err)
	requireWallet(t, fx.journal, walletA, 2)
}

func TestJournalUpgradesLegacyPaymentsWithoutTrustingStoredText(t *testing.T) {
	pool := paymentDB(t)
	_, err := pool.Exec(t.Context(), `CREATE TABLE router.x402_payments (
		payment BYTEA PRIMARY KEY,
		idempotency BYTEA UNIQUE,
		binding BYTEA NOT NULL UNIQUE,
		request_id TEXT NOT NULL UNIQUE,
		started TIMESTAMPTZ NOT NULL DEFAULT now(),
		state TEXT NOT NULL CHECK (state IN ('generating','retry','settling','paid')),
		result BYTEA,
		receipt TEXT NOT NULL DEFAULT ''
	)`)
	require.NoError(t, err)
	legacyReceipt, err := json.Marshal(map[string]string{
		"success": "true", "transaction": "0x" + strings.Repeat("ab", 32),
		"network": BaseNetwork, "payer": walletA,
	})
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `INSERT INTO router.x402_payments(payment,binding,request_id,state,receipt)
		VALUES ($1,$2,$3,'paid',$4)`, []byte{1}, []byte{1}, "legacy-paid", base64.StdEncoding.EncodeToString(legacyReceipt))
	require.NoError(t, err)

	journal, err := NewPostgresJournal(t.Context(), pool)
	require.NoError(t, err)

	var payer *string
	var paidAt *time.Time
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT payer::text, paid_at FROM router.x402_payments`).Scan(&payer, &paidAt))
	require.Nil(t, payer, "historical receipts must not be re-read as verified identity")
	require.Nil(t, paidAt)

	_, found, err := journal.PaidWallet(t.Context(), walletA)
	require.NoError(t, err)
	require.False(t, found)
	summaries, err := journal.PaidWallets(t.Context(), 10)
	require.NoError(t, err)
	require.Empty(t, summaries)

	// Running the upgrade twice is harmless.
	_, err = NewPostgresJournal(t.Context(), pool)
	require.NoError(t, err)
}

func TestPaidTransitionWithoutVerifiedPayerRecordsNoWallet(t *testing.T) {
	fx := newWalletFixture(t)
	req := bindExact(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil), "/v1/messages", "synthetic", []byte(paidInput))
	owner, claimed, err := fx.journal.claim(t.Context(), req, walletA, "0x"+strings.Repeat("22", 32), "wallet-no-payer")
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, "wallet-no-payer", owner)
	require.True(t, fx.journal.prepare(t.Context(), req, "wallet-no-payer", []byte("synthetic")))

	// A receipt that names no valid payer still records the paid outcome; it
	// must not invent a wallet from malformed or unverified text.
	noPayer := base64.StdEncoding.EncodeToString([]byte(`{"success":true,"transaction":"0x` + strings.Repeat("ab", 32) + `","network":"eip155:8453"}`))
	require.True(t, fx.journal.finish(t.Context(), "wallet-no-payer", noPayer))
	_, found, err := fx.journal.PaidWallet(t.Context(), walletA)
	require.NoError(t, err)
	require.False(t, found)

	// Paid is terminal: a later finish cannot credit anything, even when it
	// carries a valid receipt for a replay of the same payment.
	require.False(t, fx.journal.finish(t.Context(), "wallet-no-payer", base64.StdEncoding.EncodeToString([]byte(settleOK))))
	_, found, err = fx.journal.PaidWallet(t.Context(), walletA)
	require.NoError(t, err)
	require.False(t, found)

	var state string
	var payer *string
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT state, payer::text FROM router.x402_payments WHERE request_id='wallet-no-payer'`).Scan(&state, &payer))
	require.Equal(t, "paid", state)
	require.Nil(t, payer)
}

func TestWalletLimitIsBounded(t *testing.T) {
	require.Equal(t, defaultWalletLimit, walletLimit(0))
	require.Equal(t, defaultWalletLimit, walletLimit(-5))
	require.Equal(t, maxWalletLimit, walletLimit(maxWalletLimit+1))
	require.Equal(t, maxWalletLimit, walletLimit(10000))
	require.Equal(t, 7, walletLimit(7))
}
