package paymentedge

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
)

const settlingReclaimAge = 30 * time.Second

type PostgresJournal struct{ db PostgresDB }

func NewPostgresJournal(ctx context.Context, db PostgresDB) (*PostgresJournal, error) {
	_, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS router.x402_payments (
		payment BYTEA PRIMARY KEY,
		idempotency BYTEA UNIQUE,
		binding BYTEA NOT NULL UNIQUE,
		request_id TEXT NOT NULL UNIQUE,
		started TIMESTAMPTZ NOT NULL DEFAULT now(),
		settling_at TIMESTAMPTZ,
		state TEXT NOT NULL CHECK (state IN ('generating','retry','settling','paid')),
		result BYTEA,
		receipt TEXT NOT NULL DEFAULT '',
		payer TEXT,
		paid_at TIMESTAMPTZ
	)`)
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(ctx, `ALTER TABLE router.x402_payments
		ADD COLUMN IF NOT EXISTS payer TEXT, ADD COLUMN IF NOT EXISTS paid_at TIMESTAMPTZ,
		ADD COLUMN IF NOT EXISTS settling_at TIMESTAMPTZ`)
	if err != nil {
		return nil, err
	}

	return &PostgresJournal{db: db}, nil
}

type exactRequest struct {
	binding, idempotency []byte
	cipher               cipher.AEAD
}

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
	block, _ := aes.NewCipher(secret)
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
	settlingAt         time.Time
	settleAttempted    bool
}

func (j *PostgresJournal) lookup(ctx context.Context, req exactRequest) (exactRecord, error) {
	var rec exactRecord
	err := j.db.QueryRow(ctx, `SELECT request_id, state, receipt, CASE WHEN state='paid' THEN result END,
		COALESCE(settling_at, started), state='settling' OR settling_at IS NOT NULL
		FROM router.x402_payments WHERE binding=$1`, req.binding).Scan(&rec.id, &rec.state, &rec.receipt, &rec.result, &rec.settlingAt, &rec.settleAttempted)
	if errors.Is(err, sql.ErrNoRows) {
		return exactRecord{}, nil
	}
	if err == nil && rec.state == "paid" {
		rec.result, err = req.cipher.Open(nil, nil, rec.result, req.binding)
	}
	return rec, err
}

func (j *PostgresJournal) claim(ctx context.Context, req exactRequest, payer, nonce, id string) (owner string, owned bool, err error) {
	payment := sha256.Sum256([]byte(BaseNetwork + "\n" + BaseUSDCAsset + "\n" + strings.ToLower(payer) + "\n" + strings.ToLower(nonce)))
	tag, err := j.db.Exec(ctx, `INSERT INTO router.x402_payments(payment,idempotency,binding,request_id,state)
		VALUES ($1,$2,$3,$4,'generating') ON CONFLICT DO NOTHING`, payment[:], req.idempotency, req.binding, id)
	if err != nil || tag.RowsAffected() == 1 {
		return id, err == nil, err
	}
	err = j.db.QueryRow(ctx, `UPDATE router.x402_payments SET state='generating', started=now(),
		request_id=CASE WHEN state='settling' OR settling_at IS NOT NULL THEN request_id ELSE $2 END,
		settling_at=CASE WHEN state='settling' THEN COALESCE(settling_at, started) ELSE settling_at END
		WHERE binding=$1 AND (state='retry' OR (state='generating' AND started < now()-interval '5 minutes')
		OR (state='settling' AND COALESCE(settling_at, started) < $3))
		RETURNING request_id`, req.binding, id, time.Now().Add(-settlingReclaimAge)).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return owner, err == nil, err
}

func (j *PostgresJournal) release(ctx context.Context, id string) {
	_, _ = j.db.Exec(ctx, `UPDATE router.x402_payments
		SET state=CASE WHEN settling_at IS NOT NULL THEN 'settling' ELSE 'retry' END
		WHERE request_id=$1 AND state='generating'`, id)
}

func (j *PostgresJournal) claimL402(ctx context.Context, paymentHash []byte, id string) (bool, error) {
	binding := sha256.Sum256(append([]byte("l402\n"), paymentHash...))
	tag, err := j.db.Exec(ctx, `INSERT INTO router.x402_payments(payment,binding,request_id,state,paid_at)
		VALUES ($1,$2,$3,'paid',now()) ON CONFLICT (payment) DO NOTHING`, paymentHash, binding[:], id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (j *PostgresJournal) prepare(ctx context.Context, req exactRequest, id string, result []byte) bool {
	if req.cipher.NonceSize() != 0 {
		return false
	}
	sealed := req.cipher.Seal(nil, nil, result, req.binding)
	tag, err := j.db.Exec(ctx, `UPDATE router.x402_payments SET result=$2,state='settling',settling_at=now()
		WHERE request_id=$1 AND state='generating'`, id, sealed)
	return err == nil && tag.RowsAffected() == 1
}

func (j *PostgresJournal) finish(ctx context.Context, id, receipt string) bool {
	tag, err := j.db.Exec(ctx, `UPDATE router.x402_payments SET receipt=$2,state='paid',payer=$3,paid_at=now()
		WHERE request_id=$1 AND state='settling'`, id, receipt, settlementPayer(receipt))
	return err == nil && tag.RowsAffected() == 1
}

type PaidWallet struct {
	Address  string
	Payments int64
	LastPaid time.Time
}

const (
	defaultWalletLimit = 50
	maxWalletLimit     = 200
)

func walletLimit(limit int) int {
	if limit <= 0 {
		return defaultWalletLimit
	}
	return min(limit, maxWalletLimit)
}

func (j *PostgresJournal) PaidWallet(ctx context.Context, address string) (PaidWallet, bool, error) {
	address, ok := normalizePayer(address)
	if !ok {
		return PaidWallet{}, false, nil
	}
	wallet := PaidWallet{Address: address}
	var last sql.NullTime
	err := j.db.QueryRow(ctx, `SELECT count(*), max(paid_at) FROM router.x402_payments
		WHERE state='paid' AND payer=$1 AND paid_at IS NOT NULL`, address).Scan(&wallet.Payments, &last)
	if err != nil || wallet.Payments == 0 || !last.Valid {
		return PaidWallet{}, false, err
	}
	wallet.LastPaid = last.Time
	return wallet, true, nil
}

func (j *PostgresJournal) PaidWallets(ctx context.Context, limit int) ([]PaidWallet, error) {
	rows, err := j.db.Query(ctx, `SELECT payer, count(*), max(paid_at) FROM router.x402_payments
		WHERE state='paid' AND payer IS NOT NULL AND paid_at IS NOT NULL
		GROUP BY payer ORDER BY max(paid_at) DESC, payer ASC LIMIT $1`, walletLimit(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var wallets []PaidWallet
	for rows.Next() {
		var wallet PaidWallet
		if err := rows.Scan(&wallet.Address, &wallet.Payments, &wallet.LastPaid); err != nil {
			return nil, err
		}
		wallets = append(wallets, wallet)
	}
	return wallets, rows.Err()
}

func settlementPayer(receipt string) any {
	raw, err := base64.StdEncoding.DecodeString(receipt)
	if err != nil {
		return nil
	}
	var settlement struct {
		Payer string `json:"payer"`
	}
	if decodeOneJSON(bytes.NewReader(raw), &settlement) != nil {
		return nil
	}
	payer, ok := normalizePayer(settlement.Payer)
	if !ok {
		return nil
	}
	return payer
}

func normalizePayer(value string) (string, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 42 || !strings.HasPrefix(value, "0x") {
		return "", false
	}
	if _, err := hex.DecodeString(value[2:]); err != nil {
		return "", false
	}
	return value, true
}
