package errorjournal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"weave-os/router/internal/sqlc"
)

const (
	DefaultMaxFileBytes int64         = 8 << 20
	DefaultKeepFiles                  = 5
	DefaultWriteTimeout time.Duration = 2 * time.Second
	journalFilePrefix                 = "errors"
)

var ErrNoStore = errors.New("error journal store is not configured")

type DB = sqlc.DBTX

type Config struct {
	Dir          string
	MaxFileBytes int64
	KeepFiles    int
	WriteTimeout time.Duration
	Logger       *slog.Logger
}

type Store struct {
	db  DB
	cfg Config
	mu  sync.Mutex
}

type noopWriter struct{}

func (noopWriter) Record(context.Context, Event) {}

func Noop() Writer { return noopWriter{} }

func NewStore(db DB, cfg Config) *Store {
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = DefaultMaxFileBytes
	}
	if cfg.KeepFiles <= 0 {
		cfg.KeepFiles = DefaultKeepFiles
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = DefaultWriteTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Store{db: db, cfg: cfg}
}

const schema = `
CREATE TABLE IF NOT EXISTS router.nuri_error_events (
    id BIGSERIAL PRIMARY KEY,
    occurred_at TIMESTAMPTZ NOT NULL,
    request_id TEXT NOT NULL,
    session_key TEXT NOT NULL,
    api_key_id TEXT NOT NULL,
    ingress TEXT NOT NULL,
    requested_model TEXT NOT NULL,
    routed_model TEXT NOT NULL,
    provider TEXT NOT NULL,
    error_class TEXT NOT NULL,
    failure_owner TEXT NOT NULL,
    upstream_status INTEGER NOT NULL,
    client_saw BOOLEAN NOT NULL,
    duration_ms BIGINT NOT NULL,
    message TEXT NOT NULL,
    signature TEXT NOT NULL,
    origin TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS nuri_error_events_signature_idx ON router.nuri_error_events (signature, occurred_at);
CREATE INDEX IF NOT EXISTS nuri_error_events_occurred_at_idx ON router.nuri_error_events (occurred_at)`

const insertEvent = `
INSERT INTO router.nuri_error_events (
    occurred_at, request_id, session_key, api_key_id, ingress, requested_model, routed_model, provider,
    error_class, failure_owner, upstream_status, client_saw, duration_ms, message, signature, origin
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`

func (s *Store) EnsureSchema(ctx context.Context) error {
	if s == nil || s.db == nil {
		return ErrNoStore
	}
	_, err := s.db.Exec(ctx, schema)
	return err
}

func (s *Store) Record(ctx context.Context, event Event) {
	if s == nil {
		return
	}
	event = Prepare(event)
	if s.db != nil {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.WriteTimeout)
		err := s.insert(writeCtx, event)
		cancel()
		if err == nil {
			return
		}
		s.cfg.Logger.Warn("Error journal Postgres write failed; falling back to JSONL", "err", err, "signature", event.Signature())
	}
	s.appendJSONL(event)
}

func Prepare(event Event) Event {
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	event.Timestamp = event.Timestamp.UTC()
	event.ErrorClass = RefineClass(normalizeToken(event.ErrorClass), event.Message)
	event.Message = Redact(event.Message)
	event.RequestID = truncateRunes(strings.TrimSpace(event.RequestID), 128)
	event.Ingress = normalizeToken(event.Ingress)
	event.RequestedModel = normalizeToken(event.RequestedModel)
	event.RoutedModel = normalizeToken(event.RoutedModel)
	event.Provider = normalizeToken(event.Provider)
	event.FailureOwner = normalizeToken(event.FailureOwner)
	event.SessionKey = HashID(event.SessionKey)
	event.APIKeyID = HashID(event.APIKeyID)
	return event
}

func (s *Store) insert(ctx context.Context, event Event) error {
	_, err := s.db.Exec(ctx, insertEvent,
		event.Timestamp, event.RequestID, event.SessionKey, event.APIKeyID, event.Ingress, event.RequestedModel, event.RoutedModel,
		event.Provider, event.ErrorClass, event.FailureOwner, event.UpstreamStatus, event.ClientSaw, event.DurationMs, event.Message,
		Signature(event), Origin(event),
	)
	return err
}

func (s *Store) appendJSONL(event Event) {
	if s.cfg.Dir == "" {
		return
	}
	line, err := json.Marshal(event)
	if err != nil {
		s.cfg.Logger.Warn("Error journal JSONL encode failed", "err", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.cfg.Dir, 0o750); err != nil {
		s.cfg.Logger.Warn("Error journal JSONL directory unavailable", "err", err)
		return
	}
	path := s.journalPath()
	if info, statErr := os.Stat(path); statErr == nil && info.Size() >= s.cfg.MaxFileBytes {
		s.rotate(path)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		s.cfg.Logger.Warn("Error journal JSONL open failed", "err", err)
		return
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		s.cfg.Logger.Warn("Error journal JSONL write failed", "err", err)
	}
	if err := file.Close(); err != nil {
		s.cfg.Logger.Warn("Error journal JSONL close failed", "err", err)
	}
}

func (s *Store) journalPath() string {
	return filepath.Join(s.cfg.Dir, journalFilePrefix+".jsonl")
}

func (s *Store) rotate(path string) {
	stamp := time.Now().UTC().Format("20060102T150405.000000")
	rotated := filepath.Join(s.cfg.Dir, fmt.Sprintf("%s-%s.jsonl", journalFilePrefix, stamp))
	if err := os.Rename(path, rotated); err != nil {
		s.cfg.Logger.Warn("Error journal JSONL rotate failed", "err", err)
		return
	}
	rotations, err := filepath.Glob(filepath.Join(s.cfg.Dir, journalFilePrefix+"-*.jsonl"))
	if err != nil {
		return
	}
	sort.Strings(rotations)
	for excess := len(rotations) - s.cfg.KeepFiles; excess > 0; excess-- {
		if err := os.Remove(rotations[0]); err == nil {
			rotations = rotations[1:]
		}
	}
}

func ReadJSONL(dir string) ([]Event, error) {
	if dir == "" {
		return nil, nil
	}
	paths, err := filepath.Glob(filepath.Join(dir, journalFilePrefix+"*.jsonl"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var events []Event
	for _, path := range paths {
		payload, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for len(payload) > 0 {
			index := indexByte(payload, '\n')
			var line []byte
			if index < 0 {
				line, payload = payload, nil
			} else {
				line, payload = payload[:index], payload[index+1:]
			}
			if len(line) == 0 {
				continue
			}
			var event Event
			if json.Unmarshal(line, &event) == nil {
				events = append(events, Prepare(event))
			}
		}
	}
	return events, nil
}

func indexByte(payload []byte, needle byte) int {
	for i, b := range payload {
		if b == needle {
			return i
		}
	}
	return -1
}
