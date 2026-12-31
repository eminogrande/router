package providers

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"weave-os/router/internal/jsonpath"
)

var nonEntitlementBlockedCodes = []string{
	"model_not_included",
	"model_access_denied",
	"api_key_not_found",
	"invalid_api_key",
}

func IsUpstreamEntitlementBlocked(err error) bool {
	var buffered *UpstreamErrorResponse
	if !errors.As(err, &buffered) || buffered.Status != http.StatusForbidden {
		return false
	}
	return entitlementBlockedBody(buffered.Body)
}

func entitlementBlockedBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	if matched, decided := entitlementBlockedEnvelope(body); decided {
		return matched
	}
	lower := strings.ToLower(string(body))
	for _, phrase := range entitlementBlockedPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func entitlementBlockedEnvelope(body []byte) (matched bool, decided bool) {
	root := jsonpath.ParseBytes(body)
	if !root.IsObject() {
		return false, false
	}
	for _, path := range []string{"error.code", "error.details.error_code", "error.type"} {
		code := strings.ToLower(strings.TrimSpace(root.Get(path).Str))
		if slices.Contains(nonEntitlementBlockedCodes, code) {
			return false, true
		}
		if slices.Contains(entitlementBlockedCodes, code) {
			return true, true
		}
	}
	if root.Get("error.payg_excluded").Bool() || root.Get("error.details.payg_excluded").Bool() {
		return true, true
	}
	return false, false
}
