package main

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"weave-os/router/internal/errorjournal"
	"weave-os/router/internal/observability/apm"
	"weave-os/router/internal/observability/otel"
)

const (
	telemetryFlushTimeout    = 1500 * time.Millisecond
	errorJournalFlushTimeout = 5 * time.Second
)

func drainServer(ctx context.Context, srv *http.Server, logger *slog.Logger, waitForBackgroundWork func(context.Context)) {
	if err := srv.Shutdown(ctx); err != nil {
		logger.Error("Graceful shutdown failed", "err", err)
	}
	waitForBackgroundWork(ctx)
}

func flushTelemetry(emitter *otel.Emitter, logger *slog.Logger) {
	emitterCtx, emitterCancel := context.WithTimeout(context.Background(), telemetryFlushTimeout)
	defer emitterCancel()
	if err := emitter.Shutdown(emitterCtx); err != nil {
		logger.Warn("OTel emitter shutdown incomplete", "err", err)
	}
	apmCtx, apmCancel := context.WithTimeout(context.Background(), telemetryFlushTimeout)
	defer apmCancel()
	apm.ShutdownWithContext(apmCtx)
}

func flushErrorJournal(writer *errorjournal.AsyncWriter, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), errorJournalFlushTimeout)
	defer cancel()
	if err := writer.Shutdown(ctx); err != nil {
		logger.Warn("Error journal shutdown incomplete", "err", err)
	}
}
