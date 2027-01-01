package anthropic

import (
	"testing"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A gateway comment or an Anthropic ping ahead of the error carries no content,
// so the stream still opens with an overload and must be classified as one.
// Ported from weave-os/router#3269 (upstream "fix(anthropic): retry an SSE
// overload that follows a leading keepalive").
func TestInspectSSEPrelude_ErrorAfterLeadingKeepalive(t *testing.T) {
	for name, chunks := range map[string][][]byte{
		"comment":          {[]byte(": keepalive\n\n" + preludeOverloadedFrame)},
		"ping":             {[]byte("event: ping\ndata: {\"type\":\"ping\"}\n\n" + preludeOverloadedFrame)},
		"separate reads":   {[]byte(": OPENROUTER PROCESSING\n\n"), []byte(": OPENROUTER PROCESSING\n\n"), []byte(preludeOverloadedFrame)},
		"error split late": {[]byte(": keepalive\n\nevent: er"), []byte(preludeOverloadedFrame[len("event: er"):])},
	} {
		t.Run(name, func(t *testing.T) {
			reader, err := inspectChunks(t, chunks)

			assert.Nil(t, reader)
			var upstreamErr *providers.UpstreamErrorResponse
			require.ErrorAs(t, err, &upstreamErr)
			assert.Equal(t, anthropicOverloadedStatus, upstreamErr.Status)
			assert.True(t, providers.IsRetryable(err))
		})
	}
}

// Keepalives ahead of real content carry no answer bytes, so every buffered
// byte must still be replayed to the caller.
func TestInspectSSEPrelude_KeepaliveThenContentReplaysEverything(t *testing.T) {
	stream := ": keepalive\n\nevent: ping\ndata: {\"type\":\"ping\"}\n\nevent: message_start\ndata: {\"type\":\"message_start\"}\n\n"

	reader, err := inspectChunks(t, [][]byte{[]byte(stream[:20]), []byte(stream[20:])})

	require.NoError(t, err)
	assert.Equal(t, stream, readAll(t, reader))
}
