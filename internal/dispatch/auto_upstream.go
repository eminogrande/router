package dispatch

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

func (c *RescueChain) automaticRoute(ctx context.Context) bool {
	req, turn := c.Request, c.RouteRes
	if req == nil || c.rescueBlocked || c.ExplicitRequestedModel || turn.HardPinned || turn.AuthoritativePerTurn ||
		turn.UsageBypass || turn.CallerModelPassthrough || c.Decision.UserForcedModel() || req.ForceModel != "" ||
		req.ForceCluster != "" || len(req.GatewayProviders) != 0 || requestcontext.ChatSponsor(ctx) != nil {
		return false
	}
	_, pinned := router.HonouredPolicyPin(ctx)
	model := router.CanonicalRoutingModel(req.RequestedModel)
	key := requestcontext.CredentialsFromContext(ctx)
	return !pinned && (key == nil || key.Source == requestcontext.SourceBYOK && !key.OAuth && key.CredentialError == nil) &&
		(req.RequestedModel == router.ModelAutomaticAlias || model == router.ModelAutomatic || router.UsesAssignedProfile(model))
}

func (in *FailoverInputs) switchRoute(err error) bool {
	return in.auto.keyFailure(err) || in.automatic && autoRouteFailure(err)
}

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

func upstreamDenial(e *providers.UpstreamErrorResponse) bool {
	return denialReason(e) != ""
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
	detail := gjson.ParseBytes(e.Body)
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
	if gjson.ValidBytes(e.Body) {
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

func modelAccessFailure(detail gjson.Result) bool {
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

func autoRouteFailure(err error) bool {
	var e *providers.UpstreamErrorResponse
	if !errors.As(err, &e) {
		return false
	}
	if e.Status == http.StatusForbidden {
		reason := ForbiddenReason(err)
		return reason == "upstream_forbidden" || reason == "gateway_forbidden" || reason == "model_access" || reason == "provider_key"
	}
	if e.Status != http.StatusBadRequest || e.BodyCapped || e.Rejection.Kind != "" || isNonRetryableRouterRejection(err) || upstreamDenial(e) {
		return false
	}
	body := gjson.ParseBytes(e.Body)
	if child := body.Get("error"); child.IsObject() {
		body = child
	}
	code, kind := body.Get("code").Str, body.Get("type").Str
	if body.Get("param").String() != "" {
		return false
	}
	if providers.IsRetryableStatus(chatFailureStatus(code)) || providers.IsRetryableStatus(chatFailureStatus(kind)) {
		return true
	}
	message := strings.ToLower(body.Get("message").Str)
	if body.Get("error").Type == gjson.String {
		message = strings.ToLower(body.Get("error").Str)
	} else if !body.IsObject() {
		message = strings.ToLower(string(e.Body))
	}
	return code == "upstream_error" || kind == "upstream_error" || strings.Contains(message, "upstream request failed") ||
		strings.Contains(message, "upstream failure") || strings.Contains(message, "upstream unavailable") || strings.Contains(message, "upstream timeout")
}
