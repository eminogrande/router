package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func stalledErrorModels(t *testing.T) (router.Decision, router.Decision) {
	t.Helper()
	var first router.Decision
	for _, m := range catalog.Models {
		bindings := catalog.RoutableBindings(m)
		if m.Source != catalog.SourceOpenSource || m.ForceModelOnly || len(bindings) != 1 || bindings[0].DirectFailover {
			continue
		}
		p := bindings[0].Provider
		if !providers.IsOpenAICompat(p) || providers.IsGateway(p) || p == first.Provider {
			continue
		}
		if first.Model == "" {
			first = router.Decision{Model: m.ID, Provider: p}
			continue
		}
		first.Metadata = &router.RoutingMetadata{
			CandidateModels:    []string{first.Model, m.ID},
			CandidateProviders: map[string]string{first.Model: first.Provider, m.ID: p},
		}
		return first, router.Decision{Model: m.ID, Provider: p}
	}
	t.Fatal("need two single-binding Chat models on different providers")
	return router.Decision{}, router.Decision{}
}

func TestChatStalledErrorBody(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cancelCaller bool
	}{
		{"fallback", false},
		{"caller canceled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary, backup := stalledErrorModels(t)
			var failed, served atomic.Int32
			primaryFlushed := make(chan struct{}, 1)
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				failed.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = http.NewResponseController(w).Flush()
				select {
				case primaryFlushed <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			}))
			defer first.Close()
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				served.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"answer","object":"chat.completion","model":"`+backup.Model+`","choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
			}))
			defer second.Close()

			// The canceled case holds the stalled error body open long enough
			// that only the caller's cancellation can end the drain.
			drain := 60 * time.Millisecond
			if tc.cancelCaller {
				drain = 5 * time.Second
			}
			svc := makeProxyService(primary, map[string]providers.Client{
				primary.Provider: openaicompat.NewClientWithStallTimeouts("synthetic", first.URL, drain, time.Second),
				backup.Provider:  openaicompat.NewClient("synthetic", second.URL),
			}).WithDeploymentKeyedProviders(map[string]struct{}{primary.Provider: {}, backup.Provider: {}})

			const callerBudget = 5 * time.Second
			rec := httptest.NewRecorder()
			body := []byte(`{"model":"auto","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
			started := time.Now()
			ctx, cancel := context.WithTimeout(authedCtx("11111111-1111-1111-1111-111111111111"), callerBudget)
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			if tc.cancelCaller {
				done := make(chan error, 1)
				go func() {
					done <- svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
				}()
				select {
				case <-primaryFlushed:
					cancel()
					err := <-done
					require.EqualValues(t, 1, failed.Load())
					require.ErrorIs(t, err, context.Canceled)
					require.Zero(t, served.Load())
					return
				case err := <-done:
					// The proxy must still be draining the stalled error body when
					// the primary flushes. An early return is a failure; report it
					// here instead of blocking on a second receive from done.
					t.Fatalf("proxy completed before the primary flushed its stalled error body: %v", err)
				}
			}
			err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			elapsed := time.Since(started)
			require.EqualValues(t, 1, failed.Load())
			require.EqualValues(t, 1, served.Load())
			require.NoError(t, ctx.Err(), "proxy must fail over while the caller is still waiting")
			require.Less(t, elapsed, callerBudget/2, "proxy must switch without waiting for the caller deadline")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, backup.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Contains(t, rec.Body.String(), "recovered")
		})
	}
}
