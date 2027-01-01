package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/router"
)

// A buffered Codex turn that exceeds the context window must return the
// provider's 400 and must not fall through to a second, API-funded attempt.
// Ported from weave-os/router#3324 (upstream "fix(openai): preserve buffered
// Codex failures across stream boundaries").
func TestBufferedCodex_FallbackDependsOnFailureCode(t *testing.T) {
	const frame = "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded"}}}`
	// The old parallel failure detector discarded incomplete frames above 1 MiB.
	large := strings.Replace(frame, `"error":`, `"padding":"`+strings.Repeat("x", 1100000)+`","error":`, 1)
	for _, tc := range []struct {
		name, event string
		fallback    bool
	}{
		{"framed", frame + "\n\n", false},
		{"clean_eof", frame, false},
		{"single_lf", frame + "\n", false},
		{"single_crlf", frame + "\r\n", false},
		{"large_framed", large + "\n\n", false},
		{"server_error", "data: " + `{"type":"error","code":"server_error"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveSyntheticCodexQuota(w, r) {
					return
				}
				calls.Add(1)
				if r.URL.Path == "/v1/responses" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"resp_retry","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic fallback"}]}],"usage":{"input_tokens":11,"output_tokens":7}}`)
					return
				}
				if r.URL.Path != "/responses" {
					t.Errorf("unexpected fallback to %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.event)
			}))
			defer server.Close()
			client := openai.NewClient("synthetic", server.URL)
			client.SetCodexBaseURL(server.URL)
			decision := router.Decision{Provider: providers.ProviderOpenAI, Model: codexCoveredModel, Reason: "test"}
			clients := dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenAI: client})
			svc := withHMMPorts(NewService(staticRouter{decision: decision}, clients, nil, nil, false, decision.Provider, decision.Model, nil)).
				WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderOpenAI: {}})
			repo := &auxBillingRepo{}
			svc.billing = billing.NewService(repo)
			const body = `{"model":"auto","input":"fixture","stream":false}`
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(body))
			err := svc.ProxyOpenAIResponses(outOfRosterBillingCtx(codexSubscriptionTestCtx()), []byte(body), rec, req)
			if tc.fallback {
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, int32(2), calls.Load())
				require.Eventually(t, func() bool { return len(repo.snapshot()) > 0 }, 2*time.Second, 10*time.Millisecond)
				rows := repo.snapshot()
				require.Len(t, rows, 1)
				require.Negative(t, rows[0].DeltaUsdMicros)
				return
			}
			require.Error(t, err)
			require.Empty(t, repo.snapshot())
			require.Equal(t, int32(1), calls.Load())
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "context_length_exceeded")
		})
	}
}
