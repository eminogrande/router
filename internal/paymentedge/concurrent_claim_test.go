package paymentedge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Both requests miss the initial lookup. Pause the first at verification
// until its identical peer owns the claim, then release it during generation.
func TestExactSimultaneousFirstRequests(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	verifying, generating, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	client := fx.server.Client()
	transport := client.Transport
	var held atomic.Bool
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/verify" && held.CompareAndSwap(false, true) {
			close(verifying)
			select {
			case <-generating:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return transport.RoundTrip(r)
	})
	engine := fx.start(func(c *gin.Context) {
		close(generating)
		select {
		case <-finish:
			fx.generate(c)
		case <-ctx.Done():
			c.Status(http.StatusGatewayTimeout)
		}
	})
	proof := paidProof(t, 71)
	post := func() *httptest.ResponseRecorder {
		return paidPost(ctx, engine, "/v1/messages", proof, "concurrent", paidInput)
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- post() }()
	select {
	case <-verifying:
	case <-ctx.Done():
		t.Fatal("first verification never started")
	}
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- post() }()
	waiting := <-first
	close(finish)
	winner := <-second
	require.Equal(t, http.StatusOK, winner.Code)
	require.Equal(t, http.StatusConflict, waiting.Code)
	require.Contains(t, waiting.Body.String(), `"code":"payment_in_progress"`)
	require.Contains(t, waiting.Body.String(), `"retryable":true`)
	require.Equal(t, winner.Header().Get("X-Request-ID"), waiting.Header().Get("X-Request-ID"))
	require.Empty(t, waiting.Header().Get(PaymentResponseHeader))
	replay := post()
	require.Equal(t, winner.Body.String(), replay.Body.String())
	require.Equal(t, winner.Header().Get(PaymentResponseHeader), replay.Header().Get(PaymentResponseHeader))
	require.EqualValues(t, 1, fx.generations.Load())
	require.EqualValues(t, 1, fx.settles.Load())
}
