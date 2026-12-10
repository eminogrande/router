package paymentedge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPayTo = "0xd353663587c3eFbeF566cbA5527D755D624E0205"

func paymentTestEngine(cfg Config, nextCalls *int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Middleware(cfg))
	handler := func(c *gin.Context) {
		*nextCalls++
		c.Status(http.StatusNoContent)
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/route", "/health"} {
		engine.Any(path, handler)
	}
	return engine
}

func servePaymentRequest(engine *gin.Engine, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, req)
	return response
}

func TestMiddlewareDisabledAndUnprotectedPathsPassThrough(t *testing.T) {
	for _, test := range []struct {
		name    string
		enabled bool
		path    string
	}{
		{name: "disabled", enabled: false, path: "/v1/messages"},
		{name: "unprotected", enabled: true, path: "/health"},
	} {
		t.Run(test.name, func(t *testing.T) {
			nextCalls := 0
			engine := paymentTestEngine(Config{Enabled: test.enabled}, &nextCalls)

			response := servePaymentRequest(engine, test.path, nil)

			assert.Equal(t, http.StatusNoContent, response.Code)
			assert.Equal(t, 1, nextCalls)
			assert.Empty(t, response.Header().Get(PaymentRequiredHeader))
		})
	}
}

func TestMiddlewareRouterBearerSkipsPaymentChallenge(t *testing.T) {
	for _, token := range []string{"rk_synthetic", "nuri_sk_synthetic"} {
		t.Run(token[:3], func(t *testing.T) {
			nextCalls := 0
			engine := paymentTestEngine(Config{Enabled: true}, &nextCalls)

			response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{
				"Authorization":   "Bearer " + token,
				PaymentRailHeader: "spoofed",
			})

			assert.Equal(t, http.StatusNoContent, response.Code)
			assert.Equal(t, 1, nextCalls)
			assert.Empty(t, response.Header().Get(PaymentRequiredHeader))
		})
	}
}

func TestMiddlewareVerifiedPaymentsPassThrough(t *testing.T) {
	for _, test := range []struct {
		name       string
		headers    map[string]string
		wantRail   string
		wantScheme string
	}{
		{name: "x402", headers: map[string]string{PaymentSignatureHeader: "signed-payload"}, wantRail: RailX402, wantScheme: "exact"},
		{name: "l402", headers: map[string]string{"Authorization": `L402 macaroon="synthetic", invoice="synthetic"`}, wantRail: RailL402, wantScheme: "L402"},
		{name: "mpp", headers: map[string]string{"Authorization": "Payment signed-payload"}, wantRail: RailL402, wantScheme: "Payment"},
	} {
		t.Run(test.name, func(t *testing.T) {
			nextCalls := 0
			var got Payment
			engine := paymentTestEngine(Config{
				Enabled: true,
				Verifier: VerifierFunc(func(_ context.Context, payment Payment) error {
					got = payment
					return nil
				}),
			}, &nextCalls)

			response := servePaymentRequest(engine, "/v1/route", test.headers)

			assert.Equal(t, http.StatusNoContent, response.Code)
			assert.Equal(t, 1, nextCalls)
			assert.Equal(t, test.wantRail, got.Rail)
			assert.Equal(t, test.wantScheme, got.Scheme)
			assert.Equal(t, http.MethodPost, got.Method)
			assert.Equal(t, "/v1/route", got.Path)
			assert.NotEmpty(t, got.Credential)
			assert.Equal(t, test.wantRail, response.Header().Get(PaymentRailHeader))
		})
	}
}

func TestMiddlewareReturnsExactX402Challenge(t *testing.T) {
	nextCalls := 0
	engine := paymentTestEngine(Config{
		Enabled: true, X402PayTo: testPayTo, L402Enabled: true,
		Verifier: VerifierFunc(func(context.Context, Payment) error { return errors.New("rejected") }),
	}, &nextCalls)

	response := servePaymentRequest(engine, "/v1/messages", map[string]string{PaymentSignatureHeader: "invalid"})

	require.Equal(t, http.StatusPaymentRequired, response.Code)
	assert.Zero(t, nextCalls)
	assert.Equal(t, `L402 realm="nuri-router"`, response.Header().Get("WWW-Authenticate"))
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	encoded := response.Header().Get(PaymentRequiredHeader)
	require.NotEmpty(t, encoded)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	var challenge struct {
		X402Version int `json:"x402Version"`
		Resource    struct {
			URL string `json:"url"`
		} `json:"resource"`
		Accepts []struct {
			Scheme  string            `json:"scheme"`
			Network string            `json:"network"`
			Amount  string            `json:"amount"`
			Asset   string            `json:"asset"`
			PayTo   string            `json:"payTo"`
			Extra   map[string]string `json:"extra"`
		} `json:"accepts"`
	}
	require.NoError(t, json.Unmarshal(decoded, &challenge))
	assert.Equal(t, 2, challenge.X402Version)
	assert.Equal(t, "/v1/messages", challenge.Resource.URL)
	require.Len(t, challenge.Accepts, 1)
	assert.Equal(t, "exact", challenge.Accepts[0].Scheme)
	assert.Equal(t, BaseNetwork, challenge.Accepts[0].Network)
	assert.Equal(t, DefaultX402Amount, challenge.Accepts[0].Amount)
	assert.Equal(t, BaseUSDCAsset, challenge.Accepts[0].Asset)
	assert.Equal(t, testPayTo, challenge.Accepts[0].PayTo)
	assert.Equal(t, map[string]string{"name": "USD Coin", "version": "2"}, challenge.Accepts[0].Extra)
	assert.NotContains(t, response.Body.String(), "invalid")
}

func TestMiddlewareRejectsMissingOrUnverifiableCredentials(t *testing.T) {
	for _, test := range []struct {
		name    string
		headers map[string]string
	}{
		{name: "missing"},
		{name: "empty router key", headers: map[string]string{"Authorization": "Bearer rk_"}},
		{name: "unknown bearer", headers: map[string]string{"Authorization": "Bearer sk-other"}},
		{name: "payment without verifier", headers: map[string]string{PaymentSignatureHeader: "signed-payload"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			nextCalls := 0
			engine := paymentTestEngine(Config{Enabled: true, X402PayTo: testPayTo}, &nextCalls)

			response := servePaymentRequest(engine, "/v1/route", test.headers)

			assert.Equal(t, http.StatusPaymentRequired, response.Code)
			assert.Zero(t, nextCalls)
			assert.NotEmpty(t, response.Header().Get(PaymentRequiredHeader))
			assert.Empty(t, response.Header().Get("WWW-Authenticate"))
		})
	}
}
