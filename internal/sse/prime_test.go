package sse_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"weave-os/router/internal/sse"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const primeTestFrame = "event: ping\ndata: {\"type\":\"ping\"}\n\n"

func waitForPrime(t *testing.T, what string, cond func() bool) {
	t.Helper()
	require.True(t, eventually(cond), what)
}

func eventually(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return cond()
}

func TestPrimeWriter_SilentHandlerGetsKeepaliveAndStaysUncommitted(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), 20*time.Millisecond, 20*time.Millisecond)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	waitForPrime(t, "prime frame", func() bool { return strings.Contains(rec.body(), "event: ping") })
	assert.True(t, prime.Primed())
	assert.Equal(t, http.StatusOK, rec.statusCode())
	assert.Equal(t, "text/event-stream", rec.header().Get("Content-Type"))
	assert.Positive(t, rec.flushCount())

	// Still silent: the keepalive repeats.
	waitForPrime(t, "repeat keepalive", func() bool { return strings.Count(rec.body(), "event: ping") >= 2 })
}

func TestPrimeWriter_HandlerWriteBeforeDelayKeepsItsOwnStatus(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), 200*time.Millisecond, 20*time.Millisecond)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	prime.Header().Set("Content-Type", "application/json")
	prime.WriteHeader(http.StatusTooManyRequests)
	_, err := prime.Write([]byte(`{"error":"slow down"}`))
	require.NoError(t, err)

	time.Sleep(250 * time.Millisecond)
	assert.False(t, prime.Primed(), "a turn that answered on its own must not be primed")
	assert.Equal(t, http.StatusTooManyRequests, rec.statusCode())
	assert.Equal(t, "application/json", rec.header().Get("Content-Type"))
	assert.NotContains(t, rec.body(), "event: ping")
	assert.Contains(t, rec.body(), "slow down")
}

func TestPrimeWriter_ContentAfterPrimeFlowsWithoutJSONEscaping(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), 10*time.Millisecond, time.Hour)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	waitForPrime(t, "prime frame", func() bool { return prime.Primed() })

	// The chain's JSON writer must see the committed SSE content type, otherwise
	// it would HTML-escape the payload.
	_, err := sse.WriteJSONChunk(prime, []byte(`{"type":"error","error":{"message":"a < b"}}`))
	require.NoError(t, err)
	assert.Contains(t, rec.body(), `a < b`)
	assert.NotContains(t, rec.body(), `a \u003c b`)
	assert.NotContains(t, rec.body(), `a &lt; b`)
}

func TestPrimeWriter_CloseStopsFurtherFrames(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), 10*time.Millisecond, 10*time.Millisecond)
	require.NotNil(t, prime)
	prime.Start()
	waitForPrime(t, "prime frame", func() bool { return strings.Contains(rec.body(), "event: ping") })
	prime.Close()
	before := strings.Count(rec.body(), "event: ping")
	time.Sleep(60 * time.Millisecond)
	assert.Equal(t, before, strings.Count(rec.body(), "event: ping"), "Close must stop the keepalive goroutine")
	prime.Close()
}

// A client that aborts on a ten-second idle gap must not be left waiting for
// the configured mid-stream keepalive interval, which defaults to fifteen.
func TestPrimeWriter_RepeatsFasterThanTheConfiguredInterval(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), 10*time.Millisecond, time.Minute)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && strings.Count(rec.body(), "event: ping") < 3 {
		time.Sleep(5 * time.Millisecond)
	}
	assert.GreaterOrEqual(t, strings.Count(rec.body(), "event: ping"), 3,
		"three frames must arrive well inside one configured interval")
}

func TestPrimeWriter_FlushBeforeAnyWriteCommitsNothing(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), time.Hour, time.Hour)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	prime.Flush()
	assert.Zero(t, rec.statusCode(), "an early flush must not commit a status the handler has not chosen")
	assert.Empty(t, rec.body())
	assert.False(t, prime.Primed())
}

// The keepalive commits the response, so it carries the headers the handler
// had set on the real writer before the prime was armed. Headers written
// through the prime afterwards cannot be sent, which is the price of answering
// a slow turn early; the in-stream routing marker still names a switched model.
func TestPrimeWriter_PrimedResponseCarriesOnlyHeadersSetBeforeArming(t *testing.T) {
	rec := newSyncRecorder()
	rec.Header().Set("X-Router-Model", "kimi-k3.1")
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), 10*time.Millisecond, time.Hour)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	prime.Header().Set("X-Router-Model", "switched-too-late")
	waitForPrime(t, "prime frame", func() bool { return prime.Primed() })

	assert.Equal(t, "kimi-k3.1", rec.header().Get("X-Router-Model"))
	assert.Equal(t, "text/event-stream", rec.header().Get("Content-Type"))
	assert.Equal(t, "nosniff", rec.header().Get("X-Content-Type-Options"))
	assert.Equal(t, "no", rec.header().Get("X-Accel-Buffering"))
}

func TestPrimeWriter_HeaderMutationDuringPrime(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), time.Millisecond, time.Millisecond)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	// One handler goroutine keeps touching headers while the prime goroutine
	// commits the response: the two must never write the same map.
	for j := 0; j < 2000; j++ {
		prime.Header().Set("X-Test", "v")
		_ = prime.Header().Get("Content-Type")
	}
	prime.WriteHeader(http.StatusOK)
	_, err := prime.Write([]byte("done"))
	require.NoError(t, err)
	assert.Contains(t, rec.body(), "done")
}

// The header copy happens on the first write only: the keepalive loop writes
// from its own goroutine while the handler may still touch its header map.
func TestPrimeWriter_HeadersAreSyncedOnTheFirstWriteOnly(t *testing.T) {
	rec := newSyncRecorder()
	prime := sse.NewPrimeWriter(rec, []byte(primeTestFrame), time.Hour, time.Hour)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()

	prime.Header().Set("Content-Type", "application/json")
	_, err := prime.Write([]byte(`{"first":true}`))
	require.NoError(t, err)
	assert.Equal(t, "application/json", rec.header().Get("Content-Type"))

	prime.Header().Set("X-Router-Model", "too-late")
	_, err = prime.Write([]byte(`,"second":true}`))
	require.NoError(t, err)
	assert.Equal(t, `{"first":true},"second":true}`, rec.body())
	assert.Empty(t, rec.header().Get("X-Router-Model"), "headers set after the first write are already sent and are not re-copied")
}
