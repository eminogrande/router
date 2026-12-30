package conversation

import (
	"context"
	"time"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/handover"
	"weave-os/router/internal/translate"
)

type ModelSwitchSummary struct {
	Summarizer handover.Summarizer
	Access     SummarizerAccess
	Now        func() time.Time
}

func (m ModelSwitchSummary) Run(ctx context.Context, env *translate.RequestEnvelope, scope router.Request, pinModel, freshModel string) (handover.Outcome, bool) {
	outcome, summary := m.Summarize(ctx, env, scope, pinModel, freshModel)
	if summary == "" {
		return outcome, false
	}
	handover.RewriteEnvelope(env, summary)
	return outcome, true
}

func (m ModelSwitchSummary) Summarize(ctx context.Context, env *translate.RequestEnvelope, scope router.Request, pinModel, freshModel string) (handover.Outcome, string) {
	summaryCtx, out, ok := m.summaryContext(ctx, scope, pinModel, freshModel)
	if !ok {
		return out, ""
	}
	start := m.Now()
	summary, summaryUsage, sumErr := m.Summarizer.Summarize(summaryCtx, env, scope, m.Access)
	out.LatencyMS = m.Now().Sub(start).Milliseconds()
	switch {
	case sumErr != nil:
		out.FallbackToFullHistory = true
		observability.FromContext(ctx).Warn("Handover summarizer failed; preserved full history instead", "err", sumErr, "pin_model", pinModel, "fresh_model", freshModel)
	case summary == "":
		out.FallbackToFullHistory = true
		observability.FromContext(ctx).Warn("Handover summarizer returned empty summary; preserved full history instead", "pin_model", pinModel, "fresh_model", freshModel)
	default:
		out.SummaryTokens = EstimateSummaryTokens(summary)
		out.RecordSummaryUsage(summaryUsage)
		return out, summary
	}
	return out, ""
}

func (m ModelSwitchSummary) Reduce(ctx context.Context, env *translate.RequestEnvelope, scope router.Request, pinModel, freshModel string) (handover.Outcome, *translate.RequestEnvelope) {
	summaryCtx, out, ok := m.summaryContext(ctx, scope, pinModel, freshModel)
	if !ok {
		return out, nil
	}
	start := m.Now()
	reduction, err := (handover.Reducer{Summarizer: m.Summarizer, Access: m.Access}).Reduce(summaryCtx, env, scope)
	out.LatencyMS = m.Now().Sub(start).Milliseconds()
	for _, usage := range reduction.Usages {
		out.RecordSummaryUsage(usage)
		out.SummaryTokens += usage.OutputTokens
	}
	if err != nil {
		out.FallbackToFullHistory = true
		observability.FromContext(ctx).Warn("Handover reduction failed; preserved full history instead", "err", err, "pin_model", pinModel, "fresh_model", freshModel)
		return out, nil
	}
	return out, reduction.Envelope
}

func (m ModelSwitchSummary) summaryContext(ctx context.Context, scope router.Request, pinModel, freshModel string) (context.Context, handover.Outcome, bool) {
	if scope.DecisionOnly {
		return ctx, handover.Outcome{}, false
	}
	log := observability.FromContext(ctx)
	out := handover.Outcome{Invoked: true}
	if m.Summarizer == nil {
		out.FallbackToFullHistory = true
		log.Info("Handover summarizer not wired; preserved full history instead", "pin_model", pinModel, "fresh_model", freshModel)
		return ctx, out, false
	}
	sumProvider := m.Summarizer.Provider()
	if sumProvider == "" {
		return ctx, out, true
	}
	summaryCtx, allowed := m.Access.SummaryContext(ctx, sumProvider)
	if !allowed {
		out.FallbackToFullHistory = true
		log.Info("Handover summarizer skipped to preserve tenant boundary; preserved full history instead", "pin_model", pinModel, "fresh_model", freshModel, "sum_provider", sumProvider)
		return ctx, out, false
	}
	return summaryCtx, out, true
}
