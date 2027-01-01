package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/refusal"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/server/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fundingDryRunPath = "/validate/funding/messages"

func runFundingDryRun(t *testing.T, creditsAllowed bool, funding credentials.CustomerFunding) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := billing.NewService(&stubBillingRepo{balance: -1})
	routeFunding := middleware.FundingForRoute(requestcontext.RoutePathMessages, funding)
	engine := gin.New()
	reached := false
	engine.GET(fundingDryRunPath, func(c *gin.Context) {
		c.Set("router_installation", &auth.Installation{ID: "00000000-0000-0000-0000-000000000001", ExternalID: "org_x", WeaveCreditInferenceEnabled: creditsAllowed})
		for _, handler := range []gin.HandlerFunc{middleware.WithBalanceCheck(svc, 0, routeFunding), middleware.RequireFundingWhenCreditsDenied(routeFunding)} {
			handler(c)
			if c.IsAborted() {
				return
			}
		}
		reached = true
		c.Status(http.StatusOK)
	})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, fundingDryRunPath, nil))
	return w, reached
}

func TestFundingDryRun_CreditsDeniedWithoutCustomerFundingIsRefused(t *testing.T) {
	w, reached := runFundingDryRun(t, false, func(context.Context, http.Header, string, bool) bool { return false })

	require.False(t, reached)
	assert.Equal(t, http.StatusPaymentRequired, w.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, refusal.WeaveCreditsDisabled.Contract().Code, body["error"])
	assert.Equal(t, refusal.ProvidersURL, body["providers_url"])
}

func TestFundingDryRun_CreditsDeniedWithCustomerFundingIsServable(t *testing.T) {
	_, reached := runFundingDryRun(t, false, func(context.Context, http.Header, string, bool) bool { return true })

	assert.True(t, reached)
}

func TestFundingDryRun_FundingIsJudgedForTheInferenceSurface(t *testing.T) {
	var seen []string
	w, reached := runFundingDryRun(t, true, func(_ context.Context, _ http.Header, routePath string, _ bool) bool {
		seen = append(seen, routePath)
		return routePath == requestcontext.RoutePathMessages
	})

	assert.True(t, reached, "a linked plan that covers /v1/messages must pass the depleted-balance gate; got %d", w.Code)
	require.NotEmpty(t, seen)
	for _, routePath := range seen {
		assert.Equal(t, requestcontext.RoutePathMessages, routePath)
	}
}

func TestFundingDryRun_OwedByokFeeDoesNotDisqualifyByok(t *testing.T) {
	byokUnlessFeeOwed := func(_ context.Context, _ http.Header, _ string, byokFeeOwed bool) bool {
		return !byokFeeOwed
	}
	w, reached := runFundingDryRun(t, false, byokUnlessFeeOwed)
	require.Equal(t, http.StatusOK, w.Code)
	require.True(t, reached)
}

// The chat dry run is truthful only if the funding predicate sees the chat
// route: subscription coverage and customer funding are decided per surface,
// so judging /v1/chat/completions against the messages path would report a
// servable key that the real chat route refuses.
func TestFundingDryRun_ChatSurfaceIsJudgedForTheChatRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := billing.NewService(&stubBillingRepo{balance: -1})
	var seen []string
	funding := func(_ context.Context, _ http.Header, routePath string, _ bool) bool {
		seen = append(seen, routePath)
		return routePath == requestcontext.RoutePathChatCompletions
	}
	routeFunding := middleware.FundingForRoute(requestcontext.RoutePathChatCompletions, funding)
	engine := gin.New()
	reached := false
	engine.GET("/validate/funding/chat", func(c *gin.Context) {
		c.Set("router_installation", &auth.Installation{ID: "00000000-0000-0000-0000-000000000001", ExternalID: "org_x", WeaveCreditInferenceEnabled: false})
		for _, handler := range []gin.HandlerFunc{middleware.WithBalanceCheck(svc, 0, routeFunding), middleware.RequireFundingWhenCreditsDenied(routeFunding)} {
			handler(c)
			if c.IsAborted() {
				return
			}
		}
		reached = true
		c.Status(http.StatusOK)
	})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/validate/funding/chat", nil))

	assert.True(t, reached, "customer funding for /v1/chat/completions must pass the depleted-balance gate; got %d", w.Code)
	require.NotEmpty(t, seen)
	for _, routePath := range seen {
		assert.Equal(t, requestcontext.RoutePathChatCompletions, routePath)
	}
}
