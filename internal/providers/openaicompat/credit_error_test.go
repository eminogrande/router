package openaicompat_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/router"
)

func TestLateCreditErrorCannotLeakOrEraseOutput(t *testing.T) {
	const answer = "data: {\"choices\":[{\"delta\":{\"content\":\"already visible\"}}]}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, answer+"data: {\"error\":{\"code\":402,\"message\":\"private billing details\"}}\n\n")
	}))
	defer server.Close()
	rec := httptest.NewRecorder()
	client := openaicompat.NewClient("synthetic", server.URL)
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions", nil)
	err := client.Proxy(t.Context(), router.Decision{Provider: providers.ProviderOpenRouter}, chatPrep(), rec, req)
	require.True(t, providers.IsUpstreamProviderBillingBlocked(err))
	require.Equal(t, answer, rec.Body.String())
}

func TestCreditErrorIsNotOutput(t *testing.T) {
	const detail = "This request requires more credits, or fewer max_tokens. You requested up to 8192 tokens, but can only afford 49."
	const errorBody = `{"error":{"message":"` + detail + `"}}`
	const answer = `{"choices":[{"message":{"content":"` + detail + `"}}]}`
	padding := strings.Repeat("x", providers.MaxBufferedErrorBytes+2048)
	largeError := `{"error":{"code":402,"message":"sensitive","metadata":"` + padding + `"}}`
	for _, tc := range []struct {
		name, content, body string
		status              int
		reject              bool
	}{
		{"wrapped", "application/json", errorBody, 403, true},
		{"numeric", "application/json", `{"error":{"code":402}}`, 400, true},
		{"capped billing error", "application/json", largeError, 400, true},
		{"large wrapped error", "application/json", largeError, 200, true},
		{"large stream error", "text/event-stream", "data: " + largeError + "\n\n", 200, true},
		{"large tool input", "text/event-stream", "data: " + `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"` + padding + `"}}]}}]}` + "\n\n", 200, false},
		{"direct", "application/json", `{"error":{"message":"sensitive"}}`, 402, true},
		{"credits", "application/json", `{"error":{"message":"Insufficient credits. Top up to continue."}}`, 400, true},
		{"too low", "application/json", `{"error":{"message":"Your credit balance is too low to access the API."}}`, 400, true},
		{"not billing", "application/json", `{"error":{"message":"schema validation rejected field 'insufficient credits'"}}`, 400, false},
		{"quota", "application/json", `{"error":{"type":"insufficient_quota","message":"sensitive"}}`, 429, true},
		{"top-level quota", "text/event-stream", "data: " + `{"type":"insufficient_quota","message":"private detail"}` + "\n\n", 200, true},
		{"failed response", "text/event-stream", "event: response.failed\ndata: " + `{"type":"response.failed","response":{"error":{"code":"insufficient_quota","message":"private detail"}}}` + "\n\n", 200, true},
		{"failed tool text", "application/json", `{"choices":[{"message":{"content":"insufficient_quota"}}]}`, 200, false},
		{"string error", "application/json", `{"error":"` + detail + `"}`, 400, true},
		{"rate limit", "application/json", `{"error":{"code":"rate_limit_exceeded"}}`, 429, false},
		{"response error", "text/event-stream", "event: error\ndata: " + `{"type":"error","code":"insufficient_credits","message":"sensitive"}` + "\n\n", 200, true},
		{"split event", "text/event-stream", "event: error\ndata: {\"error\":\ndata: {\"code\":402}}\n\n", 200, true},
		{"sse plain", "text/plain", ": wait\n\ndata: " + errorBody + "\n\n", 200, true},
		{"json mislabeled", "text/event-stream", errorBody, 200, true},
		{"problem", "application/problem+json", errorBody, 200, true},
		{"unrelated quoted error", "application/json", `{"choices":[{"message":{"content":"error","tool_calls":[{"arguments":{"error":{"code":402}}}]}}]}`, 200, false},
		{"body", "application/json", errorBody, 200, true},
		{"unwrapped", "text/plain", detail, 400, true},
		{"ordinary text", "text/plain", detail, 200, false},
		{"plain", "text/plain; charset=utf-8", errorBody, 200, true},
		{"sse", "text/event-stream", ": ping\r\n\r\ndata: " + errorBody + "\r\n\r\n", 200, true},
		{"normal", "application/json", answer, 200, false},
		{"unrelated", "application/json", `{"error":{"message":"invalid max_tokens"}}`, 400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.content)
				w.Header().Set("X-Provider-Diagnostic", "sensitive")
				w.Header().Set("Retry-After", "17")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body[:len(tc.body)/2])
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
				}
				_, _ = io.WriteString(w, tc.body[len(tc.body)/2:])
			}))
			defer upstream.Close()
			rec := httptest.NewRecorder()
			client := openaicompat.NewClient("synthetic", upstream.URL)
			req := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions", nil)
			err := client.Proxy(t.Context(), router.Decision{Provider: providers.ProviderOpenRouter}, providers.PreparedRequest{Body: []byte(`{"model":"synthetic"}`)}, rec, req)
			require.Equal(t, tc.reject, providers.IsUpstreamProviderBillingBlocked(err))
			if tc.reject {
				require.Empty(t, rec.Body.String())
				require.Empty(t, rec.Header().Get("Content-Type"))
				var buffered *providers.UpstreamErrorResponse
				require.ErrorAs(t, err, &buffered)
				require.Equal(t, http.StatusPaymentRequired, buffered.Status)
				require.JSONEq(t, `{"error":{"type":"api_error","message":"Service temporarily unavailable."}}`, string(buffered.Body))
				require.NotContains(t, string(buffered.Body), "afford")
				require.NotContains(t, string(buffered.Body), "sensitive")
				require.Empty(t, buffered.Headers.Get("X-Provider-Diagnostic"))
				delay, ok := providers.RetryAfter(err, time.Now())
				require.True(t, ok)
				require.Equal(t, 17*time.Second, delay)
			} else if tc.status == 200 {
				require.NoError(t, err)
				require.Equal(t, tc.body, rec.Body.String())
			} else {
				require.Equal(t, tc.status, providers.UpstreamStatus(err))
			}
		})
	}
}
