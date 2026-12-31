package errorjournal

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
)

const defaultQueueSize = 256

type AsyncConfig struct {
	QueueSize int
	Logger    *slog.Logger
}

type queuedEvent struct {
	ctx   context.Context
	event Event
}

type AsyncWriter struct {
	inner   Writer
	queue   chan queuedEvent
	logger  *slog.Logger
	dropped atomic.Int64
	closeMu sync.RWMutex
	closed  bool
	done    chan struct{}
}

func NewAsyncWriter(inner Writer, cfg AsyncConfig) *AsyncWriter {
	if inner == nil {
		inner = Noop()
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueueSize
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	w := &AsyncWriter{
		inner:  inner,
		queue:  make(chan queuedEvent, cfg.QueueSize),
		logger: cfg.Logger,
		done:   make(chan struct{}),
	}
	go w.run()
	return w
}

func (w *AsyncWriter) Record(ctx context.Context, event Event) {
	if w == nil {
		return
	}
	w.closeMu.RLock()
	defer w.closeMu.RUnlock()
	if w.closed {
		w.drop("shutdown")
		return
	}
	select {
	case w.queue <- queuedEvent{ctx: context.WithoutCancel(ctx), event: event}:
	default:
		w.drop("queue_full")
	}
}

func (w *AsyncWriter) Dropped() int64 {
	if w == nil {
		return 0
	}
	return w.dropped.Load()
}

func (w *AsyncWriter) Shutdown(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.closeMu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
	w.closeMu.Unlock()
	select {
	case <-w.done:
		if dropped := w.dropped.Load(); dropped > 0 {
			w.logger.Warn("Error journal shut down with dropped events", "dropped_total", dropped)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *AsyncWriter) run() {
	defer close(w.done)
	for item := range w.queue {
		w.inner.Record(item.ctx, item.event)
	}
}

func (w *AsyncWriter) drop(reason string) {
	dropped := w.dropped.Add(1)
	if dropped == 1 {
		w.logger.Warn("Error journal queue is dropping events", "reason", reason, "dropped_total", dropped)
	}
}
