package paymentedge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type l402JournalDB struct {
	PostgresDB
	mu       sync.Mutex
	payments map[string]bool
	inserts  int
	query    string
	args     []any
	err      error
}

func (db *l402JournalDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if !strings.Contains(query, "INSERT INTO router.x402_payments") {
		return pgconn.NewCommandTag("OK"), nil
	}
	db.inserts++
	db.query = query
	db.args = append([]any(nil), args...)
	if db.err != nil {
		return pgconn.CommandTag{}, db.err
	}
	if len(args) == 0 {
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	}
	payment, ok := args[0].([]byte)
	if !ok {
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	}
	if db.payments == nil {
		db.payments = make(map[string]bool)
	}
	key := string(payment)
	if db.payments[key] {
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	}
	db.payments[key] = true
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func syntheticL402(t *testing.T) (string, []byte, *PayAIVerifier) {
	t.Helper()
	secret := []byte("synthetic-macaroon-root-key")
	preimage := bytes.Repeat([]byte{0x42}, sha256.Size)
	paymentHash := sha256.Sum256(preimage)
	macaroon := testMacaroon(t, secret,
		[]byte("payment_hash="+hex.EncodeToString(paymentHash[:])),
		[][]byte{[]byte("account = synthetic")})
	credential := base64.RawURLEncoding.EncodeToString(macaroon) + ":" + hex.EncodeToString(preimage)
	verifier, err := NewPayAIVerifier(PayAIConfig{PayTo: testPayTo, L402MacaroonSecret: secret})
	require.NoError(t, err)
	return credential, paymentHash[:], verifier
}

func l402TestEngine(t *testing.T, db *l402JournalDB, nextCalls *int) (*gin.Engine, string, []byte) {
	t.Helper()
	credential, paymentHash, verifier := syntheticL402(t)
	engine := paymentTestEngine(Config{
		Enabled: true, X402PayTo: testPayTo, L402Enabled: true,
		Verifier: verifier, Journal: &PostgresJournal{db: db}, InternalRouterKey: "rk_internal",
	}, nextCalls)
	return engine, credential, paymentHash
}

func TestL402PaymentWritesJournalRow(t *testing.T) {
	db := &l402JournalDB{}
	nextCalls := 0
	engine, credential, paymentHash := l402TestEngine(t, db, &nextCalls)

	response := servePaymentRequest(engine, "/v1/messages", map[string]string{
		"Authorization": "L402 " + credential,
	})

	assert.Equal(t, http.StatusNoContent, response.Code)
	assert.Equal(t, 1, nextCalls)
	assert.Equal(t, 1, db.inserts)
	assert.Len(t, db.payments, 1)
	assert.True(t, db.payments[string(paymentHash)])
}

func TestL402PaymentRejectsReplay(t *testing.T) {
	db := &l402JournalDB{}
	nextCalls := 0
	engine, credential, paymentHash := l402TestEngine(t, db, &nextCalls)
	headers := map[string]string{"Authorization": "L402 " + credential}

	first := servePaymentRequest(engine, "/v1/messages", headers)

	assert.Equal(t, http.StatusNoContent, first.Code)
	assert.Equal(t, 1, nextCalls)
	assert.True(t, db.payments[string(paymentHash)])

	replay := servePaymentRequest(engine, "/v1/messages", headers)

	assert.Equal(t, http.StatusPaymentRequired, replay.Code)
	assert.Equal(t, 1, nextCalls)
	assert.Len(t, db.payments, 1)
	assert.Equal(t, 2, db.inserts)
}

func TestL402PaymentFailsClosedWithoutJournal(t *testing.T) {
	for _, test := range []struct {
		name    string
		journal bool
		dbErr   error
	}{
		{name: "missing journal"},
		{name: "journal error", journal: true, dbErr: errors.New("synthetic journal outage")},
	} {
		t.Run(test.name, func(t *testing.T) {
			credential, _, verifier := syntheticL402(t)
			db := &l402JournalDB{err: test.dbErr}
			nextCalls := 0
			cfg := Config{
				Enabled: true, X402PayTo: testPayTo, L402Enabled: true,
				Verifier: verifier, InternalRouterKey: "rk_internal",
			}
			if test.journal {
				cfg.Journal = &PostgresJournal{db: db}
			}
			engine := paymentTestEngine(cfg, &nextCalls)

			response := servePaymentRequest(engine, "/v1/messages", map[string]string{
				"Authorization": "L402 " + credential,
			})

			assert.Equal(t, http.StatusServiceUnavailable, response.Code)
			assert.Zero(t, nextCalls)
		})
	}
}
