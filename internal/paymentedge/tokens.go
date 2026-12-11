package paymentedge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	NuriTokenPrefix    = "nuri_sk_"
	nuriTokenLength    = len(NuriTokenPrefix) + 48
	maxTokenNameLength = 128
)

var (
	ErrInvalidToken     = errors.New("invalid or revoked nuri token")
	ErrTokenNotFound    = errors.New("nuri token not found")
	ErrInvalidTokenName = errors.New("token name must be 1-128 printable characters")
)

// Token is safe to return from administration APIs: it contains neither the
// plaintext credential nor its hash.
type Token struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	KeyPrefix    string     `json:"key_prefix"`
	Active       bool       `json:"active"`
	RequestCount int64      `json:"request_count"`
	CreatedAt    time.Time  `json:"created_at"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
}

type CreatedToken struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	APIKey    string    `json:"api_key"`
	KeyPrefix string    `json:"key_prefix"`
	CreatedAt time.Time `json:"created_at"`
}

// TokenStore atomically authenticates active tokens and increments usage.
type TokenStore interface {
	Create(context.Context, string) (CreatedToken, error)
	Authenticate(context.Context, string) (Token, error)
	List(context.Context) ([]Token, error)
	Revoke(context.Context, string) (Token, error)
}

type tokenRecord struct {
	id           string
	name         string
	hash         [sha256.Size]byte
	keyPrefix    string
	requestCount int64
	createdAt    time.Time
	revokedAt    *time.Time
}

func (r tokenRecord) public() Token {
	var revokedAt *time.Time
	if r.revokedAt != nil {
		value := r.revokedAt.UTC()
		revokedAt = &value
	}
	return Token{
		ID: r.id, Name: r.name, KeyPrefix: r.keyPrefix, Active: r.revokedAt == nil,
		RequestCount: r.requestCount, CreatedAt: r.createdAt.UTC(), RevokedAt: revokedAt,
	}
}

func newTokenRecord(name string) (tokenRecord, string, error) {
	name, err := normalizeTokenName(name)
	if err != nil {
		return tokenRecord{}, "", err
	}
	randomToken := make([]byte, 24)
	randomID := make([]byte, 6)
	if _, err := io.ReadFull(rand.Reader, randomToken); err != nil {
		return tokenRecord{}, "", fmt.Errorf("generate token: %w", err)
	}
	if _, err := io.ReadFull(rand.Reader, randomID); err != nil {
		return tokenRecord{}, "", fmt.Errorf("generate token id: %w", err)
	}
	plaintext := NuriTokenPrefix + hex.EncodeToString(randomToken)
	return tokenRecord{
		id: "key_" + hex.EncodeToString(randomID), name: name, hash: tokenHash(plaintext),
		keyPrefix: plaintext[:16], createdAt: time.Now().UTC(),
	}, plaintext, nil
}

func normalizeTokenName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxTokenNameLength {
		return "", ErrInvalidTokenName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", ErrInvalidTokenName
		}
	}
	return name, nil
}

func tokenHash(token string) [sha256.Size]byte {
	return sha256.Sum256([]byte(token))
}

func validTokenShape(token string) bool {
	if len(token) != nuriTokenLength || !strings.HasPrefix(token, NuriTokenPrefix) {
		return false
	}
	decoded, err := hex.DecodeString(strings.TrimPrefix(token, NuriTokenPrefix))
	return err == nil && len(decoded) == 24
}

// MemoryTokenStore is a concurrency-safe store for tests and local development.
type MemoryTokenStore struct {
	mu       sync.Mutex
	byHash   map[[sha256.Size]byte]tokenRecord
	hashByID map[string][sha256.Size]byte
}

func NewMemoryTokenStore() *MemoryTokenStore {
	return &MemoryTokenStore{
		byHash: make(map[[sha256.Size]byte]tokenRecord), hashByID: make(map[string][sha256.Size]byte),
	}
}

func (s *MemoryTokenStore) Create(_ context.Context, name string) (CreatedToken, error) {
	record, plaintext, err := newTokenRecord(name)
	if err != nil {
		return CreatedToken{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byHash[record.hash]; exists {
		return CreatedToken{}, errors.New("token collision")
	}
	if _, exists := s.hashByID[record.id]; exists {
		return CreatedToken{}, errors.New("token id collision")
	}
	s.byHash[record.hash] = record
	s.hashByID[record.id] = record.hash
	return CreatedToken{
		ID: record.id, Name: record.name, APIKey: plaintext, KeyPrefix: record.keyPrefix, CreatedAt: record.createdAt,
	}, nil
}

func (s *MemoryTokenStore) Authenticate(_ context.Context, plaintext string) (Token, error) {
	if !validTokenShape(plaintext) {
		return Token{}, ErrInvalidToken
	}
	hash := tokenHash(plaintext)
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.byHash[hash]
	if !ok || record.revokedAt != nil {
		return Token{}, ErrInvalidToken
	}
	record.requestCount++
	s.byHash[hash] = record
	return record.public(), nil
}

func (s *MemoryTokenStore) List(_ context.Context) ([]Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := make([]Token, 0, len(s.byHash))
	for _, record := range s.byHash {
		tokens = append(tokens, record.public())
	}
	sort.Slice(tokens, func(i, j int) bool {
		if tokens[i].CreatedAt.Equal(tokens[j].CreatedAt) {
			return tokens[i].ID < tokens[j].ID
		}
		return tokens[i].CreatedAt.Before(tokens[j].CreatedAt)
	})
	return tokens, nil
}

func (s *MemoryTokenStore) Revoke(_ context.Context, id string) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash, ok := s.hashByID[id]
	if !ok {
		return Token{}, ErrTokenNotFound
	}
	record := s.byHash[hash]
	if record.revokedAt == nil {
		now := time.Now().UTC()
		record.revokedAt = &now
		s.byHash[hash] = record
	}
	return record.public(), nil
}

// PostgresDB is implemented by pgxpool.Pool and pgx.Tx.
type PostgresDB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type PostgresTokenStore struct {
	db PostgresDB
}

func NewPostgresTokenStore(ctx context.Context, db PostgresDB) (*PostgresTokenStore, error) {
	if db == nil {
		return nil, errors.New("postgres token store requires a database")
	}
	const schema = `
CREATE TABLE IF NOT EXISTS router.nuri_api_keys (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    key_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(key_hash) = 32),
    key_prefix TEXT NOT NULL,
    request_count BIGINT NOT NULL DEFAULT 0 CHECK (request_count >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    revoked_at TIMESTAMPTZ
)`
	if _, err := db.Exec(ctx, schema); err != nil {
		return nil, fmt.Errorf("create nuri token table: %w", err)
	}
	return &PostgresTokenStore{db: db}, nil
}

func (s *PostgresTokenStore) Create(ctx context.Context, name string) (CreatedToken, error) {
	record, plaintext, err := newTokenRecord(name)
	if err != nil {
		return CreatedToken{}, err
	}
	var createdAt time.Time
	err = s.db.QueryRow(ctx, `
INSERT INTO router.nuri_api_keys (id, name, key_hash, key_prefix, created_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING created_at`, record.id, record.name, record.hash[:], record.keyPrefix, record.createdAt).Scan(&createdAt)
	if err != nil {
		return CreatedToken{}, fmt.Errorf("create nuri token: %w", err)
	}
	return CreatedToken{
		ID: record.id, Name: record.name, APIKey: plaintext, KeyPrefix: record.keyPrefix, CreatedAt: createdAt.UTC(),
	}, nil
}

func (s *PostgresTokenStore) Authenticate(ctx context.Context, plaintext string) (Token, error) {
	if !validTokenShape(plaintext) {
		return Token{}, ErrInvalidToken
	}
	hash := tokenHash(plaintext)
	record, err := scanToken(s.db.QueryRow(ctx, `
UPDATE router.nuri_api_keys
SET request_count = request_count + 1
WHERE key_hash = $1 AND revoked_at IS NULL
RETURNING id, name, key_prefix, request_count, created_at, revoked_at`, hash[:]))
	if errors.Is(err, pgx.ErrNoRows) {
		return Token{}, ErrInvalidToken
	}
	if err != nil {
		return Token{}, fmt.Errorf("authenticate nuri token: %w", err)
	}
	return record, nil
}

func (s *PostgresTokenStore) List(ctx context.Context) ([]Token, error) {
	rows, err := s.db.Query(ctx, `
SELECT id, name, key_prefix, request_count, created_at, revoked_at
FROM router.nuri_api_keys
ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list nuri tokens: %w", err)
	}
	defer rows.Close()
	tokens := make([]Token, 0)
	for rows.Next() {
		token, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("scan nuri token: %w", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list nuri tokens: %w", err)
	}
	return tokens, nil
}

func (s *PostgresTokenStore) Revoke(ctx context.Context, id string) (Token, error) {
	token, err := scanToken(s.db.QueryRow(ctx, `
UPDATE router.nuri_api_keys
SET revoked_at = COALESCE(revoked_at, CURRENT_TIMESTAMP)
WHERE id = $1
RETURNING id, name, key_prefix, request_count, created_at, revoked_at`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Token{}, ErrTokenNotFound
	}
	if err != nil {
		return Token{}, fmt.Errorf("revoke nuri token: %w", err)
	}
	return token, nil
}

type tokenScanner interface {
	Scan(...any) error
}

func scanToken(scanner tokenScanner) (Token, error) {
	var token Token
	var revokedAt *time.Time
	if err := scanner.Scan(&token.ID, &token.Name, &token.KeyPrefix, &token.RequestCount, &token.CreatedAt, &revokedAt); err != nil {
		return Token{}, err
	}
	token.Active = revokedAt == nil
	token.CreatedAt = token.CreatedAt.UTC()
	if revokedAt != nil {
		value := revokedAt.UTC()
		token.RevokedAt = &value
	}
	return token, nil
}
