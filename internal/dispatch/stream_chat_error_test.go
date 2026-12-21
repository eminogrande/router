package dispatch

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/require"
)

func TestChatStreamErrorBeforeOutput(t *testing.T) {
	const role = "data: " + `{"choices":[{"delta":{"role":"assistant"}}]}` + "\n\n"
	const done = "data: [DONE]\n\n"
	const unavailable = "data: " + `{"error":{"code":"server_error","message":"unavailable"}}`
	for _, tc := range []struct {
		name, prefix, event string
		status              int
	}{
		{"server error", "", unavailable + "\n\n" + done, http.StatusServiceUnavailable},
		{"rate limit", role, "data: " + `{"error":{"code":"rate_limit_exceeded"}}` + "\n\n", http.StatusTooManyRequests},
		{"rejected key", role, "data: " + `{"error":{"code":"invalid_api_key"}}` + "\n\n" + done, http.StatusUnauthorized},
		{"unterminated error", "", unavailable, http.StatusServiceUnavailable},
		{"invalid request", role, "data: " + `{"error":{"code":"invalid_request_error"}}` + "\n\n" + done, 0},
		{"policy", role, "data: " + `{"error":{"code":"content_policy_violation"}}` + "\n\n" + done, 0},
		{"visible", "data: " + `{"choices":[{"delta":{"content":"hi"}}]}` + "\n\n", unavailable + "\n\n" + done, 0},
		{"legacy function", "data: " + `{"choices":[{"delta":{"function_call":{"name":"lookup","arguments":"{}"}}}]}` + "\n\n", unavailable + "\n\n" + done, 0},
		{"batched output", "", "data: " + `{"choices":[{"delta":{"tool_calls":[{"function":{"name":"lookup"}}]}}]}` + "\n\n" + unavailable + "\n\n" + done, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			o := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
			o.recoverChatError = true
			o.WriteHeader(http.StatusOK)
			_, err := o.Write([]byte(tc.prefix + tc.event[:9]))
			require.NoError(t, err)
			_, err = o.Write([]byte(tc.event[9:]))
			if tc.status == 0 {
				require.NoError(t, err)
				require.NoError(t, o.Finalize())
				require.Equal(t, tc.prefix+tc.event, rec.Body.String())
				return
			}
			if tc.name == "unterminated error" {
				require.NoError(t, err)
				err = o.Finalize()
			}
			var status *providers.UpstreamErrorResponse
			require.ErrorAs(t, err, &status)
			require.Equal(t, tc.status, status.Status)
			if tc.status == http.StatusUnauthorized {
				require.True(t, providerKeyRejected(err))
			}
			require.ErrorIs(t, o.Finalize(), err)
			require.Empty(t, rec.Body.String())
		})
	}
}

func TestExplicitChatStreamKeepsProviderError(t *testing.T) {
	const frame = "data: " + `{"error":{"code":"server_error"}}` + "\n\ndata: [DONE]\n\n"
	rec := httptest.NewRecorder()
	o := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	_, err := o.Write([]byte(frame))
	require.NoError(t, err)
	require.NoError(t, o.Finalize())
	require.Equal(t, frame, rec.Body.String())
}

func TestChatBodyRateLimit(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"known", "rate_limit_exceeded"}, {"unknown", "internal_error"},
	} {
		for _, stream := range []bool{true, false} {
			name := tc.name + "/json"
			protocol := NativeNonStreamOpenAIChat
			body := `{"error":{"type":"rate_limit_error","code":"` + tc.code + `"}}`
			if stream {
				name = tc.name + "/stream"
				protocol = NativeStreamOpenAIChat
				body = "data: " + body + "\n\ndata: [DONE]\n\n"
			}
			t.Run(name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				obs := NewStreamTerminalObserver(rec, protocol)
				obs.recoverChatError = true
				obs.Header().Set("Retry-After", "17")
				obs.WriteHeader(http.StatusOK)
				_, err := obs.Write([]byte(body))
				if err == nil {
					err = obs.Finalize()
				}
				require.True(t, providers.IsUpstreamRateLimited(err))
				obs.Header().Del("Retry-After")
				delay, ok := providers.RetryAfter(err, time.Time{})
				require.True(t, ok)
				require.Equal(t, 17*time.Second, delay)
				require.Empty(t, rec.Body.String())
			})
		}
	}
}
