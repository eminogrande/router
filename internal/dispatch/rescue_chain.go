package dispatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

func isNonRetryableRouterRejection(err error) bool {
	return policy.IsPolicyRejection(err) ||
		errors.Is(err, ErrTargetMismatch) ||
		errors.Is(err, ErrAuthorizationDenied)
}

func isRetryableDispatchFailure(err error) bool {
	if isNonRetryableRouterRejection(err) {
		return false
	}
	return providers.IsRetryable(err) ||
		errors.Is(err, translate.ErrStreamEmpty) ||
		errors.Is(err, translate.ErrStreamIncomplete)
}

type RescueChain struct {
	RescuePorts
	Markers          RescueMarkers
	HTTPRequest      *http.Request
	Log              *slog.Logger
	Env              *translate.RequestEnvelope
	RouteRes         RescueTurn
	Request          *router.Request
	Opts             translate.EmitOptions
	ContentSink      http.ResponseWriter
	PreludeBuf       *PreludeBuffer
	Attempt          UpstreamAttempt
	BuildAttempt     func(target router.Decision, opts translate.EmitOptions, marker string, fundingCtx context.Context) (UpstreamAttempt, error)
	FlushErr         func(w http.ResponseWriter, err error)
	Surface          inference.Purpose
	OverflowEstimate int
	OutputReserve    int
	MaxTokens        int
	RespSummary      *translate.ResponseSummary
	ReqStats         *providers.RequestMutationStats

	Decision     router.Decision
	Bindings     []catalog.ProviderBinding
	Marker       string
	ProxyErr     error
	EffortServed EffortResolution
	WinnerIdx    int

	AutoRetry AutoRetryWindow
	retry     *autoRetryWait

	PrimaryProvider                      string
	PrimaryModel                         string
	PrimaryDecision                      router.Decision
	PickedMarker                         string
	SubscriptionStateWinnerProvider      string
	SubscriptionPoolFailure              bool
	SubscriptionStatePaidTargetAttempted bool
	PrimaryFailureErr                    error
	PrimarySubscriptionArmFailure        error
	DeferredErrFlushed                   bool

	ExplicitRequestedModel  bool
	SiblingDecisions        []router.Decision
	SiblingViable           bool
	Auto                    *AutoRecovery
	SiblingReady            func(ctx context.Context, current, next router.Decision) bool
	rescueBlocked           bool
	customerKeyOnly         bool
	SubscriptionOnlySibling bool
	OverflowRescue          []router.Decision
	OverflowRescueViable    bool
	RescueArmed             bool
	OverflowRescueOnly      bool
	BaselineAttempted       bool
	CrossBindingRejected    bool

	SiblingFailoverUsed bool
	SiblingRescueRan    bool
	SiblingRescueOwed   bool
	RescuedPrimary      router.Decision
	RescuedPrimaryErr   error

	FinalProvider     string
	FailoverUsed      bool
	FailoverAttempted bool

	ambiguousUpstreamSeen bool
}

func (c *RescueChain) ArmSiblings(ctx context.Context, rescueBlocked bool) context.Context {
	c.rescueBlocked = rescueBlocked
	ctx = c.Funding.WithSiblingFunding(ctx, c.Decision)
	siblings := c.Routing.SiblingFailoverDecisions(ctx, c.Routing.RescueBasis(c.Decision, c.RouteRes), c)
	c.OverflowRescue = c.Routing.OverflowRescueDecisions(ctx, c.Decision)
	c.OverflowRescueViable = len(c.OverflowRescue) > 0 &&
		!rescueBlocked &&
		c.Routing.SiblingRescueAllowed(ctx, true)
	c.armSiblingTargets(ctx, siblings)
	return ctx
}

func (c *RescueChain) armSiblingTargets(ctx context.Context, targets []router.Decision) {
	c.SiblingDecisions = targets
	c.SiblingViable = len(c.SiblingDecisions) > 0 && !c.rescueBlocked
	c.SubscriptionOnlySibling = c.SiblingViable && !c.Routing.ShouldFailover(ctx) &&
		!c.Routing.GatewaySiblingAllowed(ctx, c.SiblingDecisions[0]) && c.Credentials.SubscriptionSiblingAllowed(ctx)
	c.RescueArmed = c.SiblingViable || c.OverflowRescueViable
	c.OverflowRescueOnly = c.OverflowRescueViable && !c.SiblingViable
}

func (c *RescueChain) armAutoTargets(ctx context.Context, targets []router.Decision) {
	if !c.Routing.AutoRescueAllowed(ctx) {
		return
	}
	c.armSiblingTargets(ctx, targets)
}

func (c *RescueChain) autoRetry() *autoRetryWait {
	if c.retry == nil {
		c.retry = newAutoRetryWait(c.AutoRetry)
	} else {
		if c.AutoRetry.Now != nil {
			c.retry.now = c.AutoRetry.Now
		}
		if c.AutoRetry.Sleep != nil {
			c.retry.sleep = c.AutoRetry.Sleep
		}
		if c.AutoRetry.Budget > 0 {
			c.retry.budget = c.AutoRetry.Budget
		}
	}
	return c.retry
}

func (c *RescueChain) noteAttemptError(err error) {
	if UpstreamOutcomeUnknown(err) {
		c.ambiguousUpstreamSeen = true
	}
	c.autoRetry().noteFailure(err)
}

func (c *RescueChain) RescueDeferred() bool {
	return c.RescueArmed || c.AutoRetry.Enabled
}

func (c *RescueChain) HoldPrimary() {
	c.PrimaryProvider = c.Decision.Provider
	c.PrimaryModel = c.Decision.Model
	c.PrimaryDecision = c.Decision
	c.PickedMarker = c.Marker
}

func (c *RescueChain) siblingCheck(current router.Decision, remaining []router.Decision) siblingProbe {
	if !c.SiblingViable || c.SubscriptionOnlySibling || c.SiblingReady == nil {
		return nil
	}
	if len(remaining) == 0 && (!c.SiblingRescueRan || c.Auto == nil) {
		return nil
	}
	return func(ctx context.Context, allowMore bool) bool {
		if allowMore && len(remaining) == 0 {
			remaining = c.Auto.next(ctx)
		}
		return len(remaining) != 0 && c.SiblingReady(ctx, current, remaining[0])
	}
}

func (c *RescueChain) DispatchPrimaryAttempt(ctx context.Context, deferFlush bool) {
	r := c.HTTPRequest
	routeRes := c.RouteRes
	c.WinnerIdx, c.ProxyErr = c.Dispatch(ctx, FailoverInputs{
		Writer:                          c.ContentSink,
		Prelude:                         c.PreludeBuf,
		InitialDecision:                 c.Decision,
		SubscriptionStateRequest:        c.TranslationEligibleRequest(),
		SubscriptionStateHeaders:        r.Header,
		SubscriptionStateWinnerProvider: &c.SubscriptionStateWinnerProvider,
		Alternatives: func() []router.Decision {
			if routeRes.HardPinned || routeRes.AuthoritativePerTurn {
				return nil
			}
			return c.Credentials.SubscriptionAlternativeDecisions(ctx, *c.Request, c.Decision)
		}(),
		BuildAlternative: func(target router.Decision) (UpstreamAttempt, error) {
			alternativeOpts, _ := c.Attempts.SwitchedOptions(ctx, c.Opts, target, routeRes.EscalateEffort)
			alternativeMarker := c.Markers.SubscriptionTarget(ctx, c.PrimaryDecision, target, c.PickedMarker)
			alternativeCtx := c.Credentials.ResolveCredentials(ctx, target.Provider, target.Model, r.Header)
			return c.BuildAttempt(target, alternativeOpts, alternativeMarker, alternativeCtx)
		},
		OnAlternative: func(target router.Decision) {
			overloadedModel := c.Decision.Model
			c.Decision = target
			c.Bindings = c.Routing.ResolveBindingsForDispatch(ctx, target)
			c.Marker = c.Markers.Sibling(ctx, overloadedModel, target.Model)
		},
		OnSubscriptionStateTarget: func(target router.Decision, targetBindings []catalog.ProviderBinding) {
			c.Marker = c.Markers.SubscriptionTarget(ctx, c.PrimaryDecision, target, c.PickedMarker)
			c.Decision = target
			c.Bindings = targetBindings
		},
		OnSubscriptionStatePaidTarget: func(target router.Decision, _ []catalog.ProviderBinding) {
			c.SubscriptionStatePaidTargetAttempted = true
		},
		auto:                   c.Auto,
		siblingReady:           c.siblingCheck(c.Decision, c.SiblingDecisions),
		onAttemptError:         c.noteAttemptError,
		Bindings:               c.Bindings,
		Attempt:                c.Attempt,
		FlushErr:               c.FlushErr,
		DeferFlushOnExhaustion: deferFlush,
		DeferExhaustion:        true,
		Purpose:                routeRes.DispatchPurpose(c.Surface),
		Origin:                 routeRes.DispatchOrigin(c.Decision),
	})
	c.noteAttemptError(c.ProxyErr)
	c.SubscriptionPoolFailure = c.Credentials.IsSubscriptionPoolError(c.ProxyErr)
}

func (c *RescueChain) NotePrimaryFailure(ctx context.Context) {
	c.PrimaryFailureErr = c.ProxyErr
	c.PrimarySubscriptionArmFailure = c.ProxyErr
	c.noteAttemptError(c.PrimaryFailureErr)
	if !c.SiblingViable && c.canExtendAuto() {
		c.prepareAutoRescue(ctx)
	}
	if (c.Credentials.ServedOnSubscription(ctx) || c.SubscriptionOnlySibling) && !c.PreludeBuf.Committed() {
		c.Credentials.RecordSubscriptionUnavailable(ctx, c.Decision.Provider, c.Decision.Model, c.ProxyErr)
	}
}

func (c *RescueChain) prepareAutoRescue(ctx context.Context) {
	turn := c.RouteRes
	if c.rescueBlocked || c.ExplicitRequestedModel || c.Request == nil || turn.HardPinned || turn.AuthoritativePerTurn ||
		turn.UsageBypass || turn.CallerModelPassthrough || c.DeferredErrFlushed || preludeCommitted(c.PreludeBuf) {
		return
	}
	if c.Credentials.ServedOnSubscription(ctx) {
		return
	}
	mixed := !c.SiblingViable && c.Auto != nil && c.Auto.Deployments != nil
	missing := providers.IsUpstreamModelNotFound(c.ProxyErr)
	basis := c.Routing.RescueBasis(c.Decision, turn)
	var targets []router.Decision
	if !c.SiblingViable && (!mixed || missing) && c.HTTPRequest != nil && c.Routing.SiblingRescueAllowed(ctx, true) {
		targets = c.Routing.CustomerAutoRescue(ctx, turn.Strategy, *c.TranslationEligibleRequest(), basis, c.HTTPRequest.Header, missing)
		c.customerKeyOnly = len(targets) > 0
	}
	if mixed && len(targets) == 0 {
		targets = c.Auto.takeNext(ctx)
		c.customerKeyOnly = c.Auto.SavedKeys
		c.armAutoTargets(ctx, targets)
		return
	}
	if !c.customerKeyOnly {
		if !c.Routing.ShouldFailover(ctx) || !c.Routing.SiblingRescueAllowed(ctx, false) {
			return
		}
		targets = c.Routing.AutoRescue(ctx, turn.Strategy, *c.TranslationEligibleRequest(), basis, c.SiblingDecisions)
	}
	c.armSiblingTargets(ctx, targets)
}

func (c *RescueChain) SiblingRescue(ctx context.Context) {
	preludeBuf := c.PreludeBuf
	if (c.Credentials.ServedOnSubscription(ctx) || c.SubscriptionOnlySibling) && !preludeBuf.Committed() {
		c.Credentials.RecordSubscriptionUnavailable(ctx, c.Decision.Provider, c.Decision.Model, c.ProxyErr)
	}
	overflowRescued := c.OverflowRescueViable && c.Overflow.IsContextOverflow(c.ProxyErr)
	rescueOrder := c.SiblingDecisions
	if overflowRescued {
		rescueOrder = c.OverflowRescue
	}
	c.SiblingRescueOwed = (c.SiblingViable || overflowRescued) && !c.BaselineAttempted && !c.DeferredErrFlushed &&
		(c.Funding.SiblingFundingAllowedAfterPrimary(ctx) || c.customerKeyOnly) &&
		(!c.ExplicitRequestedModel || !c.Credentials.IsSubscriptionPoolError(c.ProxyErr)) &&
		(!c.SubscriptionOnlySibling || c.Credentials.SubscriptionPoolUnavailable(ctx, c.Decision.Provider, c.Decision.Model))
	autoRetryOwed := c.canRetryAuto(ctx, c.autoRetry()) && !overflowRescued && !c.BaselineAttempted && !c.DeferredErrFlushed &&
		(c.Funding.SiblingFundingAllowedAfterPrimary(ctx) || c.customerKeyOnly) &&
		(!c.ExplicitRequestedModel || !c.Credentials.IsSubscriptionPoolError(c.ProxyErr)) &&
		(!c.SubscriptionOnlySibling || c.Credentials.SubscriptionPoolUnavailable(ctx, c.Decision.Provider, c.Decision.Model))
	if (c.SiblingRescueOwed || autoRetryOwed) && c.ProxyErr != nil && !preludeBuf.Committed() &&
		(c.canExtendAuto() ||
			c.Credentials.IsSubscriptionPoolError(c.ProxyErr) ||
			c.CrossBindingRejected ||
			c.Overflow.RescuesCompactionOverflow(c.RouteRes.TurnType, c.ProxyErr) ||
			overflowRescued) {
		c.trySiblings(ctx, rescueOrder, overflowRescued)
	}
}

func (c *RescueChain) dispatchSibling(ctx context.Context, siblingDecision router.Decision, remaining []router.Decision) {
	r := c.HTTPRequest
	log := c.Log
	routeRes := c.RouteRes
	siblingOpts, siblingEffort := c.Attempts.SwitchedOptions(ctx, c.Opts, siblingDecision, routeRes.EscalateEffort)
	siblingCtx := c.Credentials.ResolveCredentials(c.Funding.PaidRescueContext(c.Credentials.RescueCredentialContext(ctx, siblingDecision.Provider), siblingDecision.Model), siblingDecision.Provider, siblingDecision.Model, r.Header)
	siblingOpts.FastMode = c.Attempts.FastMode(siblingCtx, siblingDecision.Model, siblingDecision.Provider)
	siblingBindings := c.Routing.ResolveBindingsForDispatch(siblingCtx, siblingDecision)
	if c.customerKeyOnly {
		creds := requestcontext.CredentialsFromContext(siblingCtx)
		if creds == nil || creds.Source != requestcontext.SourceBYOK || len(siblingBindings) == 0 || siblingBindings[0].Provider != siblingDecision.Provider {
			log.Info("Auto skipped unavailable route", "model", siblingDecision.Model, "provider", siblingDecision.Provider, "reason", "missing_saved_binding")
			return
		}
		siblingBindings = siblingBindings[:1]
	}
	siblingMarker := c.PickedMarker
	if c.Decision.Model != siblingDecision.Model || siblingDecision.Model != c.PrimaryModel {
		siblingMarker = c.Markers.WithFailureDetail(ctx, c.Markers.Sibling(ctx, c.Decision.Model, siblingDecision.Model))
	}
	siblingAttempt, siblingBuildErr := c.BuildAttempt(siblingDecision, siblingOpts, siblingMarker, siblingCtx)
	if siblingBuildErr != nil {
		log.Error("Sibling failover: preparing the candidate request failed; trying the next candidate",
			"err", siblingBuildErr,
			"sibling_model", siblingDecision.Model)
		return
	}
	if len(siblingBindings) == 0 {
		log.Warn("Sibling failover: candidate has no usable binding; trying the next candidate",
			"sibling_model", siblingDecision.Model,
			"sibling_provider", siblingDecision.Provider,
			"err", c.ProxyErr)
		return
	}
	log.Warn("Sibling failover: model exhausted, retrying a same-cluster candidate",
		"failed_model", c.Decision.Model,
		"failed_provider", c.Decision.Provider,
		"primary_model", c.PrimaryModel,
		"sibling_model", siblingDecision.Model,
		"sibling_provider", siblingDecision.Provider,
		"upstream_status", providers.UpstreamStatus(c.ProxyErr),
		"err", c.ProxyErr)
	c.Routing.RecordTurnFailure(ctx, c.Decision.Model)
	if !c.SiblingRescueRan {
		c.RescuedPrimary = c.Decision
		c.RescuedPrimaryErr = c.ProxyErr
	}
	c.SiblingRescueRan = true
	c.Routing.NoteRescueReadmission(ctx, c.Decision, siblingDecision)
	c.EffortServed = siblingEffort
	*c.RespSummary = translate.ResponseSummary{}
	if c.ReqStats != nil {
		*c.ReqStats = providers.RequestMutationStats{}
	}
	c.WinnerIdx, c.ProxyErr = c.Dispatch(siblingCtx, FailoverInputs{
		Writer:                 c.ContentSink,
		Prelude:                c.PreludeBuf,
		InitialDecision:        siblingDecision,
		auto:                   c.Auto,
		siblingReady:           c.siblingCheck(siblingDecision, remaining),
		onAttemptError:         c.noteAttemptError,
		Bindings:               siblingBindings,
		Attempt:                siblingAttempt,
		FlushErr:               c.FlushErr,
		DeferFlushOnExhaustion: true,
		DeferExhaustion:        true,
		Purpose:                routeRes.DispatchPurpose(c.Surface),
		Origin:                 routeRes.RescueOrigin(),
	})
	c.noteAttemptError(c.ProxyErr)
	c.SubscriptionPoolFailure = c.Credentials.IsSubscriptionPoolError(c.ProxyErr)
	c.Decision = siblingDecision
	c.Bindings = siblingBindings
	c.Marker = siblingMarker
	c.SiblingFailoverUsed = c.ProxyErr == nil
}

func (c *RescueChain) clientGone(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, io.ErrShortWrite) {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded) && (c.PreludeBuf == nil || !c.PreludeBuf.PreludeSent())
}

func (c *RescueChain) hideExhausted(ctx context.Context) {
	refusedEveryRoute := (c.SiblingRescueRan || c.WinnerIdx > 0) && upstreamStatus(c.ProxyErr) != 0 &&
		!isNonRetryableRouterRejection(c.ProxyErr) && !c.Overflow.IsContextOverflow(c.ProxyErr)
	if c.ProxyErr == nil || credentialFailure(ctx, c.ProxyErr) || !IsExhaustionFailure(c.ProxyErr) && !refusedEveryRoute {
		return
	}
	attrs := []any{
		"model", c.Decision.Model,
		"provider", c.Decision.Provider,
		"primary_model", c.PrimaryModel,
		"primary_provider", c.PrimaryProvider,
		"output_committed", preludeCommitted(c.PreludeBuf),
	}
	if preludeCommitted(c.PreludeBuf) {
		c.ProxyErr = ExhaustedCommitted(ctx, c.ProxyErr, attrs...)
		return
	}
	clearExhaustedHeaders(c.ContentSink)
	if c.ambiguousUpstreamSeen {
		c.ProxyErr = ExhaustedAmbiguous(ctx, c.ProxyErr, attrs...)
		return
	}
	c.ProxyErr = Exhausted(ctx, c.ProxyErr, attrs...)
}

func (c *RescueChain) ServedProvider(fallback string) string {
	if c.SubscriptionStateWinnerProvider != "" {
		return c.SubscriptionStateWinnerProvider
	} else if c.WinnerIdx >= 0 && c.WinnerIdx < len(c.Bindings) {
		return c.Bindings[c.WinnerIdx].Provider
	}
	return fallback
}

func (c *RescueChain) TranslationEligibleRequest() *router.Request {
	if c.RouteRes.TranslationEnabledProviders == nil {
		return c.Request
	}
	req := *c.Request
	req.EnabledProviders = c.RouteRes.TranslationEnabledProviders
	return &req
}
