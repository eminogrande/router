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

func upstreamDenial(e *providers.UpstreamErrorResponse) bool {
	text := strings.ReplaceAll(strings.ToLower(string(e.Body)), "_", " ")
	return strings.Contains(text, "policy") || strings.Contains(text, "content filter") || strings.Contains(text, "safety") ||
		strings.Contains(text, "access denied") || strings.Contains(text, "permission denied") || strings.Contains(text, "permission error") ||
		providers.IsUpstreamCyberPolicyRefusal(e)
}

func autoRouteFailure(err error) bool {
	var e *providers.UpstreamErrorResponse
	if !errors.As(err, &e) || (e.Status != http.StatusBadRequest && e.Status != http.StatusForbidden) ||
		e.BodyCapped || e.Rejection.Kind != "" || isNonRetryableRouterRejection(err) || upstreamDenial(e) {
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
	if e.Status == http.StatusForbidden || providers.IsRetryableStatus(chatFailureStatus(code)) || providers.IsRetryableStatus(chatFailureStatus(kind)) {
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
