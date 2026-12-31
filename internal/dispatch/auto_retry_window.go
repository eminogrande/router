package dispatch

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"syscall"
	"time"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
)

const (
	DefaultAutoRetryBudget          = time.Minute
	DefaultKeepaliveAutoRetryBudget = 5 * time.Minute
	autoRetryBackoff                = time.Second
	autoRetryBackoffMax             = 10 * time.Second
)

var autoRetryBudgetNanos atomic.Int64

func init() { autoRetryBudgetNanos.Store(int64(DefaultKeepaliveAutoRetryBudget)) }

func AutoRetryBudget() time.Duration { return time.Duration(autoRetryBudgetNanos.Load()) }

func SilentAutoRetryBudget() time.Duration {
	return min(AutoRetryBudget(), DefaultAutoRetryBudget)
}

func SetAutoRetryBudget(d time.Duration) {
	if d <= 0 {
		d = DefaultKeepaliveAutoRetryBudget
	}
	autoRetryBudgetNanos.Store(int64(d))
}

type AutoRetryWindow struct {
	Enabled bool
	Now     func() time.Time
	Sleep   func(context.Context, time.Duration) error
	Budget  time.Duration
}

type autoRetryWait struct {
	now             func() time.Time
	sleep           func(context.Context, time.Duration) error
	budget          time.Duration
	deadline        time.Time
	delay           time.Duration
	transientSeen   bool
	roundRetryAfter time.Duration
}

func newAutoRetryWait(port AutoRetryWindow) *autoRetryWait {
	now, sleep := port.Now, port.Sleep
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = sleepWithContext
	}
	budget := port.Budget
	if budget <= 0 {
		budget = AutoRetryBudget()
	}
	return &autoRetryWait{now: now, sleep: sleep, budget: budget, delay: autoRetryBackoff}
}

func (w *autoRetryWait) beginRound() {
	if w == nil {
		return
	}
	w.transientSeen = false
	w.roundRetryAfter = 0
}

func (w *autoRetryWait) noteFailure(err error) {
	if w == nil || !transientAutoFailure(err) {
		return
	}
	w.transientSeen = true
	if delay, ok := providers.RetryAfter(err, w.now()); ok && delay > w.roundRetryAfter {
		w.roundRetryAfter = delay
	}
}

func (w *autoRetryWait) wait(ctx context.Context) bool {
	if w == nil || ctx.Err() != nil {
		return false
	}
	started := w.now()
	if w.deadline.IsZero() {
		w.deadline = started.Add(w.budget)
	}
	remaining := w.deadline.Sub(started)
	if remaining <= 0 {
		return false
	}
	delay := max(w.delay, w.roundRetryAfter)
	wait := min(delay, remaining)
	if err := w.sleep(ctx, wait); err != nil {
		return false
	}
	after := w.now()
	elapsed := after.Sub(started)
	if elapsed <= 0 || elapsed < wait/2 {
		w.deadline = after
		return false
	}
	w.delay = min(w.delay*2, autoRetryBackoffMax)
	if wait >= remaining {
		return ctx.Err() == nil
	}
	return after.Before(w.deadline) && ctx.Err() == nil
}

func (w *autoRetryWait) remaining() time.Duration {
	if w == nil {
		return 0
	}
	if w.deadline.IsZero() {
		return w.budget
	}
	return max(w.deadline.Sub(w.now()), 0)
}

func transientAutoFailure(err error) bool {
	if err == nil || isNonRetryableRouterRejection(err) || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		var opErr *net.OpError
		var urlErr *url.Error
		return errors.As(err, &opErr) || errors.As(err, &urlErr)
	}
	if recoverableSubscriptionPoolFailure(err) {
		return true
	}
	if status := upstreamStatus(err); status != 0 {
		return status == http.StatusTooManyRequests ||
			status >= http.StatusInternalServerError && status <= 599
	}
	return networkAutoFailure(err)
}

func recoverableSubscriptionPoolFailure(err error) bool {
	return errors.Is(err, credentials.ErrSubscriptionPoolThrottled)
}

func networkAutoFailure(err error) bool {
	if providers.IsResponseHeaderTimeout(err) || providers.IsHTTP2ConnectionLoss(err) ||
		errors.Is(err, providers.ErrUpstreamIdleTimeout) ||
		errors.Is(err, providers.ErrUpstreamOutputStall) ||
		errors.Is(err, providers.ErrUpstreamSlowThroughput) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}
