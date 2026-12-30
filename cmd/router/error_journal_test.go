package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"weave-os/router/internal/errorjournal"
)

func TestErrorJournalWiringDrainsToJSONL(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NURI_ERROR_JOURNAL_DIR", dir)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	writer := errorjournal.NewAsyncWriter(newErrorJournalStore(nil, logger), errorjournal.AsyncConfig{Logger: logger})
	writer.Record(context.Background(), errorjournal.Event{
		RequestID:  "req-wiring",
		ErrorClass: errorjournal.ClassOther,
		Message:    "failed with sk-live-abcdef1234567890",
	})

	flushErrorJournal(writer, logger)

	events, err := errorjournal.ReadJSONL(dir)
	if err != nil {
		t.Fatalf("read drained journal: %v", err)
	}
	if len(events) != 1 || events[0].RequestID != "req-wiring" {
		t.Fatalf("shutdown must drain the queued event to JSONL: %+v", events)
	}
	if strings.Contains(events[0].Message, "sk-live-abcdef1234567890") {
		t.Fatalf("drained event must be redacted: %q", events[0].Message)
	}
}
