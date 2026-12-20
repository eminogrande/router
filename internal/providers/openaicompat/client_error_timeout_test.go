package openaicompat_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/router"
)

func TestProxyStalledErrorDrainPreservesStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(bytes.Repeat([]byte("x"), providers.MaxBufferedErrorBytes+1))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	defer cancel()
	client := openaicompat.NewClientWithStallTimeouts("synthetic", upstream.URL, 60*time.Millisecond, time.Second)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	err := client.Proxy(ctx, router.Decision{}, chatPrep(), rec, req)
	require.NoError(t, ctx.Err())
	var failure *providers.UpstreamErrorResponse
	require.ErrorAs(t, err, &failure)
	require.Equal(t, http.StatusServiceUnavailable, failure.Status)
	require.True(t, failure.BodyCapped)
	require.Empty(t, rec.Body.String())
}
