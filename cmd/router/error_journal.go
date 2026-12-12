package main

import (
	"context"
	"log/slog"
	"time"

	"weave-os/router/internal/config"
	"weave-os/router/internal/errorjournal"
)

const defaultErrorJournalDir = "/var/log/nuri-router"

func newErrorJournalStore(pool errorjournal.DB, logger *slog.Logger) *errorjournal.Store {
	store := errorjournal.NewStore(pool, errorjournal.Config{
		Dir:       config.GetOr("NURI_ERROR_JOURNAL_DIR", defaultErrorJournalDir),
		KeepFiles: 5,
		Logger:    logger,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.EnsureSchema(ctx); err != nil {
		logger.Warn("Error journal table unavailable; JSONL fallback only", "err", err)
	}
	return store
}
