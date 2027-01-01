package dispatch

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	staleAttemptOneBytes = "event: message_start\ndata: {\"type\":\"message_start\"}\n\n"
	staleAttemptTwoBytes = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
)

// The proxy reuses one gate across attempts. A hold timer that fired at the end
// of attempt 1 can still be waiting on the gate lock when the gate is already
// reset into attempt 2. That stale callback belongs to attempt 1 and must not
// release attempt 2's withheld turn.
func TestEarlyStopGate_StaleHoldTimeoutDoesNotReleaseTheNextAttempt(t *testing.T) {
	rec := httptest.NewRecorder()
	g := NewEarlyStopGate(rec, slog.Default())
	g.SetHoldMax(time.Millisecond)
	g.Observe(true)
	_, err := g.Write([]byte(staleAttemptOneBytes))
	require.NoError(t, err)

	resetWhileStaleHoldTimeoutWaits(t, g)

	assert.True(t, g.Withheld(), "attempt 2 must still be withheld after the stale callback ran")
	assert.Empty(t, g.ReleaseReason(), "no hold timeout happened for attempt 2")
	assert.Empty(t, rec.Body.String(), "the stale callback must not write to the client")

	// Attempt 2's own timer must not fire while the assertions below read the recorder.
	g.SetHoldMax(time.Hour)
	_, err = g.Write([]byte(staleAttemptTwoBytes))
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String(), "attempt 2 bytes must stay withheld from the client")
	_, body := g.TakeWithheld()
	assert.Equal(t, staleAttemptTwoBytes, string(body))
}

// resetWhileStaleHoldTimeoutWaits holds the gate lock until attempt 1's hold
// timer has fired and its callback is blocked on that lock, resets the gate into
// attempt 2 under the lock, then waits for the stale callback to finish.
func resetWhileStaleHoldTimeoutWaits(t *testing.T, g *EarlyStopGate) {
	g.mu.Lock()
	defer g.mu.Unlock()
	require.Eventually(t, holdTimeoutCallbackRunning, time.Second, time.Millisecond,
		"attempt 1's hold timer must fire while the gate lock is held")
	g.resetAttemptLocked()

	g.mu.Unlock()
	require.Eventually(t, func() bool { return !holdTimeoutCallbackRunning() }, time.Second, time.Millisecond,
		"the stale hold-timeout callback must run to completion")
	g.mu.Lock()
}

func holdTimeoutCallbackRunning() bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return bytes.Contains(buf[:n], []byte("EarlyStopGate).releaseOnTimeout"))
}
