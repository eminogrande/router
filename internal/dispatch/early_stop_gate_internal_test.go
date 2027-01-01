package dispatch

import (
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const earlyStopMessageStart = "event: message_start\ndata: {\"type\":\"message_start\"}\n\n"

// The proxy reuses one gate across attempts (ResetAttempt on discard, and the
// protocol switch). A hold timer that fired while its own attempt was being
// discarded must not release the next attempt: Stop() cannot recall a callback
// that is already waiting on the mutex.
func TestEarlyStopGate_StaleTimeoutDoesNotReleaseNextAttempt(t *testing.T) {
	rec := httptest.NewRecorder()
	g := NewEarlyStopGate(rec, slog.Default())
	g.SetHoldMax(50 * time.Millisecond)
	g.Observe(true)
	t.Cleanup(g.ResetAttempt)

	// Attempt 1 is withheld and arms the hold timer.
	if _, err := g.Write([]byte(earlyStopMessageStart)); err != nil {
		t.Fatalf("attempt 1 write: %v", err)
	}

	// Hold the gate's mutex across the hold deadline so the timer fires and its
	// callback blocks, exactly as it would behind an in-flight attempt reset.
	g.mu.Lock()
	time.Sleep(4 * g.holdMax)
	fired := false
	if g.timer != nil {
		fired = !g.timer.Stop()
	}
	require.True(t, fired, "the attempt-1 hold timer must have fired before the reset")
	// Attempt 1 is discarded and attempt 2 holds its first frame while the
	// stale callback still waits for the mutex.
	g.resetAttemptLocked()
	g.held.Write([]byte(earlyStopMessageStart))
	g.mu.Unlock()

	require.Never(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return !g.holding || rec.Body.Len() > 0
	}, 200*time.Millisecond, 2*time.Millisecond, "a stale hold timeout released attempt 2")

	g.mu.Lock()
	defer g.mu.Unlock()
	assert.Empty(t, g.releaseCause, "no hold timeout belongs to attempt 2")
	assert.Equal(t, earlyStopMessageStart, g.held.String(), "attempt 2 stays withheld")
}

// Ignoring stale callbacks must not suppress the current attempt's own timeout.
func TestEarlyStopGate_TimeoutStillReleasesTheCurrentAttempt(t *testing.T) {
	rec := httptest.NewRecorder()
	g := NewEarlyStopGate(rec, slog.Default())
	g.SetHoldMax(5 * time.Millisecond)
	g.Observe(true)
	t.Cleanup(g.ResetAttempt)

	if _, err := g.Write([]byte(earlyStopMessageStart)); err != nil {
		t.Fatalf("attempt 1 write: %v", err)
	}
	g.ResetAttempt()
	if _, err := g.Write([]byte(earlyStopMessageStart)); err != nil {
		t.Fatalf("attempt 2 write: %v", err)
	}

	require.Eventually(t, func() bool { return !g.Withheld() }, time.Second, 5*time.Millisecond,
		"the current attempt's own hold timeout must still release it")
	assert.Equal(t, "hold_timeout", g.ReleaseReason())
	assert.Equal(t, earlyStopMessageStart, rec.Body.String(), "only attempt 2 reaches the client, once")
}
