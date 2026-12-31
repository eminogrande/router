package errorjournal

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"

	"weave-os/router/internal/sqlc"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type gatedDB struct {
	sqlc.DBTX
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	args    [][]any
}

func newGatedDB() *gatedDB {
	return &gatedDB{entered: make(chan struct{}, 16), release: make(chan struct{})}
}

func (f *gatedDB) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	f.entered <- struct{}{}
	<-f.release
	f.mu.Lock()
	f.args = append(f.args, args)
	f.mu.Unlock()
	return pgconn.CommandTag{}, nil
}

func (f *gatedDB) unblock() {
	f.once.Do(func() { close(f.release) })
}

func (f *gatedDB) writes() [][]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]any(nil), f.args...)
}

func TestMiddlewareRespondsBeforeJournalDatabaseRelease(t *testing.T) {
	db := newGatedDB()
	store := NewStore(db, Config{Dir: t.TempDir()})
	writer := NewAsyncWriter(store, AsyncConfig{})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := writer.Shutdown(ctx); err != nil {
			t.Errorf("journal shutdown: %v", err)
		}
	})
	t.Cleanup(db.unblock)
	engine := newTestEngine(writer, func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "no route available sk-live-abcdef1234567890"}})
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/chat/completions", nil)
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Error("handler must return the upstream failure status")
		}
	}()

	started := time.Now()
	select {
	case <-done:
		t.Logf("503 handler returned in %s while the journal database was blocked", time.Since(started))
	case <-time.After(2 * time.Second):
		t.Fatal("503 handler blocked on the error journal database")
	}

	select {
	case <-db.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the journaled event never reached the database")
	}
	if writes := db.writes(); len(writes) != 0 {
		t.Fatalf("database write must wait for the gate, got %d", len(writes))
	}
	db.unblock()

	deadline := time.Now().Add(5 * time.Second)
	for len(db.writes()) != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	writes := db.writes()
	if len(writes) != 1 {
		t.Fatalf("expected exactly one redacted event after release, got %d", len(writes))
	}
	message, ok := writes[0][13].(string)
	if !ok || !strings.Contains(message, "no route available") {
		t.Fatalf("journal message = %#v", writes[0][13])
	}
	if strings.Contains(message, "sk-live-abcdef1234567890") {
		t.Fatalf("journal message must be redacted: %q", message)
	}
}

func TestAsyncWriterDropsOverflowWithoutBlockingOrGrowing(t *testing.T) {
	db := newGatedDB()
	store := NewStore(db, Config{Dir: t.TempDir()})
	writer := NewAsyncWriter(store, AsyncConfig{QueueSize: 4, Logger: discardLogger()})
	t.Cleanup(db.unblock)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := writer.Shutdown(ctx); err != nil {
			t.Errorf("journal shutdown: %v", err)
		}
	})
	baseline := runtime.NumGoroutine()

	writer.Record(context.Background(), Event{RequestID: "first", ErrorClass: ClassUpstream5xx})
	select {
	case <-db.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never reached the blocked database")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 4; i++ {
			writer.Record(context.Background(), Event{RequestID: "queued", ErrorClass: ClassUpstream5xx})
		}
		for i := 0; i < 100; i++ {
			writer.Record(context.Background(), Event{RequestID: "overflow", ErrorClass: ClassUpstream5xx})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a full error journal queue blocked the caller")
	}

	if dropped := writer.Dropped(); dropped != 100 {
		t.Fatalf("overflow drops = %d, want 100", dropped)
	}
	if grew := runtime.NumGoroutine() - baseline; grew > 5 {
		t.Fatalf("error journal grew goroutines by %d; the worker count must stay fixed", grew)
	}

	db.unblock()
}

func TestAsyncWriterShutdownDrainsQueuedEvents(t *testing.T) {
	db := newGatedDB()
	store := NewStore(db, Config{Dir: t.TempDir()})
	writer := NewAsyncWriter(store, AsyncConfig{QueueSize: 8, Logger: discardLogger()})
	t.Cleanup(db.unblock)

	for i := 0; i < 3; i++ {
		writer.Record(context.Background(), Event{
			RequestID:  "req-" + string(rune('a'+i)),
			SessionKey: "session",
			APIKeyID:   "key",
			ErrorClass: ClassUpstream5xx,
			Message:    "failure sk-live-abcdef1234567890",
		})
	}
	select {
	case <-db.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not reach the blocked database")
	}
	if len(db.writes()) != 0 {
		t.Fatal("blocked database must not have persisted anything yet")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownDone <- writer.Shutdown(ctx)
	}()
	select {
	case err := <-shutdownDone:
		t.Fatalf("shutdown returned while events were still draining: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	db.unblock()
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("shutdown must drain cleanly: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not finish after the database was released")
	}

	writes := db.writes()
	if len(writes) != 3 {
		t.Fatalf("shutdown must drain every queued event, wrote %d", len(writes))
	}
	for _, args := range writes {
		if message, _ := args[13].(string); strings.Contains(message, "sk-live-abcdef1234567890") {
			t.Fatalf("drained event must stay redacted: %q", message)
		}
		if args[2] == "session" || args[3] == "key" {
			t.Fatalf("drained event must keep hashed identifiers: %#v", args[2:4])
		}
	}
	if err := writer.Shutdown(context.Background()); err != nil {
		t.Fatalf("repeated shutdown must be a no-op: %v", err)
	}

	writer.Record(context.Background(), Event{ErrorClass: ClassOther})
	if writer.Dropped() != 1 {
		t.Fatalf("records after shutdown must be counted as drops, got %d", writer.Dropped())
	}
}

func TestAsyncWriterShutdownRacesWithConcurrentRecords(t *testing.T) {
	db := &fakeDB{}
	writer := NewAsyncWriter(NewStore(db, Config{Dir: t.TempDir()}), AsyncConfig{QueueSize: 4, Logger: discardLogger()})

	var producers sync.WaitGroup
	for p := 0; p < 8; p++ {
		producers.Add(1)
		go func() {
			defer producers.Done()
			for i := 0; i < 200; i++ {
				writer.Record(context.Background(), Event{RequestID: "race", ErrorClass: ClassOther})
			}
		}()
	}
	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		shutdownDone <- writer.Shutdown(ctx)
	}()
	producers.Wait()
	if err := <-shutdownDone; err != nil {
		t.Fatalf("shutdown under concurrent records: %v", err)
	}
	db.mu.Lock()
	writes := db.execCall
	db.mu.Unlock()
	dropped := writer.Dropped()
	if total := writes + int(dropped); total != 8*200 {
		t.Fatalf("every record must be written or counted as dropped: wrote %d, dropped %d", writes, dropped)
	}
}

func TestAsyncWriterKeepsJSONLFallback(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(&fakeDB{err: errors.New("database unavailable")}, Config{Dir: dir, Logger: discardLogger()})
	writer := NewAsyncWriter(store, AsyncConfig{Logger: discardLogger()})
	writer.Record(context.Background(), Event{
		RequestID:  "req-fallback",
		SessionKey: "session",
		ErrorClass: ClassUpstream5xx,
		Message:    "upstream failed sk-live-abcdef1234567890",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := writer.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown must flush the fallback write: %v", err)
	}
	events, err := ReadJSONL(dir)
	if err != nil {
		t.Fatalf("read fallback journal: %v", err)
	}
	if len(events) != 1 || events[0].RequestID != "req-fallback" {
		t.Fatalf("fallback must hold the drained event: %+v", events)
	}
	if strings.Contains(events[0].Message, "sk-live-abcdef1234567890") {
		t.Fatalf("fallback event must be redacted: %q", events[0].Message)
	}
}
