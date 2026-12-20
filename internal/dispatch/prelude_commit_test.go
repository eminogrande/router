package dispatch_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
)

func TestPreludeBuffer_CommitsEagerPreludeAndBuffersProviderOutput(t *testing.T) {
	rec := httptest.NewRecorder()
	buf := dispatch.NewPreludeBuffer(rec)

	buf.Header().Set("Content-Type", "text/event-stream")
	buf.WriteHeader(http.StatusOK)
	_, err := buf.Write([]byte("marker"))
	require.NoError(t, err)
	require.NoError(t, buf.CommitPrelude())
	assert.True(t, buf.PreludeSent())
	assert.False(t, buf.Committed())
	assert.Equal(t, "marker", rec.Body.String())

	buf.Seal()
	buf.Discard()
	assert.Equal(t, "marker", rec.Body.String())

	_, err = buf.Write([]byte("fallback-marker"))
	require.NoError(t, err)
	require.NoError(t, buf.CommitPrelude())
	assert.Equal(t, "markerfallback-marker", rec.Body.String())

	buf.Seal()
	_, err = buf.Write([]byte("provider-output"))
	require.NoError(t, err)
	assert.True(t, buf.Committed())
	assert.Equal(t, "markerfallback-markerprovider-output", rec.Body.String())
}

func TestPreludeBuffer_DiscardRestoresHeadersAndRunsHook(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Initial", "kept")
	buf := dispatch.NewPreludeBuffer(rec)
	discarded := 0
	buf.OnDiscard = func() { discarded++ }

	buf.Header().Set("X-Attempt", "primary")
	buf.Header().Del("X-Initial")
	buf.WriteHeader(http.StatusOK)
	_, err := buf.Write([]byte("prelude"))
	require.NoError(t, err)
	buf.Flush()

	buf.Discard()

	assert.Equal(t, 1, discarded)
	assert.Equal(t, "kept", rec.Header().Get("X-Initial"))
	assert.Empty(t, rec.Header().Get("X-Attempt"))
	assert.Empty(t, rec.Body.String())
	assert.False(t, rec.Flushed)
	assert.False(t, buf.Committed())
}

func TestPreludeBuffer_DiscardAfterCommitIsNoOp(t *testing.T) {
	rec := httptest.NewRecorder()
	buf := dispatch.NewPreludeBuffer(rec)
	discarded := 0
	buf.OnDiscard = func() { discarded++ }

	buf.Seal()
	buf.WriteHeader(http.StatusCreated)
	_, err := buf.Write([]byte("output"))
	require.NoError(t, err)

	buf.Discard()

	assert.Zero(t, discarded)
	assert.True(t, buf.Committed())
	assert.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "output", rec.Body.String())
	assert.True(t, rec.Flushed)
}

func TestPreludeBuffer_PrimedKeepsFailoverAndWritesThrough(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Initial", "kept")
	buf := dispatch.NewPreludeBuffer(rec)
	primed := true
	buf.Primed = func() bool { return primed }

	// A primed response already has its status on the wire.
	assert.True(t, buf.PreludeSent())
	assert.False(t, buf.Committed(), "priming must not block failover")

	buf.Header().Set("Content-Type", "text/event-stream")
	buf.WriteHeader(http.StatusOK)
	_, err := buf.Write([]byte("data: {}"))
	require.NoError(t, err)
	assert.Equal(t, 200, rec.Code, "no second status after priming")
	assert.Equal(t, "data: {}", rec.Body.String())
	assert.True(t, buf.Committed())

	// A later attempt can no longer rewrite headers, but the client keeps it.
	primed = true
	buf.Discard()
	assert.Equal(t, "kept", rec.Header().Get("X-Initial"))
	assert.True(t, buf.Committed())
}

func TestPreludeBuffer_PrimedWritesBufferedPreludeButNotStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	buf := dispatch.NewPreludeBuffer(rec)
	primed := false
	buf.Primed = func() bool { return primed }

	// A notice buffered before the keepalive commits still reaches the client.
	buf.Header().Set("X-Initial", "kept")
	buf.WriteHeader(http.StatusOK)
	_, err := buf.Write([]byte("notice"))
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String(), "prelude stays buffered until commit")

	primed = true
	buf.Seal()
	buf.Discard()
	assert.Empty(t, rec.Body.String(), "a discarded attempt's prelude never reaches the client")

	primed = true
	_, err = buf.Write([]byte("provider-output"))
	require.NoError(t, err)
	assert.Equal(t, 200, rec.Code, "no second status after priming")
	assert.Contains(t, rec.Body.String(), "provider-output")
	assert.NotContains(t, rec.Body.String(), "notice", "Discard drops a prelude the client cannot use")
}

func TestPreludeBuffer_PrimedDiscardKeepsHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Initial", "kept")
	buf := dispatch.NewPreludeBuffer(rec)
	primed := true
	buf.Primed = func() bool { return primed }

	buf.Header().Set("X-Attempt", "primary")
	buf.Header().Del("X-Initial")
	buf.Discard()

	assert.False(t, buf.Committed())
	assert.True(t, buf.PreludeSent())
	assert.Equal(t, "primary", rec.Header().Get("X-Attempt"), "headers already sent stay as they are")
	assert.Empty(t, rec.Header().Get("X-Initial"))

	_, err := buf.Write([]byte("sibling"))
	require.NoError(t, err)
	assert.Equal(t, "sibling", rec.Body.String())
	assert.True(t, buf.Committed())
}

func TestPreludeBuffer_PrimedRetryHoldsNoticesUntilProviderOutput(t *testing.T) {
	rec := httptest.NewRecorder()
	buf := dispatch.NewPreludeBuffer(rec)
	buf.Primed = func() bool { return true }
	buf.HoldUntilSeal = true

	buf.Seal()
	buf.Discard()
	_, err := buf.Write([]byte("failed-start"))
	require.NoError(t, err)
	buf.Seal()
	require.True(t, buf.PreludeSent())
	require.False(t, buf.NoticesSent())
	require.False(t, buf.Committed())
	require.Empty(t, rec.Body.String())

	buf.Discard()
	_, err = buf.Write([]byte("winner-start"))
	require.NoError(t, err)
	buf.Seal()
	_, err = buf.Write([]byte("answer"))
	require.NoError(t, err)
	require.True(t, buf.NoticesSent())
	require.True(t, buf.Committed())
	require.Equal(t, "winner-startanswer", rec.Body.String())
}
