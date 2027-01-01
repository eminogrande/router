package proxy

import (
	"context"
	"log/slog"
	"net/http"
	"time"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/conversation"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/observability/logsafe"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/sessionpin"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/subscriptions"
	"weave-os/router/internal/telemetry"
	"weave-os/router/internal/telemetry/capture"
	"weave-os/router/internal/telemetry/respobserve"
	"weave-os/router/internal/telemetry/spans"
	"weave-os/router/internal/translate"
	"weave-os/router/internal/translate/toolcheck"
	providerusage "weave-os/router/internal/usage"

	"go.opentelemetry.io/otel/trace"
)

type messagesTurnDispatch struct {
	s                      *Service
	w                      http.ResponseWriter
	r                      *http.Request
	body                   []byte
	requestStart           time.Time
	facts                  requestcontext.RequestFacts
	rateLimit              *dispatch.ThrottleLedger
	log                    *slog.Logger
	env                    *translate.RequestEnvelope
	sessionKey             [sessionpin.SessionKeyLen]byte
	feats                  translate.RoutingFeatures
	promptText             string
	embedInput             string
	strategy               router.Strategy
	taskArm                taskArmTurn
	inboundLastUser        translate.LastUserMessageInfo
	inboundUserPrompt      bool
	inboundLatestToolCalls []byte
	inboundSpiralSignals   conversation.SpiralSignals
	inboundSpiralReasons   []conversation.SpiralReason
	inboundSpiralComputed  bool
	req                    router.Request
	routeRes               routingpolicy.TurnRoute
	routeMs                int64
	decision               router.Decision
	tt                     turntype.TurnType
	stickyHit              bool
	pinAgeSec              int64
	reqPricing             catalog.Pricing
	actPricing             catalog.Pricing
	effortServed           dispatch.EffortResolution
	opts                   translate.EmitOptions
	replayedModel          string
	footerEchoed           bool
	agentShadowMode        bool
	responseBuffer         *responseCostBuffer
	overflowEstimate       int
	outputReserve          int
	toolCallRequired       bool
	escalationCapture      **capture.Writer

	bindings                []catalog.ProviderBinding
	streamCost              *streamCostWriter
	contentSink             http.ResponseWriter
	contentCap              *capture.Writer
	policyOutcomeCap        *capture.Writer
	preludeBuf              *preludeBuffer
	sink                    http.ResponseWriter
	refusalObs              *respobserve.RefusalObserver
	toolUseObs              *respobserve.ToolUseObserver
	earlyStop               *dispatch.EarlyStopGate
	streamCut               *dispatch.StreamCutObserver
	proxyStart              time.Time
	inferenceParentCtx      context.Context
	inferenceSpan           trace.Span
	proxyErr                error
	crossFormat             bool
	extractor               *telemetry.UsageExtractor
	respSummary             translate.ResponseSummary
	reqStats                providers.RequestMutationStats
	marker                  string
	firstRouted             bool
	firstRoutedDecorator    *translate.NonStreamingTextDecorationWriter
	toolValidator           *toolcheck.Validator
	setExtractor            func(e *telemetry.UsageExtractor)
	anthropicPrelude        *requestNoticeStream
	fastServed              bool
	setStreamCost           func(d router.Decision, inputIncludesCache bool, requestCacheTTL1h func() bool)
	anthropicTierAttemptFor func(targetOpts translate.EmitOptions, prep providers.PreparedRequest, targetNotice translate.RouterNotice) *anthropicTierAttempt
	recordFastServed        func(fast bool)
	attemptDeps             messagesAttemptDeps
	rescue                  *dispatch.MessagesRescue
	winnerIdx               int
	finalProvider           string
	proxyMs                 int64
	prime                   *sse.PrimeWriter
	keepalive               *sse.KeepaliveWriter
}

func messagesStreamPrime(w http.ResponseWriter, env *translate.RequestEnvelope, agentShadow bool, formats ingress.Formats) *sse.PrimeWriter {
	return startStreamPrime(w, env.Stream() && !agentShadow, ingress.AnthropicPingFrame, formats)
}

func dispatchMessagesTurn(ctx, credentialCtx context.Context, t *messagesTurnDispatch) (context.Context, error) {
	ctx, err := t.bindAndGate(ctx)
	if err != nil {
		return ctx, err
	}
	if !t.firstRouted {
		t.firstRouted = claimFirstRoutedPrompt(ctx, t.s, t.log, t.facts.APIKeyID, t.routeRes.TurnType, t.agentShadowMode || t.env.StructuredJSONOutput())
	}
	prime := t.prime
	if prime == nil {
		prime = messagesStreamPrime(t.w, t.env, t.agentShadowMode, t.s.ingress)
	}
	if prime != nil {
		defer prime.Close()
		t.prime = prime
		t.w = prime
	}
	clientSink := t.w
	if t.env.Stream() && !t.agentShadowMode {
		clientSink, t.streamCost, t.keepalive = anthropicStreamSink(t.w, t.s.ingress.Keepalive, func() string {
			return combineFirstRoutedFooter(t.firstRouted, t.s.feedbackFooter(ctx, requestcontext.ClientIdentityFrom(ctx).ClientApp, t.routeRes.TurnType, t.footerEchoed))
		})
		if t.keepalive != nil {
			defer t.keepalive.Close()
		}
	} else {
		clientSink, t.firstRoutedDecorator = wrapFirstRoutedResponseSink(clientSink, translate.FormatAnthropic, t.env.Stream(), t.firstRouted, "")
	}
	t.prepareSinks(ctx, clientSink)
	if t.prime != nil {
		t.preludeBuf.Primed = t.prime.Primed
		t.preludeBuf.HoldUntilSeal = true
	}
	t.proxyStart = t.s.clock.Now()
	t.inferenceParentCtx = ctx
	ctx, t.inferenceSpan = spans.StartInferenceSpan(ctx, t.decision, clientSessionIDForRequest(ctx, t.env))
	defer t.inferenceSpan.End()
	fundingCtx := t.prepareAttempt(ctx, credentialCtx)
	ctx, err = t.dispatchAttempts(ctx, fundingCtx)
	t.proxyErr = finalizeFirstRoutedDecorator(t.proxyErr, t.firstRoutedDecorator)
	noteStreamPrime(t.log, t.prime, t.s.ingress)
	delivered := firstRoutedDelivered(t.env.Stream(), t.proxyErr, t.preludeBuf, t.firstRoutedDecorator) &&
		!primedWithoutOutput(t.prime, t.proxyErr, t.preludeBuf)
	releaseUndeliveredFirstRoutedPrompt(ctx, t.s, t.log, t.facts.APIKeyID, t.firstRouted, delivered)
	if err != nil {
		return ctx, err
	}
	ctx = t.settle(ctx)
	return ctx, t.finishTurn(ctx)
}

func (t *messagesTurnDispatch) bindAndGate(ctx context.Context) (context.Context, error) {
	t.bindings = t.s.resolveBindingsForDispatch(ctx, t.decision)

	if billing.SubscriptionOnlyFromContext(ctx) && !t.routeRes.UsageBypass && !subscriptionStateModelsEnabled(ctx) {
		switch {
		case subscriptionOnlyUnservable(ctx, t.decision.Provider, t.decision.Model):
			released, ok := releaseUnservableLinkedFirst(ctx, t.decision)
			if !ok {
				t.log.Info("Subscription-only request cannot be served on the subscription; refusing",
					"requested_model", t.feats.Model, logsafe.Attr("external_id", t.facts.ExternalID), "decision_provider", t.decision.Provider)
				return ctx, credentials.SubscriptionOnlyUnavailable(ctx)
			}
			ctx = released
		case !credentials.ServedOnCustomerKey(ctx) && t.s.anthropicSubscriptionObservedExhausted(ctx, t.r.Header) && !credentials.ClaudeSubscriptionSuppressed(ctx):
			t.log.Info("Subscription-only request cannot be served on the subscription; refusing",
				"requested_model", t.feats.Model, logsafe.Attr("external_id", t.facts.ExternalID), "decision_provider", t.decision.Provider)
			return ctx, credentials.SubscriptionOnlyUnavailable(ctx)
		default:
			t.bindings = []catalog.ProviderBinding{{Provider: t.decision.Provider}}
		}
	}
	return ctx, nil
}

func (t *messagesTurnDispatch) prepareSinks(ctx context.Context, clientSink http.ResponseWriter) {
	clientSink, *t.escalationCapture = t.s.captureEscalationResponse(clientSink, t.routeRes)
	t.contentSink, t.contentCap = t.s.maybeCaptureResponse(ctx, clientSink)
	if !t.agentShadowMode {
		t.contentSink, t.policyOutcomeCap = t.s.capturePolicyOutcomeResponse(ctx, t.contentSink, t.routeRes, t.decision)
	}
	t.preludeBuf = routedPreludeBuffer(t.contentSink, t.routeRes, t.req.ConversationMessages)
	var rootSink http.ResponseWriter = t.preludeBuf
	t.sink = rootSink
	t.refusalObs = respobserve.NewRefusalObserver(t.sink)
	t.sink = t.refusalObs
	t.toolUseObs = respobserve.NewToolUseObserver(t.sink)
	t.sink = t.toolUseObs
	t.earlyStop = dispatch.NewEarlyStopGate(t.sink, t.log)
	t.sink = t.earlyStop
	t.preludeBuf.OnDiscard = t.earlyStop.ResetAttempt
	t.streamCut = dispatch.NewStreamCutObserver(t.s.clock.Now)
	t.streamCut.DescribeRequest(len(t.body), t.env)
}

func (t *messagesTurnDispatch) prepareAttempt(ctx, credentialCtx context.Context) context.Context {
	announcementTurn := announcementTurnFor(t.routeRes, t.replayedModel)
	t.marker = suppressMarkerIfRequested(ctx, t.r.Header, modelSelectionMarkerForRequest(t.s.strategyPorts, ctx, announcementTurn, routingMarkerFor(announcementTurn), t.decision.Model, ""))
	if t.marker == "" && pickedModelNoticeDue(ctx, t.routeRes, t.env) {
		t.marker = suppressMarkerIfRequested(ctx, t.r.Header, pickedModelNotice(t.decision.Model))
	}
	muteSlowStartFor(ctx, t.routeRes)
	fundingCtx := ctx
	if credentials.CredentialsFromContext(fundingCtx) == nil {
		fundingCtx = credentialCtx
	}
	notice := routerNoticeForRequest(ctx, t.r.Header, subscriptions.ProviderClaude, t.decision.Model, t.marker)
	notice = addRoutingFundingSource(fundingCtx, seatAdmissionOf(t.s), t.decision.Provider, t.decision.Model, notice)
	t.marker = notice.Text
	t.toolValidator = t.env.ToolValidator()
	t.setExtractor = func(e *telemetry.UsageExtractor) { t.extractor = e }
	t.anthropicPrelude = &requestNoticeStream{now: t.s.clock.Now, client: t.w}
	t.setStreamCost = func(d router.Decision, inputIncludesCache bool, requestCacheTTL1h func() bool) {
		if t.streamCost != nil {
			t.streamCost.SetCostCalculator(routerCostCalculatorFor(d.Model, d.Provider, t.fastServed), inputIncludesCache, requestCacheTTL1h)
			t.streamCost.source = func() providerusage.Facts { return t.extractor.UsageFacts() }
		}
	}
	t.anthropicTierAttemptFor = func(targetOpts translate.EmitOptions, prep providers.PreparedRequest, targetNotice translate.RouterNotice) *anthropicTierAttempt {
		targetNotice = withFirstRoutedPromptPrefix(targetNotice, t.firstRouted, t.env.Stream(), false)
		return &anthropicTierAttempt{
			s:             t.s,
			log:           t.log,
			env:           t.env,
			r:             t.r,
			opts:          targetOpts,
			native:        t.s.anthropicNativeAttempt(t.env, t.r, prep, t.sink, t.preludeBuf, t.anthropicPrelude, t.streamCut, targetNotice, t.setExtractor, t.setStreamCost),
			sink:          t.sink,
			preludeBuf:    t.preludeBuf,
			preludeState:  t.anthropicPrelude,
			streamCut:     t.streamCut,
			notice:        targetNotice,
			setExtractor:  t.setExtractor,
			setStreamCost: t.setStreamCost,
			logBody: func(d router.Decision, body []byte) {
				logUpstreamBody(t.log, t.routeRes.SessionKey, d, t.feats, body)
			},
		}
	}
	t.recordFastServed = func(fast bool) { t.fastServed = fast }

	t.attemptDeps = messagesAttemptDeps{
		request:                 t.r,
		svc:                     t.s,
		env:                     t.env,
		routeRes:                &t.routeRes,
		log:                     t.log,
		crossFormat:             &t.crossFormat,
		feats:                   t.feats,
		anthropicTierAttemptFor: t.anthropicTierAttemptFor,
		recordFastServed:        t.recordFastServed,
		preludeBuf:              t.preludeBuf,
		sink:                    t.sink,
		anthropicPrelude:        t.anthropicPrelude,
		streamCut:               t.streamCut,
		setExtractor:            t.setExtractor,
		setStreamCost:           t.setStreamCost,
		fastServed:              &t.fastServed,
		respSummary:             &t.respSummary,
		reqStats:                &t.reqStats,
		streamCost:              t.streamCost,
		extractor:               &t.extractor,
		toolValidator:           t.toolValidator,
		firstRouted:             t.firstRouted,
	}
	return fundingCtx
}

func (t *messagesTurnDispatch) dispatchAttempts(ctx, fundingCtx context.Context) (context.Context, error) {
	buildAttempt := func(target router.Decision, targetOpts translate.EmitOptions, targetMarker string, fundingCtx context.Context) (dispatch.UpstreamAttempt, error) {
		return dispatchByProvider(target, routingpolicy.WithForcedTurnPlaceholderSignatures(targetOpts, t.routeRes), &t.crossFormat, t.routeRes.TranslationEnabledProviders, func(d router.Decision, opts translate.EmitOptions) (dispatch.UpstreamAttempt, error) {
			return buildMessagesAttempt(ctx, t.attemptDeps, d, opts, targetMarker, fundingCtx)
		})
	}
	attempt, attemptBuildErr := buildAttempt(t.decision, t.opts, t.marker, fundingCtx)
	if attemptBuildErr != nil && !translate.IsIntrinsicallyIncompatible(attemptBuildErr) {
		attemptBuildErr = nameUnconfiguredEligibilityProvider(ctx, t.s, t.feats.Model, t.decision, attemptBuildErr)
		flushPrimedRefusal(t.prime, t.contentSink, emitAnthropicSSEErrorEvent, attemptBuildErr)
		spans.FinishInferenceSpan(t.inferenceSpan, t.decision, t.decision.Provider, -1, attemptBuildErr)
		return ctx, attemptBuildErr
	}

	rescueTurn := rescueTurnOf(t.routeRes)
	rescueTurn.ToolCallRequired = t.toolCallRequired

	t.rescue = &dispatch.MessagesRescue{
		RescueChain: &dispatch.RescueChain{
			RescuePorts: rescuePortsFor(ctx, t.s, t.feats.Model, t.decision), Markers: rescueMarkers{t.s.strategyPorts, t.r.Header, t.routeRes, t.s.credentials.UsageObserver, sessionLeftPlanOf(t.s)},
			HTTPRequest:      t.r,
			Log:              t.log,
			Env:              t.env,
			RouteRes:         rescueTurn,
			Request:          &t.req,
			Opts:             t.opts,
			ContentSink:      t.contentSink,
			PreludeBuf:       t.preludeBuf,
			Attempt:          attempt,
			BuildAttempt:     buildAttempt,
			Surface:          inference.PurposeAnthropicMessages,
			RespSummary:      &t.respSummary,
			ReqStats:         &t.reqStats,
			Decision:         t.decision,
			Bindings:         t.bindings,
			Marker:           t.marker,
			ProxyErr:         t.proxyErr,
			EffortServed:     t.effortServed,
			OverflowEstimate: t.overflowEstimate,
			OutputReserve:    t.outputReserve,
			MaxTokens:        t.env.RequestedMaxTokens(),
		},
		Feats:           t.feats,
		AgentShadowMode: t.agentShadowMode,

		EarlyStop:       t.earlyStop,
		NoteStreamCut:   t.streamCut.NoteCut,
		AttemptBuildErr: attemptBuildErr,
		AnthropicTierAttempt: wrapAnthropicTierAttempt(boundTierAttempt(t.anthropicTierAttemptFor, t.recordFastServed), &t.crossFormat, t.routeRes.TranslationEnabledProviders, func(d router.Decision, opts translate.EmitOptions, marker string) (dispatch.UpstreamAttempt, error) {
			return buildMessagesAttempt(ctx, t.attemptDeps, d, routingpolicy.WithForcedTurnPlaceholderSignatures(opts, t.routeRes), marker, fundingCtx)
		}),
		Extractor:   &t.extractor,
		FastServed:  &t.fastServed,
		CrossFormat: &t.crossFormat,
	}
	armAutoRecovery(ctx, t.s, t.rescue.RescueChain, t.agentShadowMode || t.routeRes.UserForced)
	t.rescue.AutoRetry = autoRetryWindowFor(ctx, t.s, t.rescue.RescueChain, t.agentShadowMode || t.routeRes.UserForced, keepaliveHeldFor(t.keepalive, t.prime))
	t.rescue.FlushErr = t.rescue.FlushErrAsAnthropic
	t.rescue.ArmBaseline(ctx)
	t.rescue.ArmSubscriptionRetry(ctx)
	ctx = t.rescue.ArmRescues(ctx)
	t.rescue.ArmEarlyStop(ctx)
	t.rescue.HoldPrimary()
	t.rescue.DispatchPrimary(ctx)
	t.rescue.RedoIfStoppedEarly(ctx)
	t.rescue.NotePrimaryFailure(ctx)
	t.rescue.ClassifyPrimaryFailure()
	ctx = t.rescue.BaselineRescue(ctx)
	t.rescue.SubscriptionRetry(ctx)
	t.rescue.SiblingRescue(ctx)
	t.rescue.Finish(ctx)
	t.decision, t.marker, t.proxyErr, t.effortServed = t.rescue.Decision, t.rescue.Marker, t.rescue.ProxyErr, t.rescue.EffortServed
	t.proxyErr = nameUnconfiguredProvider(ctx, t.s, t.feats.Model, t.decision, t.proxyErr)
	t.winnerIdx, t.finalProvider = t.rescue.WinnerIdx, t.rescue.FinalProvider
	return ctx, nil
}

func (t *messagesTurnDispatch) settle(ctx context.Context) context.Context {
	if t.rescue.SubscriptionFailoverUsed {
		ctx = credentials.WithSuppressedClaudeSubscription(ctx)
	}
	if usage := managedSubscriptionUsageOf(ctx); usage != nil && usage.Finished {
		ctx = context.WithValue(ctx, requestcontext.CredentialsContextKey{}, usage.WinningCredentials)
	} else {
		ctx = credentials.ResolveAndInjectCredentials(ctx, t.finalProvider, t.decision.Model, t.r.Header)
	}

	if t.extractor.Speed() == catalog.SpeedFast {
		t.fastServed = true
	}
	if actBindingPricing, ok := servedPricing(t.finalProvider, t.decision.Model, t.fastServed); ok {
		t.actPricing = actBindingPricing
	}

	t.proxyMs = t.s.clock.Now().Sub(t.proxyStart).Milliseconds()
	spans.FinishInferenceSpan(t.inferenceSpan, t.decision, t.finalProvider, t.winnerIdx, t.proxyErr)
	ctx = spans.RestoreParentSpan(ctx, t.inferenceParentCtx)
	return ctx
}

func (t *messagesTurnDispatch) finishTurn(ctx context.Context) error {
	return finishMessagesTurn(ctx, t.s, &messagesFinishedTurn{
		w: t.w, body: t.body, facts: t.facts, requestStart: t.requestStart, rateLimit: t.rateLimit, log: t.log,
		env: t.env, responseBuffer: t.responseBuffer, agentShadowMode: t.agentShadowMode, sessionKey: t.sessionKey, feats: t.feats, promptText: t.promptText,
		embedInput: t.embedInput, strategy: t.strategy, taskArm: t.taskArm, inboundSpiralSignals: t.inboundSpiralSignals, inboundSpiralReasons: t.inboundSpiralReasons, inboundSpiralComputed: t.inboundSpiralComputed,
		inboundLastUser: t.inboundLastUser, inboundUserPrompt: t.inboundUserPrompt, inboundLatestToolCalls: t.inboundLatestToolCalls, overflowEstimate: t.overflowEstimate, req: t.req, routeRes: t.routeRes,
		decision: t.decision, tt: t.tt, stickyHit: t.stickyHit, pinAgeSec: t.pinAgeSec, routeMs: t.routeMs,
		reqPricing: t.reqPricing, actPricing: t.actPricing, opts: t.opts, effortServed: t.effortServed, contentCap: t.contentCap, policyOutcomeCap: t.policyOutcomeCap,
		preludeBuf: t.preludeBuf, refusalObs: t.refusalObs, toolUseObs: t.toolUseObs, streamCut: t.streamCut, proxyStart: t.proxyStart, proxyErr: t.proxyErr,
		crossFormat: t.crossFormat, extractor: t.extractor, respSummary: t.respSummary, reqStats: t.reqStats, marker: shownRoutingMarker(t.marker, t.anthropicPrelude), fastServed: t.fastServed,
		rescue: t.rescue, winnerIdx: t.winnerIdx, finalProvider: t.finalProvider, proxyMs: t.proxyMs,
	})
}
