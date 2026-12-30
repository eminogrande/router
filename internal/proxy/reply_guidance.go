package proxy

import (
	"context"

	"weave-os/router/internal/ingress"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/translate"
)

func replyGuidance(ctx context.Context, formats ingress.Formats, env *translate.RequestEnvelope, requestedModel string, turnType turntype.TurnType) []string {
	if req, ok := translationRequirementsFromContext(ctx); ok && req.StructuredOutput {
		return nil
	}
	if !replyGuidanceTurn(turnType) || !autoHistory(requestedModel) || env.StructuredJSONOutput() {
		return nil
	}
	var fragments []string
	if formats.ReplyGuidanceActionFirstEnabled(ctx) {
		fragments = append(fragments, translate.ReplyGuidanceActionFirst)
	}
	if formats.ReplyGuidanceTerseEnabled(ctx) {
		fragments = append(fragments, translate.ReplyGuidanceTerse)
	}
	if formats.ReplyGuidanceMinimalChangesEnabled(ctx) {
		fragments = append(fragments, translate.ReplyGuidanceMinimalChanges)
	}
	return fragments
}

func replyGuidanceTurn(turnType turntype.TurnType) bool {
	return turnType == turntype.MainLoop || turnType == turntype.ToolResult || turnType == turntype.SubAgentDispatch
}
