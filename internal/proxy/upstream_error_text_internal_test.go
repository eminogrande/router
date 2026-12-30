package proxy

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/telemetry/capture"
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

func TestUpstreamErrorTypeUsesTheKnownProviderErrorTypeList(t *testing.T) {
	require.Empty(t, upstreamErrorType(nil))
	require.Empty(t, upstreamErrorType(errors.New("transport blew up")))

	known := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"bad","type":"invalid_request_error"}}`)}
	require.Equal(t, "invalid_request_error", upstreamErrorType(known))

	topLevel := &providers.UpstreamStatusError{Status: http.StatusBadRequest, Body: []byte(`{"type":"rate_limit_error"}`)}
	require.Equal(t, "rate_limit_error", upstreamErrorType(topLevel))

	for name, body := range map[string]string{
		"arbitrary-opaque": `{"type":"customer_identifier_a1b2c3d4"}`,
		"spaces":           `{"type":"invalid request"}`,
		"credential-like":  `{"type":"sk-live-abcdef1234567890"}`,
		"too-long":         `{"type":"` + strings.Repeat("a", 65) + `"}`,
		"json":             `{"type":"{\"a\":1}"}`,
		"not-a-string":     `{"type":42}`,
		"non-json-body":    `not json`,
	} {
		err := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(body)}
		require.Empty(t, upstreamErrorType(err), name)
	}
}

func TestUpstreamErrorLogValuesKeepFreeTextBehindCapture(t *testing.T) {
	err := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"messages[0].content is invalid","type":"invalid_request_error"}}`)}

	errType, body := upstreamErrorLogValues(capture.Off, err)
	require.Equal(t, "invalid_request_error", errType)
	require.Empty(t, body)

	errType, body = upstreamErrorLogValues(capture.Full, err)
	require.Equal(t, "invalid_request_error", errType)
	require.Equal(t, "messages[0].content is invalid", body)

	require.Equal(t, " type=invalid_request_error", journalUpstreamErrorSuffix(err))
	require.Empty(t, journalUpstreamErrorSuffix(errors.New("transport blew up")))
}
