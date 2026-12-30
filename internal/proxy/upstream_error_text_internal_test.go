package proxy

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
)

func TestRedactedUpstreamErrorTextExtractsBothErrorKinds(t *testing.T) {
	require.Empty(t, redactedUpstreamErrorText(nil))
	require.Empty(t, redactedUpstreamErrorText(errors.New("transport blew up")))

	buffered := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"messages[0].content is invalid"}}`)}
	require.Equal(t, "messages[0].content is invalid", redactedUpstreamErrorText(buffered))

	flushed := &providers.UpstreamStatusError{Status: http.StatusBadRequest, Body: []byte(`{"message":"unknown field max_tokens"}`)}
	require.Equal(t, "unknown field max_tokens", redactedUpstreamErrorText(flushed))
}

func TestRedactedUpstreamErrorTextRedactsSecretsAndCapsLength(t *testing.T) {
	secret := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"rejected key sk-live-abcdef1234567890 by Bearer abcdefghijklmnop for user@example.com at https://provider.example.com/docs?api_key=supersecret"}}`)}
	text := redactedUpstreamErrorText(secret)
	require.NotContains(t, text, "sk-live-abcdef1234567890")
	require.NotContains(t, text, "abcdefghijklmnop")
	require.NotContains(t, text, "user@example.com")
	require.NotContains(t, text, "supersecret")
	require.Contains(t, text, "rejected key")

	long := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"` + strings.Repeat("detail ", 400) + `"}}`)}
	capped := redactedUpstreamErrorText(long)
	require.NotEmpty(t, capped)
	require.LessOrEqual(t, len(capped), maxRedactedUpstreamErrorTextBytes)
}
