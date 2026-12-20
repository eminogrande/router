package proxy_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

func TestAutoInvalidChatBeforeOutput(t *testing.T) {
	const serverError = `{"error":{"code":"server_error","message":"overloaded"}}`
	const denial = `{"error":{"code":"content_policy_violation"}}`
	const badInput = `{"error":{"code":"invalid_request_error"}}`
	const answer = `{"choices":[{"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}]}`
	choices := newBackupScorer(t).choices
	a, b := choices[0], choices[1]
	a.Metadata = &router.RoutingMetadata{
		CandidateModels:    []string{a.Model, b.Model},
		CandidateProviders: map[string]string{a.Model: a.Provider, b.Model: b.Provider},
	}
	jsonReply := func(body string) *fakeProvider {
		return &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, body)
		}}
	}
	for _, tc := range []struct {
		name, body             string
		stream, visible, retry bool
	}{
		{"empty bytes", "", false, false, true},
		{"malformed", `{"choices":[`, false, false, true},
		{"html", "<html>offline</html>", false, false, true},
		{"server error", serverError, false, false, true},
		{"numeric overload", `{"error":{"code":503}}`, false, false, true},
		{"rate limit type", `{"error":{"type":"rate_limit_error"}}`, false, false, true},
		{"rejected provider key", `{"error":{"code":"invalid_api_key"}}`, false, false, true},
		{"stream rejected key", `{"error":{"code":"invalid_api_key"}}`, true, false, true},
		{"permission takes priority", `{"error":{"type":"permission_error","code":"server_error"}}`, false, false, false},
		{"policy beats type", `{"error":{"code":"content_policy_violation","type":"rate_limit_error"}}`, true, false, false},
		{"caller beats type", `{"error":{"code":"invalid_request_error","type":"api_error"}}`, false, false, false},
		{"unknown", `{"error":{"code":"unknown"}}`, false, false, false},
		{"stream server error", serverError, true, false, true},
		{"visible text", serverError, true, true, false},
		{"policy", denial, false, false, false},
		{"stream policy", denial, true, false, false},
		{"caller", badInput, false, false, false},
		{"stream caller", badInput, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := jsonReply(tc.body), jsonReply(answer)
			if tc.stream {
				frames := []string{"data: " + tc.body + "\n\n", "data: [DONE]\n\n"}
				if tc.visible {
					frames = append([]string{chatCutFrames[0]}, frames...)
				}
				first, second = scriptedStream(frames), scriptedStream([]string{openAIChatSSE(b.Model)})
			}
			svc := makeProxyService(a, map[string]providers.Client{a.Provider: first, b.Provider: second}).
				WithDeploymentKeyedProviders(map[string]struct{}{a.Provider: {}, b.Provider: {}})
			ctx := proxyContextWithExternalID(t, "synthetic")
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			rec := httptest.NewRecorder()
			body := fmt.Sprintf(`{"model":"auto","stream":%t,"messages":[{"role":"user","content":"hello"}]}`, tc.stream)
			err := svc.ProxyOpenAIChatCompletion(ctx, []byte(body), rec, req)
			if !tc.retry {
				require.Len(t, first.proxyBodies, 1)
				require.Empty(t, second.proxyBodies)
				if tc.visible {
					require.Equal(t, 1, strings.Count(rec.Body.String(), `"content":"partial"`))
				} else {
					require.Contains(t, rec.Body.String(), tc.body)
				}
				return
			}
			require.NoError(t, err)
			require.NotEmpty(t, first.proxyBodies)
			require.LessOrEqual(t, len(first.proxyBodies), 1+dispatch.MaxSameBindingRetries)
			require.Len(t, second.proxyBodies, 1)
			require.Equal(t, http.StatusOK, rec.Code)
			if !tc.stream {
				require.JSONEq(t, answer, rec.Body.String())
				return
			}
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"content":"hi"`))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
			require.NotContains(t, rec.Body.String(), "overloaded")
		})
	}
}
