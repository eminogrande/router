package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func pingFallbackPair(t *testing.T) (model, first, second string) {
	t.Helper()
	for _, m := range catalog.Models {
		if m.ForceModelOnly || m.Source != catalog.SourceOpenSource {
			continue
		}
		var primary string
		for _, binding := range catalog.RoutableBindings(m) {
			p := binding.Provider
			if !providers.IsOpenAICompat(p) || providers.IsGateway(p) || p == primary {
				continue
			}
			if primary != "" {
				return m.ID, primary, p
			}
			primary = p
		}
	}
	t.Fatal("need two routable chat providers for one model")
	return "", "", ""
}

func TestChatPingOnlyStreamFallsBackBeforeByteTimeout(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				if _, err := io.WriteString(w, ": provider ping\n\n"); err != nil {
					return
				}
				if err := http.NewResponseController(w).Flush(); err != nil {
					return
				}
			}
		}
	}))
	defer first.Close()

	model, primary, backup := pingFallbackPair(t)
	const byteTimeout = time.Second
	second := scriptedStream(chatCompleteFrames)
	svc := makeProxyService(router.Decision{Model: model, Provider: primary}, map[string]providers.Client{
		primary: openaicompat.NewClientWithStallTimeouts("test", first.URL, byteTimeout, 100*time.Millisecond),
		backup:  second,
	}).WithDeploymentKeyedProviders(map[string]struct{}{primary: {}, backup: {}})

	ctx, cancel := context.WithTimeout(authedCtx(uuid.NewString()), byteTimeout)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Weave-Routing-Marker", "off")
	body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
	require.NoError(t, ctx.Err())
	require.Len(t, second.proxyBodies, 1)
	require.Contains(t, rec.Body.String(), `"content":"partial"`)
	require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
	require.NotContains(t, rec.Body.String(), ": provider ping")
	require.NotContains(t, rec.Body.String(), `"error"`)
}
