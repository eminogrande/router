package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"

	"github.com/tidwall/gjson"
)

var errBlankChatCompletion = fmt.Errorf("blank chat reply: %w", providers.ErrUpstreamEmptyCompletion)

func RequireChatOutput(attempt UpstreamAttempt) UpstreamAttempt {
	return func(ctx context.Context, d router.Decision, u Upstream) error {
		u.requireChatOutput = !d.UserForcedModel()
		return attempt(ctx, d, u)
	}
}

func chatProviderError(frame gjson.Result) error {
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
	if code == "" {
		code = kind
	}
	status, _ := strconv.Atoi(code)
	switch code {
	case "server_error", "overloaded_error", "service_unavailable", "api_error":
		status = http.StatusServiceUnavailable
	case "rate_limit_exceeded", "rate_limit_error", "insufficient_quota":
		status = http.StatusTooManyRequests
	}
	if !providers.IsRetryableStatus(status) {
		return nil
	}
	return &providers.UpstreamErrorResponse{Status: status}
}

func chatCompletionFailure(body []byte) error {
	if !gjson.ValidBytes(body) {
		return errBlankChatCompletion
	}
	root := gjson.ParseBytes(body)
	if err := chatProviderError(root); err != nil {
		return err
	}
	if blankChatCompletion(root) {
		return errBlankChatCompletion
	}
	return nil
}

func blankChatCompletion(root gjson.Result) bool {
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
	message.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "role", "reasoning", "reasoning_content", "reasoning_details":
			return true
		}
		blank = value.Type == gjson.Null ||
			value.Type == gjson.String && strings.TrimSpace(value.Str) == "" ||
			value.IsArray() && value.Get("#").Int() == 0
		return blank
	})
	return blank
}
