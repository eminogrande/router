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

func TestUpstreamErrorTokensAreAllowlisted(t *testing.T) {
	require.Empty(t, upstreamErrorCode(nil))
	require.Empty(t, upstreamErrorType(errors.New("transport blew up")))

	typed := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"bad","type":"invalid_request_error","code":"context_length_exceeded"}}`)}
	require.Equal(t, "context_length_exceeded", upstreamErrorCode(typed))
	require.Equal(t, "invalid_request_error", upstreamErrorType(typed))

	topLevel := &providers.UpstreamStatusError{Status: http.StatusBadRequest, Body: []byte(`{"code":"rate_limit_exceeded"}`)}
	require.Equal(t, "rate_limit_exceeded", upstreamErrorCode(topLevel))
	require.Empty(t, upstreamErrorType(topLevel))

	for name, body := range map[string]string{
		"spaces":          `{"code":"invalid request"}`,
		"credential-like": `{"code":"sk-live-abcdef1234567890"}`,
		"too-long":        `{"code":"` + strings.Repeat("a", 65) + `"}`,
		"json":            `{"code":"{\"a\":1}"}`,
		"not-a-string":    `{"code":42}`,
		"non-json-body":   `not json`,
	} {
		err := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(body)}
		require.Empty(t, upstreamErrorCode(err), name)
	}
}

func TestUpstreamErrorLogValuesKeepFreeTextBehindCapture(t *testing.T) {
	err := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"messages[0].content is invalid","code":"invalid_request_error"}}`)}

	code, errType, body := upstreamErrorLogValues(capture.Off, err)
	require.Equal(t, "invalid_request_error", code)
	require.Empty(t, errType)
	require.Empty(t, body)

	code, errType, body = upstreamErrorLogValues(capture.Full, err)
	require.Equal(t, "invalid_request_error", code)
	require.Empty(t, errType)
	require.Equal(t, "messages[0].content is invalid", body)

	require.Equal(t, " code=invalid_request_error", journalUpstreamErrorSuffix(err))
	require.Empty(t, journalUpstreamErrorSuffix(errors.New("transport blew up")))
}
