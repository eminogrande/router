package proxy

import (
	"context"
	"log/slog"
	"net/http"
	"time"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/observability/logsafe"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/sessionpin"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/telemetry"
	"weave-os/router/internal/telemetry/capture"
	"weave-os/router/internal/telemetry/spans"
	"weave-os/router/internal/timing"
	"weave-os/router/internal/translate"
	"weave-os/router/internal/translate/toolcheck"

	"go.opentelemetry.io/otel/trace"
)

type chatTurnDispatch struct {
	s                       *Service
	w                       http.ResponseWriter
	r                       *http.Request
	body                    []byte
	requestStart            time.Time
	facts                   requestcontext.RequestFacts
	rateLimit               *dispatch.ThrottleLedger
	log                     *slog.Logger
	env                     *translate.RequestEnvelope
	sessionKey              [sessionpin.SessionKeyLen]byte
	feats                   translate.RoutingFeatures
	promptText              string
	embedInput              string
	strategy                router.Strategy
	taskArm                 taskArmTurn
	inboundLastUser         translate.LastUserMessageInfo
	inboundUserPromptOpenAI bool
	routeRequest            router.Request
	routeRes                routingpolicy.TurnRoute
	routeMs                 int64
	decision                router.Decision
	tt                      turntype.TurnType
	stickyHit               bool
	pinTier                 string
	requireToolCall         bool
	pinAgeSec               int64
	reqPricing              catalog.Pricing
	actPricing              catalog.Pricing
	effortServed            dispatch.EffortResolution
	opts                    translate.EmitOptions
	replayedModel           string
	footerEchoed            bool
	responsesBody           []byte
	openAIResponsesEndpoint bool
	isResponsesWriter       bool
	overflowEstimateOAI     int
	outputReserveOAI        int
	responsesEndpointKey    string
	escalationCapture       **capture.Writer

	bindings             []catalog.ProviderBinding
	contentSink          http.ResponseWriter
	contentCap           *capture.Writer
	marker               string
	responsesWriter      *translate.ResponsesWriter
	isResponses          bool
	responseSwitch       *responseProtocolSwitch
	responsesNotices     *requestNoticeStream
	openAINotices        *requestNoticeStream
	responsesPreludeBuf  *preludeBuffer
	preludeBuf           *preludeBuffer
	sink                 http.ResponseWriter
	makeMarkerSink       func(notice translate.RouterNotice) (http.ResponseWriter, error)
	toolValidator        *toolcheck.Validator
	proxyStart           time.Time
	inferenceParentCtx   context.Context
	inferenceSpan        trace.Span
	proxyErr             error
	crossFormat          bool
	extractor            *telemetry.UsageExtractor
	respSummary          translate.ResponseSummary
	nativeRespSummary    bool
	cyberRetryArmed      bool
	preOutputRescueArmed bool
	cyberRefusalSeen     bool
	attempt              dispatch.UpstreamAttempt
	buildAttempt         modelAttemptBuilder
	rescue               *dispatch.ChatRescue
	winnerIdx            int
	finalProvider        string
	fastServed           bool
	firstRouted          bool
	firstRoutedDecorator *translate.NonStreamingTextDecorationWriter
	prime                *sse.PrimeWriter
	keepalive            *sse.KeepaliveWriter
}

func dispatchChatTurn(ctx, credentialCtx context.Context, t *chatTurnDispatch) (context.Context, error) {
	ctx, err := t.bindAndGate(ctx)
	if err != nil {
		return ctx, err
	}
	prime := t.prime
	if prime == nil {
		prime = startChatStreamPrime(t.w, t.env.Stream(), t.s.ingress)
	}
	if prime != nil {
		t.prime = prime
		if _, isResponses := t.w.(*translate.ResponsesWriter); !isResponses {
			t.w = prime
		}
		defer func() {
			prime.Close()
			noteResponsesStreamCommitted(t.responsesWriter, prime)
		}()
	}
	fundingCtx, err := t.prepareSinks(ctx, credentialCtx)
	if err != nil {
		releaseUndeliveredFirstRoutedPrompt(ctx, t.s, t.log, t.facts.APIKeyID, t.firstRouted, false)
		return ctx, err
	}
	if t.keepalive != nil {
		defer t.keepalive.Close()
	}
	t.proxyStart = t.s.clock.Now()
	t.inferenceParentCtx = ctx
	ctx, t.inferenceSpan = spans.StartInferenceSpan(ctx, t.decision, clientSessionIDForRequest(ctx, t.env))
	defer t.inferenceSpan.End()
	ctx, err = t.dispatchAttempts(ctx, fundingCtx)
	if t.isResponses && err == nil && t.proxyErr == nil {
		t.proxyErr = t.responsesWriter.ValidateBufferedTranslatedCompletion()
	}
	t.proxyErr = finalizeFirstRoutedDecorator(t.proxyErr, t.firstRoutedDecorator)
	noteStreamPrime(t.log, t.prime, t.s.ingress)
	delivered := firstRoutedDelivered(t.env.Stream(), t.proxyErr, t.preludeBuf, t.firstRoutedDecorator) &&
		!primedWithoutOutput(t.prime, t.proxyErr, t.preludeBuf)
	releaseUndeliveredFirstRoutedPrompt(ctx, t.s, t.log, t.facts.APIKeyID, t.firstRouted, delivered)
	if err != nil {
		return ctx, err
	}
	return t.finish(ctx)
}

func (t *chatTurnDispatch) bindAndGate(ctx context.Context) (context.Context, error) {
	t.bindings = t.s.resolveBindingsForDispatch(ctx, t.decision)

	if billing.SubscriptionOnlyFromContext(ctx) && !subscriptionStateModelsEnabled(ctx) {
		if subscriptionOnlyUnservable(ctx, t.decision.Provider, t.decision.Model) {
			released, ok := releaseUnservableLinkedFirst(ctx, t.decision)
			if !ok {
				t.log.Info("Subscription-only request cannot be served on the subscription; refusing",
					"requested_model", t.feats.Model, logsafe.Attr("external_id", t.facts.ExternalID), "decision_provider", t.decision.Provider)
				return ctx, credentials.SubscriptionOnlyUnavailable(ctx)
			}
			ctx = released
		} else {
			t.bindings = []catalog.ProviderBinding{{Provider: t.decision.Provider}}
		}
	}
	return ctx, nil
}

func (t *chatTurnDispatch) prepareSinks(ctx, credentialCtx context.Context) (context.Context, error) {
	t.firstRouted = claimFirstRoutedPrompt(ctx, t.s, t.log, t.facts.APIKeyID, t.routeRes.TurnType, timing.Measure(ctx, timing.RequestAnalysis, t.env.StructuredJSONOutput))
	clientSink := t.w
	_, isResponses := t.w.(*translate.ResponsesWriter)
	if !isResponses {
		clientSink, t.firstRoutedDecorator = wrapFirstRoutedResponseSink(t.w, translate.FormatOpenAI, t.env.Stream(), t.firstRouted, t.s.feedbackFooter(ctx, requestcontext.ClientIdentityFrom(ctx).ClientApp, t.routeRes.TurnType, t.footerEchoed))
		if t.env.Stream() && t.s.ingress.Keepalive > 0 {
			t.keepalive = sse.NewKeepaliveWriter(clientSink, ingress.OpenAIPingFrame, t.s.ingress.Keepalive)
			clientSink = t.keepalive
		}
	}
	clientSink, *t.escalationCapture = t.s.captureEscalationResponse(clientSink, t.routeRes)
	t.contentSink, t.contentCap = t.s.maybeCaptureResponse(ctx, clientSink)

	announcementTurn := announcementTurnFor(t.routeRes, t.replayedModel)
	if announcedModel, ok := ctx.Value(responsesLastAnnouncedModelContextKey{}).(string); ok {
		announcementTurn.PriorServedModel = announcedModel
	}
	t.marker = suppressMarkerIfRequested(ctx, t.r.Header, modelSelectionMarkerForRequest(t.s.strategyPorts, ctx, announcementTurn, routingMarkerFor(announcementTurn), t.decision.Model, ""))
	muteSlowStartFor(ctx, t.routeRes)
	fundingCtx := ctx
	if credentials.CredentialsFromContext(fundingCtx) == nil {
		fundingCtx = credentialCtx
	}
	notice := routerNoticeForDecision(ctx, t.r.Header, t.decision, t.marker)
	notice = addRoutingFundingSource(fundingCtx, seatAdmissionOf(t.s), t.decision.Provider, t.decision.Model, notice)
	t.marker = notice.Text
	notice = withFirstRoutedPromptPrefix(notice, t.firstRouted, t.env.Stream(), isResponses)

	prelude, err := prepareChatResponsesPrelude(ctx, chatResponsesPreludeDeps{
		svc: t.s, responseWriter: t.w, contentSink: t.contentSink, responsesBody: t.responsesBody, openAIResponsesEndpoint: t.openAIResponsesEndpoint,
		handoverInvoked: t.routeRes.Handover.Invoked, turnType: t.routeRes.TurnType, decision: t.decision, facts: t.facts, footerEchoed: t.footerEchoed,
		bindingCount: len(t.bindings), marker: t.marker, notice: notice, stream: t.env.Stream(), firstRouted: t.firstRouted, log: t.log,
	})
	if err != nil {
		return nil, err
	}
	t.responsesBody, t.responsesWriter, t.isResponses, t.responseSwitch = prelude.responsesBody, prelude.responsesWriter, prelude.isResponses, prelude.responseSwitch
	t.responsesNotices, t.responsesPreludeBuf, t.preludeBuf, t.sink, t.makeMarkerSink = prelude.responsesNotices, prelude.responsesPreludeBuf, prelude.preludeBuf, prelude.sink, prelude.makeMarkerSink
	t.openAINotices = prelude.openAINotices
	if prelude.keepalive != nil {
		t.keepalive = prelude.keepalive
	}
	if t.prime != nil && t.preludeBuf != nil {
		t.preludeBuf.Primed = t.prime.Primed
		t.preludeBuf.HoldUntilSeal = true
	}
	t.preludeBuf.OnSuccessHeaders = switchHeaders(t.routeRes, nil)

	t.toolValidator = t.env.ToolValidator()
	t.requireToolCall = t.requiredToolRescueArmed(ctx)
	return fundingCtx, nil
}

func (t *chatTurnDispatch) dispatchAttempts(ctx, fundingCtx context.Context) (context.Context, error) {
	attemptDeps := chatAttemptDeps{
		request:              t.r,
		svc:                  t.s,
		isResponses:          t.isResponses,
		responseSwitch:       t.responseSwitch,
		facts:                t.facts,
		responsesNotices:     t.responsesNotices,
		responsesPreludeBuf:  t.responsesPreludeBuf,
		env:                  t.env,
		responseWriter:       t.w,
		responsesBody:        translate.WithReplyGuidance(t.responsesBody, translate.FormatOpenAIResponses, t.opts.ReplyGuidance),
		log:                  t.log,
		fastServed:           &t.fastServed,
		routeRes:             &t.routeRes,
		makeMarkerSink:       t.makeMarkerSink,
		cyberRetryArmed:      &t.cyberRetryArmed,
		preOutputRescueArmed: &t.preOutputRescueArmed,
		extractor:            &t.extractor,
		toolValidator:        t.toolValidator,
		responsesWriter:      t.responsesWriter,
		preludeBuf:           t.preludeBuf,
		sink:                 t.sink,
		respSummary:          &t.respSummary,
		nativeRespSummary:    &t.nativeRespSummary,
		cyberRefusalSeen:     &t.cyberRefusalSeen,
		responsesEndpointKey: t.responsesEndpointKey,
		crossFormat:          &t.crossFormat,
		firstRouted:          t.firstRouted,
		requireToolCall:      t.requireToolCall,
	}
	buildProviderAttempt := func(target router.Decision, targetOpts translate.EmitOptions, targetMarker string, fundingCtx context.Context) (dispatch.UpstreamAttempt, error) {
		targetOpts.StripThinkingHistory = targetOpts.StripThinkingHistory || targetOpts.ModelSwitched
		return dispatchByProvider(target, routingpolicy.WithForcedTurnPlaceholderSignatures(targetOpts, t.routeRes), &t.crossFormat, t.routeRes.TranslationEnabledProviders, func(d router.Decision, opts translate.EmitOptions) (dispatch.UpstreamAttempt, error) {
			return buildChatAttempt(ctx, attemptDeps, d, opts, targetMarker, fundingCtx)
		})
	}

	t.buildAttempt = t.responseSwitch.wrapBuilder(buildProviderAttempt)
	var attemptBuildErr error
	t.attempt, attemptBuildErr = t.buildAttempt(t.decision, t.opts, t.marker, fundingCtx)
	if attemptBuildErr != nil && !translate.IsIntrinsicallyIncompatible(attemptBuildErr) {
		attemptBuildErr = nameUnconfiguredEligibilityProvider(ctx, t.s, t.feats.Model, t.decision, attemptBuildErr)
		t.flushPrimedRefusal(attemptBuildErr)
		spans.FinishInferenceSpan(t.inferenceSpan, t.decision, t.decision.Provider, -1, attemptBuildErr)
		return ctx, attemptBuildErr
	}

	surfacePurpose := inference.PurposeOpenAIChatCompletions
	if t.isResponsesWriter {
		surfacePurpose = inference.PurposeOpenAIResponses
	}
	t.rescue = &dispatch.ChatRescue{
		RescueChain: &dispatch.RescueChain{
			RescuePorts: rescuePortsFor(ctx, t.s, t.feats.Model, t.decision), Markers: rescueMarkers{t.s.strategyPorts, t.r.Header, announcementTurnFor(t.routeRes, t.replayedModel), t.s.credentials.UsageObserver, sessionLeftPlanOf(t.s)},
			HTTPRequest:      t.r,
			Log:              t.log,
			Env:              t.env,
			RouteRes:         rescueTurnOf(t.routeRes),
			Request:          &t.routeRequest,
			Opts:             t.opts,
			ContentSink:      t.contentSink,
			PreludeBuf:       t.preludeBuf,
			Attempt:          t.attempt,
			BuildAttempt:     t.buildAttempt,
			Surface:          surfacePurpose,
			OverflowEstimate: t.overflowEstimateOAI,
			OutputReserve:    t.outputReserveOAI,
			MaxTokens:        t.env.RequestedMaxTokens(),
			RespSummary:      &t.respSummary,
			Decision:         t.decision,
			Bindings:         t.bindings,
			Marker:           t.marker,
			ProxyErr:         t.proxyErr,
			EffortServed:     t.effortServed,
		},
		IsResponses:          t.isResponses,
		ResponsesPreludeBuf:  t.responsesPreludeBuf,
		AttemptBuildErr:      attemptBuildErr,
		CyberRefusalSeen:     &t.cyberRefusalSeen,
		CyberRetryArmed:      &t.cyberRetryArmed,
		PreOutputRescueArmed: &t.preOutputRescueArmed,
	}
	armAutoRecovery(ctx, t.s, t.rescue.RescueChain, t.isResponsesWriter || t.routeRes.UserForced)
	t.rescue.AutoRetry = autoRetryWindowFor(ctx, t.s, t.rescue.RescueChain, t.routeRes.UserForced, keepaliveHeldFor(t.keepalive, t.prime))
	t.rescue.FlushErr = t.rescue.FlushErrAsOpenAI
	t.rescue.ArmCyberRetry(ctx, t.strategy)
	t.rescue.ArmSubscriptionRetries(ctx)
	ctx = t.rescue.ArmRescues(ctx)
	t.rescue.HoldPrimary()
	t.rescue.DispatchPrimary(ctx)
	t.rescue.NotePrimaryFailure(ctx)
	t.rescue.CodexRetry(ctx)
	t.rescue.ClaudeRetry(ctx)
	t.rescue.CyberRetry(ctx)
	t.rescue.SiblingRescue(ctx)
	t.rescue.Finish(ctx)
	t.decision, t.marker, t.proxyErr, t.effortServed = t.rescue.Decision, t.rescue.Marker, t.rescue.ProxyErr, t.rescue.EffortServed
	t.proxyErr = nameUnconfiguredProvider(ctx, t.s, t.feats.Model, t.decision, t.proxyErr)
	t.winnerIdx, t.finalProvider = t.rescue.WinnerIdx, t.rescue.FinalProvider
	return ctx, nil
}

func (t *chatTurnDispatch) requiredToolRescueArmed(ctx context.Context) bool {
	if !t.env.RequiresToolCall() {
		return false
	}
	rescueTurn := rescueTurnOf(t.routeRes)
	rescueTurn.ToolCallRequired = true
	if t.s.rescueConfig.EarlyStopRedoModeFor(ctx, rescueTurn, t.decision, t.env.Stream(), false) != flags.EarlyStopRedoOn {
		return false
	}
	target, found := t.s.earlyStopRedoTarget(ctx, rescueBasisForTurn(t.decision, rescueTurn))
	if !found {
		return false
	}
	return t.s.siblingRescueAllowed(ctx, t.s.gatewaySiblingAllowed(ctx, target)) && !paidFallbackForbiddenForModel(ctx, target.Model)
}

func (t *chatTurnDispatch) flushPrimedRefusal(err error) {
	if t.isResponsesWriter {
		return
	}
	flushPrimedRefusal(t.prime, t.contentSink, emitOpenAISSEErrorEvent, err)
}

func (t *chatTurnDispatch) finish(ctx context.Context) (context.Context, error) {
	if t.rescue.CodexFailoverUsed {
		ctx = credentials.WithSuppressedCodexSubscription(ctx)
	} else if t.rescue.ClaudeFailoverUsed {
		ctx = credentials.WithSuppressedClaudeSubscription(ctx)
	}
	ctx = t.s.resolveCredentials(ctx, t.finalProvider, t.decision.Model, t.r.Header)

	if t.extractor.Speed() == catalog.SpeedFast {
		t.fastServed = true
	}
	if actBindingPricing, ok := servedPricing(t.finalProvider, t.decision.Model, t.fastServed); ok {
		t.actPricing = actBindingPricing
	}

	proxyMs := t.s.clock.Now().Sub(t.proxyStart).Milliseconds()
	spans.FinishInferenceSpan(t.inferenceSpan, t.decision, t.finalProvider, t.winnerIdx, t.proxyErr)
	ctx = spans.RestoreParentSpan(ctx, t.inferenceParentCtx)

	return ctx, finishChatTurn(ctx, t.s, &chatFinishedTurn{
		w: t.w, body: t.body, requestStart: t.requestStart, facts: t.facts, rateLimit: t.rateLimit, log: t.log, env: t.env, sessionKey: t.sessionKey, feats: t.feats,
		promptText: t.promptText, embedInput: t.embedInput, strategy: t.strategy, taskArm: t.taskArm, inboundLastUser: t.inboundLastUser,
		inboundUserPromptOpenAI: t.inboundUserPromptOpenAI, routeRequest: t.routeRequest, routeRes: t.routeRes, routeMs: t.routeMs, decision: t.decision,
		tt: t.tt, stickyHit: t.stickyHit, pinTier: t.pinTier, pinAgeSec: t.pinAgeSec, reqPricing: t.reqPricing, actPricing: t.actPricing,
		effortServed: t.effortServed, fastServed: t.fastServed, contentCap: t.contentCap, marker: shownRoutingMarker(t.marker, t.openAINotices, t.responsesNotices), responsesPreludeBuf: t.responsesPreludeBuf,
		preludeBuf: t.preludeBuf, proxyStart: t.proxyStart, proxyErr: t.proxyErr, crossFormat: t.crossFormat, extractor: t.extractor,
		respSummary: t.respSummary, nativeRespSummary: t.nativeRespSummary, cyberRefusalSeen: t.cyberRefusalSeen, rescue: t.rescue, winnerIdx: t.winnerIdx,
		finalProvider: t.finalProvider, proxyMs: proxyMs,
	})
}
