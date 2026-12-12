package paymentedge

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

// PostgresJournal uses single-statement commits. No transaction or connection is
// held while generating a completion or calling the facilitator.
type PostgresJournal struct{ db PostgresDB }

func NewPostgresJournal(ctx context.Context, db PostgresDB) (*PostgresJournal, error) {
	_, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS router.x402_payments (
		payment BYTEA PRIMARY KEY,
		idempotency BYTEA UNIQUE,
		binding BYTEA NOT NULL UNIQUE,
		request_id TEXT NOT NULL UNIQUE,
		started TIMESTAMPTZ NOT NULL DEFAULT now(),
		state TEXT NOT NULL CHECK (state IN ('generating','retry','settling','paid')),
		result BYTEA,
		receipt TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		return nil, err
	}
	return &PostgresJournal{db: db}, nil
}

type exactRequest struct {
	binding, idempotency []byte
	cipher               cipher.AEAD
}

// The proof, request body and optional idempotency key must all match, even
// after the nonce is spent. Only a one-way binding and sealed output persist.
func bindExact(r *http.Request, resource, proof string, body []byte) exactRequest {
	h := sha256.New()
	key := r.Header.Get("Idempotency-Key")
	for _, s := range []string{r.Method, resource, proof, key, r.Header.Get("X-PR-Salt"), r.Header.Get("Anthropic-Version"), r.Header.Get("Anthropic-Beta")} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	h.Write(body)
	secret := h.Sum(nil)
	binding := sha256.Sum256(secret)
	block, _ := aes.NewCipher(secret) // SHA-256 always produces an AES-256 key.
	sealed, _ := cipher.NewGCMWithRandomNonce(block)
	req := exactRequest{binding: binding[:], cipher: sealed}
	if key != "" {
		digest := sha256.Sum256([]byte(key))
		req.idempotency = digest[:]
	}
	return req
}

type exactRecord struct {
	id, state, receipt string
	result             []byte
}

func (j *PostgresJournal) lookup(ctx context.Context, req exactRequest) (exactRecord, error) {
	var rec exactRecord
	err := j.db.QueryRow(ctx, `SELECT request_id, state, receipt, CASE WHEN state='paid' THEN result END
		FROM router.x402_payments WHERE binding=$1`, req.binding).Scan(&rec.id, &rec.state, &rec.receipt, &rec.result)
	if errors.Is(err, sql.ErrNoRows) {
		return exactRecord{}, nil
	}
	if err == nil && rec.state == "paid" {
		rec.result, err = req.cipher.Open(nil, nil, rec.result, req.binding)
	}
	return rec, err
}

// Only a verified payer may reserve either unique key. Unfinished generation
// can be reclaimed, fenced by a new request ID. Settling is never reclaimed.
func (j *PostgresJournal) claim(ctx context.Context, req exactRequest, payer, nonce, id string) (bool, error) {
	payment := sha256.Sum256([]byte(BaseNetwork + "\n" + BaseUSDCAsset + "\n" + strings.ToLower(payer) + "\n" + strings.ToLower(nonce)))
	tag, err := j.db.Exec(ctx, `INSERT INTO router.x402_payments(payment,idempotency,binding,request_id,state)
		VALUES ($1,$2,$3,$4,'generating') ON CONFLICT DO NOTHING`, payment[:], req.idempotency, req.binding, id)
	if err != nil || tag.RowsAffected() == 1 {
		return err == nil, err
	}
	tag, err = j.db.Exec(ctx, `UPDATE router.x402_payments SET state='generating', request_id=$2, started=now()
		WHERE binding=$1 AND (state='retry' OR (state='generating' AND started < now()-interval '5 minutes'))`, req.binding, id)
	return tag.RowsAffected() == 1, err
}

func (j *PostgresJournal) release(ctx context.Context, id string) {
	_, _ = j.db.Exec(ctx, `UPDATE router.x402_payments SET state='retry' WHERE request_id=$1 AND state='generating'`, id)
}

// Committing the complete result AND consuming the only permission to call
// /settle is one atomic write. A crash from here on requires reconciliation.
func (j *PostgresJournal) prepare(ctx context.Context, req exactRequest, id string, result []byte) bool {
	sealed := req.cipher.Seal(nil, nil, result, req.binding)
	tag, err := j.db.Exec(ctx, `UPDATE router.x402_payments SET result=$2,state='settling'
		WHERE request_id=$1 AND state='generating'`, id, sealed)
	return err == nil && tag.RowsAffected() == 1
}

func (j *PostgresJournal) finish(ctx context.Context, id, receipt string) bool {
	tag, err := j.db.Exec(ctx, `UPDATE router.x402_payments SET receipt=$2,state='paid'
		WHERE request_id=$1 AND state='settling'`, id, receipt)
	return err == nil && tag.RowsAffected() == 1
}
