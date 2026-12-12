package paymentedge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	AccountKindWallet = "wallet"
	AccountKindToken  = "token"

	maxAccountTurns = 200
)

var (
	ErrAccountNotFound  = errors.New("account not found")
	walletAddressRegexp = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
)

type ModelUsage struct {
	Requests     int64   `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	SpendUSD     float64 `json:"spend_usd"`
}

type Account struct {
	ID           string                `json:"id"`
	Kind         string                `json:"kind"`
	DisplayName  string                `json:"display_name,omitempty"`
	FirstSeen    time.Time             `json:"first_seen"`
	LastSeen     time.Time             `json:"last_seen"`
	RequestCount int64                 `json:"request_count"`
	InputTokens  int64                 `json:"input_tokens"`
	OutputTokens int64                 `json:"output_tokens"`
	SpendUSD     float64               `json:"estimated_spend_usd"`
	ModelUsage   map[string]ModelUsage `json:"model_usage"`
}

type AccountTurn struct {
	Time         time.Time `json:"time"`
	Model        string    `json:"model"`
	Provider     string    `json:"provider"`
	InputTokens  int64     `json:"input_tokens"`
	OutputTokens int64     `json:"output_tokens"`
	CostUSD      float64   `json:"cost_usd"`
	ErrorClass   string    `json:"error_class,omitempty"`
	Status       int       `json:"status"`
}

type AccountStore interface {
	RecordTurn(ctx context.Context, id, kind, displayName string, turn AccountTurn) error
	ListAccounts(ctx context.Context) ([]Account, error)
	GetAccount(ctx context.Context, id string) (Account, []AccountTurn, error)
}

func payerAccount(payment Payment) (id, kind string, ok bool) {
	switch payment.Rail {
	case RailX402:
		raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(payment.Credential))
		if err != nil {
			return "", "", false
		}
		var payload x402PaymentPayload
		if err := decodeOneJSON(bytes.NewReader(raw), &payload); err != nil {
			return "", "", false
		}
		from := strings.ToLower(strings.TrimSpace(payload.Payload.Authorization.From))
		if !walletAddressRegexp.MatchString(from) {
			return "", "", false
		}
		return from, AccountKindWallet, true
	case RailL402:
		encodedMacaroon, _, found := strings.Cut(strings.TrimSpace(payment.Credential), ":")
		if !found {
			return "", "", false
		}
		macaroonBytes, err := decodeBase64(strings.TrimSpace(encodedMacaroon))
		if err != nil {
			return "", "", false
		}
		macaroon, err := parseMacaroon(macaroonBytes)
		if err != nil {
			return "", "", false
		}
		matches := paymentHashPattern.FindSubmatch(macaroon.identifier)
		if len(matches) != 2 {
			return "", "", false
		}
		return "l402:" + strings.ToLower(string(matches[1])), AccountKindWallet, true
	default:
		return "", "", false
	}
}

func tokenAccountID(tokenID string) string { return "token:" + tokenID }

type MemoryAccountStore struct {
	mu       sync.Mutex
	accounts map[string]*Account
	turns    map[string][]AccountTurn
}

func NewMemoryAccountStore() *MemoryAccountStore {
	return &MemoryAccountStore{accounts: make(map[string]*Account), turns: make(map[string][]AccountTurn)}
}

func (s *MemoryAccountStore) RecordTurn(_ context.Context, id, kind, displayName string, turn AccountTurn) error {
	if id == "" {
		return errors.New("account id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	account, exists := s.accounts[id]
	if !exists {
		account = &Account{ID: id, Kind: kind, FirstSeen: turn.Time, ModelUsage: make(map[string]ModelUsage)}
		s.accounts[id] = account
	}
	if displayName != "" {
		account.DisplayName = displayName
	}
	account.LastSeen = turn.Time
	account.RequestCount++
	account.InputTokens += turn.InputTokens
	account.OutputTokens += turn.OutputTokens
	account.SpendUSD += turn.CostUSD
	model := turn.Model
	if model == "" {
		model = "unknown"
	}
	usage := account.ModelUsage[model]
	usage.Requests++
	usage.InputTokens += turn.InputTokens
	usage.OutputTokens += turn.OutputTokens
	usage.SpendUSD += turn.CostUSD
	account.ModelUsage[model] = usage
	turns := append(s.turns[id], turn)
	if len(turns) > maxAccountTurns {
		turns = turns[len(turns)-maxAccountTurns:]
	}
	s.turns[id] = turns
	return nil
}

func (s *MemoryAccountStore) ListAccounts(_ context.Context) ([]Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	accounts := make([]Account, 0, len(s.accounts))
	for _, account := range s.accounts {
		accounts = append(accounts, *account)
	}
	sort.Slice(accounts, func(i, j int) bool {
		if accounts[i].LastSeen.Equal(accounts[j].LastSeen) {
			return accounts[i].ID < accounts[j].ID
		}
		return accounts[i].LastSeen.After(accounts[j].LastSeen)
	})
	return accounts, nil
}

func (s *MemoryAccountStore) GetAccount(_ context.Context, id string) (Account, []AccountTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	account, exists := s.accounts[id]
	if !exists {
		return Account{}, nil, ErrAccountNotFound
	}
	turns := append([]AccountTurn(nil), s.turns[id]...)
	for i, j := 0, len(turns)-1; i < j; i, j = i+1, j-1 {
		turns[i], turns[j] = turns[j], turns[i]
	}
	return *account, turns, nil
}

type PostgresAccountStore struct {
	db PostgresDB
}

func NewPostgresAccountStore(ctx context.Context, db PostgresDB) (*PostgresAccountStore, error) {
	if db == nil {
		return nil, errors.New("postgres account store requires a database")
	}
	const schema = `
CREATE TABLE IF NOT EXISTS router.nuri_accounts (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('wallet', 'token')),
    display_name TEXT NOT NULL DEFAULT '',
    first_seen TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    request_count BIGINT NOT NULL DEFAULT 0 CHECK (request_count >= 0),
    input_tokens BIGINT NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens BIGINT NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    estimated_spend_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    model_usage JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE TABLE IF NOT EXISTS router.nuri_account_turns (
    id BIGSERIAL PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES router.nuri_accounts(id) ON DELETE CASCADE,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    model TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT '',
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    error_class TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS nuri_account_turns_account_time
    ON router.nuri_account_turns (account_id, recorded_at DESC, id DESC)`
	if _, err := db.Exec(ctx, schema); err != nil {
		return nil, fmt.Errorf("create nuri account tables: %w", err)
	}
	return &PostgresAccountStore{db: db}, nil
}

func (s *PostgresAccountStore) RecordTurn(ctx context.Context, id, kind, displayName string, turn AccountTurn) error {
	if id == "" {
		return errors.New("account id is required")
	}
	model := turn.Model
	if model == "" {
		model = "unknown"
	}
	if _, err := s.db.Exec(ctx, `
INSERT INTO router.nuri_accounts AS a
    (id, kind, display_name, first_seen, last_seen, request_count, input_tokens, output_tokens, estimated_spend_usd, model_usage)
VALUES ($1, $2, $3, $4, $4, 1, $5, $6, $7,
    jsonb_build_object($8::text, jsonb_build_object('requests', 1, 'input_tokens', $5, 'output_tokens', $6, 'spend_usd', $7)))
ON CONFLICT (id) DO UPDATE SET
    last_seen = EXCLUDED.last_seen,
    display_name = CASE WHEN EXCLUDED.display_name <> '' THEN EXCLUDED.display_name ELSE a.display_name END,
    request_count = a.request_count + 1,
    input_tokens = a.input_tokens + EXCLUDED.input_tokens,
    output_tokens = a.output_tokens + EXCLUDED.output_tokens,
    estimated_spend_usd = a.estimated_spend_usd + EXCLUDED.estimated_spend_usd,
    model_usage = a.model_usage || jsonb_build_object($8::text, jsonb_build_object(
        'requests', COALESCE((a.model_usage->$8->>'requests')::bigint, 0) + 1,
        'input_tokens', COALESCE((a.model_usage->$8->>'input_tokens')::bigint, 0) + $5,
        'output_tokens', COALESCE((a.model_usage->$8->>'output_tokens')::bigint, 0) + $6,
        'spend_usd', COALESCE((a.model_usage->$8->>'spend_usd')::double precision, 0) + $7))`,
		id, kind, displayName, turn.Time.UTC(), turn.InputTokens, turn.OutputTokens, turn.CostUSD, model); err != nil {
		return fmt.Errorf("record nuri account: %w", err)
	}
	if _, err := s.db.Exec(ctx, `
INSERT INTO router.nuri_account_turns (account_id, recorded_at, model, provider, input_tokens, output_tokens, cost_usd, error_class, status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		id, turn.Time.UTC(), turn.Model, turn.Provider, turn.InputTokens, turn.OutputTokens, turn.CostUSD, turn.ErrorClass, turn.Status); err != nil {
		return fmt.Errorf("record nuri account turn: %w", err)
	}
	if _, err := s.db.Exec(ctx, `
DELETE FROM router.nuri_account_turns
WHERE account_id = $1 AND id NOT IN (
    SELECT id FROM router.nuri_account_turns
    WHERE account_id = $1
    ORDER BY recorded_at DESC, id DESC
    LIMIT $2
)`, id, maxAccountTurns); err != nil {
		return fmt.Errorf("prune nuri account turns: %w", err)
	}
	return nil
}

const accountColumns = `id, kind, display_name, first_seen, last_seen, request_count, input_tokens, output_tokens, estimated_spend_usd, model_usage`

func (s *PostgresAccountStore) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.db.Query(ctx, `
SELECT `+accountColumns+`
FROM router.nuri_accounts
ORDER BY last_seen DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("list nuri accounts: %w", err)
	}
	defer rows.Close()
	accounts := make([]Account, 0)
	for rows.Next() {
		account, err := scanAccount(rows)
		if err != nil {
			return nil, fmt.Errorf("scan nuri account: %w", err)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list nuri accounts: %w", err)
	}
	return accounts, nil
}

func (s *PostgresAccountStore) GetAccount(ctx context.Context, id string) (Account, []AccountTurn, error) {
	account, err := scanAccount(s.db.QueryRow(ctx, `
SELECT `+accountColumns+`
FROM router.nuri_accounts
WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, nil, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, nil, fmt.Errorf("get nuri account: %w", err)
	}
	rows, err := s.db.Query(ctx, `
SELECT recorded_at, model, provider, input_tokens, output_tokens, cost_usd, error_class, status
FROM router.nuri_account_turns
WHERE account_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT $2`, id, maxAccountTurns)
	if err != nil {
		return Account{}, nil, fmt.Errorf("list nuri account turns: %w", err)
	}
	defer rows.Close()
	turns := make([]AccountTurn, 0)
	for rows.Next() {
		var turn AccountTurn
		if err := rows.Scan(&turn.Time, &turn.Model, &turn.Provider, &turn.InputTokens, &turn.OutputTokens, &turn.CostUSD, &turn.ErrorClass, &turn.Status); err != nil {
			return Account{}, nil, fmt.Errorf("scan nuri account turn: %w", err)
		}
		turn.Time = turn.Time.UTC()
		turns = append(turns, turn)
	}
	if err := rows.Err(); err != nil {
		return Account{}, nil, fmt.Errorf("list nuri account turns: %w", err)
	}
	return account, turns, nil
}

func scanAccount(scanner tokenScanner) (Account, error) {
	var account Account
	var modelUsage []byte
	if err := scanner.Scan(&account.ID, &account.Kind, &account.DisplayName, &account.FirstSeen, &account.LastSeen,
		&account.RequestCount, &account.InputTokens, &account.OutputTokens, &account.SpendUSD, &modelUsage); err != nil {
		return Account{}, err
	}
	account.FirstSeen = account.FirstSeen.UTC()
	account.LastSeen = account.LastSeen.UTC()
	account.ModelUsage = make(map[string]ModelUsage)
	if len(modelUsage) > 0 {
		if err := json.Unmarshal(modelUsage, &account.ModelUsage); err != nil {
			return Account{}, fmt.Errorf("decode model usage: %w", err)
		}
	}
	return account, nil
}
