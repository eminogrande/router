package sse_test

import (
	"net/http"
	"testing"
	"time"

	"weave-os/router/internal/sse"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A keepalive writer only pings after a first write reaches it, so presence and
// a positive interval alone never prove the caller sees keepalives.
func TestKeepaliveWriter_ArmedOnlyAfterAnSSERecord(t *testing.T) {
	rec := newSyncRecorder()
	keepalive := sse.NewKeepaliveWriter(rec, []byte(pingFrame), testKeepalive)
	require.NotNil(t, keepalive)
	defer keepalive.Close()

	assert.False(t, keepalive.Armed(), "no write has reached the keepalive yet")

	_, err := keepalive.Write([]byte("data: {\"delta\":\"hi\"}\n\n"))
	require.NoError(t, err)
	assert.True(t, keepalive.Armed())

	keepalive.Close()
	assert.False(t, keepalive.Armed(), "a closed keepalive no longer pings")
}

func TestKeepaliveWriter_NotArmedForAJSONBody(t *testing.T) {
	rec := newSyncRecorder()
	keepalive := sse.NewKeepaliveWriter(rec, []byte(pingFrame), testKeepalive)
	require.NotNil(t, keepalive)
	defer keepalive.Close()

	_, err := keepalive.Write([]byte(`{"error":"nope"}`))
	require.NoError(t, err)
	assert.False(t, keepalive.Armed())
}

func TestKeepaliveWriter_NilIsNotArmed(t *testing.T) {
	var keepalive *sse.KeepaliveWriter
	assert.False(t, keepalive.Armed())
}

// A prime pings only while it is started, not stopped, unwritten and able to
// repeat; anything else leaves the caller silent.
func TestPrimeWriter_PingingState(t *testing.T) {
	t.Run("armed prime repeats", func(t *testing.T) {
		rec := newSyncRecorder()
		prime := sse.NewPrimeWriter(rec, []byte(pingFrame), time.Hour, testKeepalive)
		require.NotNil(t, prime)
		prime.Start()
		defer prime.Close()
		assert.True(t, prime.Pinging())
	})

	t.Run("write before the delay stops the prime", func(t *testing.T) {
		rec := newSyncRecorder()
		prime := sse.NewPrimeWriter(rec, []byte(pingFrame), time.Hour, testKeepalive)
		require.NotNil(t, prime)
		prime.Start()
		defer prime.Close()
		_, err := prime.Write([]byte("data: {\"delta\":\"hi\"}\n\n"))
		require.NoError(t, err)
		assert.False(t, prime.Pinging())
	})

	t.Run("prime without a repeat interval pings once", func(t *testing.T) {
		rec := newSyncRecorder()
		prime := sse.NewPrimeWriter(rec, []byte(pingFrame), time.Hour, 0)
		require.NotNil(t, prime)
		prime.Start()
		defer prime.Close()
		assert.False(t, prime.Pinging())
	})

	t.Run("closed prime stops pinging", func(t *testing.T) {
		rec := newSyncRecorder()
		prime := sse.NewPrimeWriter(rec, []byte(pingFrame), time.Hour, testKeepalive)
		require.NotNil(t, prime)
		prime.Start()
		prime.Close()
		assert.False(t, prime.Pinging())
	})

	t.Run("unstarted and nil primes", func(t *testing.T) {
		rec := newSyncRecorder()
		unstarted := sse.NewPrimeWriter(rec, []byte(pingFrame), time.Hour, testKeepalive)
		require.NotNil(t, unstarted)
		assert.False(t, unstarted.Pinging())

		var nilPrime *sse.PrimeWriter
		assert.False(t, nilPrime.Pinging())
	})
}

var _ http.ResponseWriter = newSyncRecorder()
