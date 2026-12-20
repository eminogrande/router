package dispatch

import (
	"context"
	"fmt"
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

func blankChatCompletion(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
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
