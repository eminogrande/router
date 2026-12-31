package providers_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/providers"
)

type entitlementBlockedCase struct {
	name   string
	err    error
	expect bool
}

func runEntitlementBlockedCases(t *testing.T, cases []entitlementBlockedCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expect, providers.IsUpstreamEntitlementBlocked(tc.err))
		})
	}
}

func TestIsUpstreamEntitlementBlocked(t *testing.T) {
	runEntitlementBlockedCases(t, []entitlementBlockedCase{
		{
			name:   "403 PACKAGE_NOT_ACTIVE",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`)},
			expect: true,
		},
		{
			name:   "wrapped 403 NO_ACTIVE_PACKAGE",
			err:    fmt.Errorf("attempt failed: %w", &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","message":"API access denied","details":{"allowed":false,"remaining":0,"error_code":"NO_ACTIVE_PACKAGE","payg_excluded":true}}}`)}),
			expect: true,
		},
		{
			name:   "403 INSUFFICIENT_WALLET_BALANCE",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"success":false,"error":{"code":"INSUFFICIENT_WALLET_BALANCE","message":"Wallet balance is too low to start a usage-metered request"}}`)},
			expect: true,
		},
		{
			name:   "403 active package phrase without code",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","message":"An active package is required."}}`)},
			expect: true,
		},
		{
			name:   "403 active subscription phrase without code",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","message":"An active subscription is required to use this endpoint."}}`)},
			expect: true,
		},
		{
			name:   "403 insufficient quota type",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"insufficient_quota","message":"Plan quota exhausted"}}`)},
			expect: true,
		},
		{
			name:   "403 payg_excluded without model code",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"message":"denied","details":{"payg_excluded":true}}}`)},
			expect: true,
		},
	})
}

func TestIsUpstreamEntitlementBlockedExclusions(t *testing.T) {
	runEntitlementBlockedCases(t, []entitlementBlockedCase{
		{
			name:   "nil error",
			err:    nil,
			expect: false,
		},
		{
			name:   "402 payment required excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired, Body: []byte(`{"error":{"code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`)},
			expect: false,
		},
		{
			name:   "401 unauthorized excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusUnauthorized, Body: []byte(`{"error":{"code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`)},
			expect: false,
		},
		{
			name:   "429 rate limit excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests, Body: []byte(`{"error":{"type":"insufficient_quota","message":"rate limit"}}`)},
			expect: false,
		},
		{
			name:   "503 unavailable excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable, Body: []byte(`{"error":{"message":"active package is required"}}`)},
			expect: false,
		},
		{
			name:   "403 MODEL_NOT_INCLUDED excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"type":"error","error":{"type":"permission_error","code":"MODEL_NOT_INCLUDED","message":"The model is not included in this package."}}`)},
			expect: false,
		},
		{
			name:   "403 MODEL_NOT_INCLUDED with payg_excluded excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"code":"MODEL_NOT_INCLUDED","details":{"payg_excluded":true},"message":"not included in your package"}}`)},
			expect: false,
		},
		{
			name:   "403 MODEL_ACCESS_DENIED excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"code":"MODEL_ACCESS_DENIED","message":"Model access denied"}}`)},
			expect: false,
		},
		{
			name:   "403 API_KEY_NOT_FOUND excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"success":false,"error":{"code":"API_KEY_NOT_FOUND","message":"API key not found"}}`)},
			expect: false,
		},
		{
			name:   "403 invalid_api_key excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","code":"invalid_api_key","message":"invalid api key"}}`)},
			expect: false,
		},
		{
			name:   "403 OAuth tenant restriction excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"type":"error","error":{"type":"permission_error","message":"This credential is only authorized for use with Claude Code"}}`)},
			expect: false,
		},
		{
			name:   "403 cyber/content policy excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"type":"error","error":{"type":"permission_error","message":"Usage blocked by safety policy."}}`)},
			expect: false,
		},
		{
			name:   "403 bare success false excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"success":false,"error":{"message":"Permission denied"}}`)},
			expect: false,
		},
		{
			name:   "403 empty body excluded",
			err:    &providers.UpstreamErrorResponse{Status: http.StatusForbidden},
			expect: false,
		},
	})
}
