package dispatch

import (
	"errors"
	"net/http"
	"strings"

	"weave-os/router/internal/jsonpath"

	"weave-os/router/internal/providers"
)

func denialReason(e *providers.UpstreamErrorResponse) string {
	text := strings.ReplaceAll(strings.ToLower(string(e.Body)), "_", " ")
	if strings.Contains(text, "policy") || strings.Contains(text, "content filter") || strings.Contains(text, "safety") || providers.IsUpstreamCyberPolicyRefusal(e) {
		return "policy"
	}
	if strings.Contains(text, "access denied") || strings.Contains(text, "permission denied") || strings.Contains(text, "permission error") {
		return "permission"
	}
	return ""
}

func ForbiddenReason(err error) string {
	var e *providers.UpstreamErrorResponse
	if !errors.As(err, &e) || e.Status != http.StatusForbidden || isNonRetryableRouterRejection(err) {
		return "router_rejection"
	}
	if e.BodyCapped || e.Rejection.Kind != "" {
		return "incomplete_or_rejected"
	}
	if providers.IsUpstreamProviderBillingBlocked(err) {
		return "billing"
	}
	detail := jsonpath.ParseBytes(e.Body)
	if child := detail.Get("error"); child.IsObject() {
		detail = child
	}
	if detail.Get("param").String() != "" {
		return "request_field"
	}
	reason := denialReason(e)
	if reason == "policy" {
		return reason
	}
	if jsonpath.ValidBytes(e.Body) {
		if strings.EqualFold(detail.Get("code").Str, "invalid_api_key") {
			return "provider_key"
		}
		if modelAccessFailure(detail) {
			return "model_access"
		}
	}
	if reason == "permission" {
		if gatewayDenial(e.Body) {
			return "gateway_forbidden"
		}
		return reason
	}
	return "upstream_forbidden"
}

func gatewayDenial(body []byte) bool {
	text := strings.ToLower(strings.TrimSpace(string(body)))
	return text == "permission denied" || text == "access denied" ||
		strings.HasPrefix(http.DetectContentType(body), "text/html") && !strings.Contains(text, "caller")
}

func modelAccessFailure(detail jsonpath.Result) bool {
	switch strings.ToLower(detail.Get("code").Str) {
	case "model_access_denied", "model_permission_denied":
		return true
	case "", "permission_error", "permission_denied":
		msg := strings.ToLower(detail.Get("message").Str)
		for _, subject := range []string{"api key", "account", "subscription"} {
			if strings.Contains(msg, subject+" does not have access to this model") || strings.Contains(msg, subject+" does not have access to model ") {
				return true
			}
		}
	}
	return false
}
