package proxy

import (
	"context"

	"weave-os/router/internal/flags"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/translate"
)

func replyGuidance(ctx context.Context, env *translate.RequestEnvelope, requestedModel string, turnType turntype.TurnType) []string {
	if !replyGuidanceTurn(turnType) || !autoHistory(requestedModel) || env.StructuredJSONOutput() {
		return nil
	}
	var fragments []string
	if flags.BoolOr(ctx, flags.KeyReplyGuidanceActionFirst, false) {
		fragments = append(fragments, translate.ReplyGuidanceActionFirst)
	}
	if flags.BoolOr(ctx, flags.KeyReplyGuidanceTerse, false) {
		fragments = append(fragments, translate.ReplyGuidanceTerse)
	}
	if flags.BoolOr(ctx, flags.KeyReplyGuidanceMinimalChanges, false) {
		fragments = append(fragments, translate.ReplyGuidanceMinimalChanges)
	}
	return fragments
}

func replyGuidanceTurn(turnType turntype.TurnType) bool {
	return turnType == turntype.MainLoop || turnType == turntype.ToolResult || turnType == turntype.SubAgentDispatch
}
