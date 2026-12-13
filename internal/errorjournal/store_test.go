package errorjournal

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"weave-os/router/internal/sqlc"
)

type fakeDB struct {
	sqlc.DBTX
	mu       sync.Mutex
	queries  []string
	args     [][]any
	err      error
	execCall int
}

func (f *fakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execCall++
	f.queries = append(f.queries, query)
	f.args = append(f.args, args)
	if f.err != nil {
		return pgconn.CommandTag{}, f.err
	}
	return pgconn.CommandTag{}, nil
}

func TestStoreWritesEveryFailureToPostgres(t *testing.T) {
	db := &fakeDB{}
	store := NewStore(db, Config{Dir: t.TempDir()})

	store.Record(context.Background(), Event{
		Timestamp:      time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		RequestID:      "req-1",
		SessionKey:     "session-secret",
		APIKeyID:       "0f9c2f2e-6c1a-4f0e-9f1a-2b3c4d5e6f70",
		Ingress:        "openai",
		RequestedModel: "gpt-5.6",
		RoutedModel:    "minimax/minimax-m4",
		Provider:       "minimax",
		ErrorClass:     ClassUpstream5xx,
		UpstreamStatus: 502,
		ClientSaw:      true,
		DurationMs:     1234,
		Message:        "upstream call failed with sk-live-abcdef1234567890",
	})

	if db.execCall != 1 {
		t.Fatalf("expected one insert, got %d", db.execCall)
	}
	if !strings.Contains(db.queries[0], "router.nuri_error_events") {
		t.Fatalf("insert must target the journal table: %q", db.queries[0])
	}
	args := db.args[0]
	if len(args) != 16 {
		t.Fatalf("expected 16 insert arguments, got %d", len(args))
	}
	if args[1] != "req-1" || args[4] != "openai" || args[5] != "gpt-5.6" || args[6] != "minimax/minimax-m4" || args[7] != "minimax" {
		t.Fatalf("event facts were not persisted: %#v", args)
	}
	if args[10] != 502 || args[11] != true || args[12] != int64(1234) {
		t.Fatalf("status/client-saw/duration were not persisted: %#v", args)
	}
	if message, ok := args[13].(string); !ok || strings.Contains(message, "sk-live-abcdef1234567890") {
		t.Fatal("message must be redacted before storage")
	}
	if args[2] == "session-secret" || args[3] == "0f9c2f2e-6c1a-4f0e-9f1a-2b3c4d5e6f70" {
		t.Fatalf("session key and api key id must be hashed: %#v", args[2:4])
	}
	if sig, ok := args[14].(string); !ok || !strings.HasPrefix(sig, "err-") {
		t.Fatalf("signature argument = %v", args[14])
	}
	if args[15] != OriginExternal {
		t.Fatalf("origin argument = %v", args[15])
	}
}

func TestStoreFallsBackToJSONLWhenPostgresFails(t *testing.T) {
	dir := t.TempDir()
	db := &fakeDB{err: context.DeadlineExceeded}
	store := NewStore(db, Config{Dir: dir})

	store.Record(context.Background(), Event{RequestID: "req-2", ErrorClass: ClassTimeout, Provider: "openrouter", Message: "deadline exceeded"})

	path := filepath.Join(dir, "errors.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("fallback journal must be private, got %v", info.Mode().Perm())
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("jsonl fallback must exist: %v", err)
	}
	var event Event
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(payload))), &event); err != nil {
		t.Fatalf("jsonl line must decode: %v", err)
	}
	if event.RequestID != "req-2" || event.ErrorClass != ClassTimeout {
		t.Fatalf("jsonl fallback lost fields: %+v", event)
	}
}

func TestStoreRotatesJSONLAndKeepsConfiguredFiles(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(nil, Config{Dir: dir, MaxFileBytes: 1, KeepFiles: 2})

	for i := 0; i < 4; i++ {
		store.Record(context.Background(), Event{RequestID: "req", ErrorClass: ClassOther, Message: "boom"})
	}

	rotations, err := filepath.Glob(filepath.Join(dir, "errors-*.jsonl"))
	if err != nil {
		t.Fatalf("glob failed: %v", err)
	}
	if len(rotations) > 2 {
		t.Fatalf("rotation must keep at most 2 files, got %d", len(rotations))
	}
	if len(rotations) == 0 {
		t.Fatal("expected rotated files")
	}
}

func TestStoreRecordsWithoutDatabase(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(nil, Config{Dir: dir})
	store.Record(context.Background(), Event{RequestID: "req-3", ErrorClass: ClassOther, Message: "boom"})

	events, err := ReadJSONL(dir)
	if err != nil {
		t.Fatalf("read jsonl: %v", err)
	}
	if len(events) != 1 || events[0].RequestID != "req-3" {
		t.Fatalf("jsonl-only store must record events: %+v", events)
	}
}

func TestEnsureSchemaCreatesJournalTable(t *testing.T) {
	db := &fakeDB{}
	store := NewStore(db, Config{Dir: t.TempDir()})
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	if db.execCall != 1 || !strings.Contains(db.queries[0], "CREATE TABLE IF NOT EXISTS router.nuri_error_events") {
		t.Fatalf("startup schema must create the journal table: %q", db.queries)
	}
}

func TestPrepareNormalisesAndHashes(t *testing.T) {
	event := Prepare(Event{
		SessionKey: "raw-session",
		APIKeyID:   "raw-key",
		Ingress:    "OpenAI",
		Provider:   "OpenRouter",
		Message:    "  failed   for user@example.com  ",
	})
	if event.Ingress != "openai" || event.Provider != "openrouter" {
		t.Fatalf("ingress/provider must be normalised: %+v", event)
	}
	if event.SessionKey == "raw-session" || event.APIKeyID == "raw-key" {
		t.Fatalf("identifiers must be hashed: %+v", event)
	}
	if strings.Contains(event.Message, "user@example.com") {
		t.Fatalf("message must be redacted: %q", event.Message)
	}
	if event.Timestamp.IsZero() {
		t.Fatal("timestamp must be defaulted")
	}
}
