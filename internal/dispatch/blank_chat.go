package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"

	"weave-os/router/internal/jsonpath"
)

var errBlankChatCompletion = fmt.Errorf("blank chat reply: %w", providers.ErrUpstreamEmptyCompletion)

func RequireChatOutput(attempt UpstreamAttempt) UpstreamAttempt {
	return func(ctx context.Context, d router.Decision, u Upstream) error {
		u.requireChatOutput = !d.UserForcedModel()
		return attempt(ctx, d, u)
	}
}

func chatProviderError(frame jsonpath.Result, headers http.Header) error {
	e := frame.Get("error")
	if !e.IsObject() || frame.Get("choices.0").Exists() {
		return nil
	}
	kind := e.Get("type").Str
	if kind == string(providers.ProviderErrorTypePermission) {
		return nil
	}
	code := e.Get("code").String()
	if code == "invalid_api_key" {
		return &providers.UpstreamErrorResponse{Status: http.StatusUnauthorized, Body: []byte(`{"error":{"code":"invalid_api_key"}}`)}
	}
	status := chatFailureStatus(code)
	if status == 0 {
		status = chatFailureStatus(kind)
	}
	if !providers.IsRetryableStatus(status) {
		return nil
	}
	failure := &providers.UpstreamErrorResponse{Status: status}
	if delay := headers.Get("Retry-After"); status == http.StatusTooManyRequests && delay != "" {
		failure.Headers = http.Header{"Retry-After": {delay}}
	}
	return failure
}

func chatFailureStatus(code string) int {
	switch code {
	case "server_error", "overloaded_error", "service_unavailable", "api_error":
		return http.StatusServiceUnavailable
	case "rate_limit_exceeded", "rate_limit_error", "insufficient_quota":
		return http.StatusTooManyRequests
	case "content_policy_violation", "content_filter", "permission_denied", "permission_error":
		return http.StatusForbidden
	case "invalid_request_error", "invalid_request", "authentication_error", "model_not_found", "not_found_error":
		return http.StatusBadRequest
	}
	status, _ := strconv.Atoi(code)
	return status
}

func chatCompletionFailure(body []byte, headers http.Header) error {
	if !jsonpath.ValidBytes(body) {
		return errBlankChatCompletion
	}
	root := jsonpath.ParseBytes(body)
	if err := chatProviderError(root, headers); err != nil {
		return err
	}
	if blankChatCompletion(root) {
		return errBlankChatCompletion
	}
	return nil
}

func blankChatCompletion(root jsonpath.Result) bool {
	choices := root.Get("choices")
	if root.Get("error").Exists() || !choices.IsArray() {
		return false
	}
	if count := choices.Get("#").Int(); count != 1 {
		return count == 0
	}
	choice := choices.Get("0")
	finish := choice.Get("finish_reason").Str
	message := choice.Get("message")
	if (finish != "stop" && finish != "length") || !message.IsObject() {
		return false
	}
	blank := true
	message.ForEach(func(key, value jsonpath.Result) bool {
		switch key.Str {
		case "role", "reasoning", "reasoning_content", "reasoning_details":
			return true
		}
		blank = value.Type == jsonpath.Null ||
			value.Type == jsonpath.String && strings.TrimSpace(value.Str) == "" ||
			value.IsArray() && value.Get("#").Int() == 0
		return blank
	})
	return blank
}
