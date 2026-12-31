package dispatch

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"weave-os/router/internal/jsonpath"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

type AutoRecovery struct {
	Providers   func() map[string]string
	Deployments func() map[string]string

	More             func(context.Context, map[string]struct{}, map[string]string) (routes []router.Decision, exhausted bool)
	Allowed          func(context.Context, router.Decision) bool
	SavedKeys        bool
	SavedModels      []string
	enabled          map[string]string
	tried            map[string]struct{}
	deployedTried    map[string]struct{}
	pending          []router.Decision
	extended         bool
	disabled         bool
	deploymentsSaved bool
	savedDeployments func() map[string]string
	savedKeyMode     bool
}

func (a *AutoRecovery) mark(model string) {
	if a.tried == nil {
		a.tried = make(map[string]struct{})
	}
	a.tried[model] = struct{}{}
}

func (a *AutoRecovery) providers() map[string]string {
	if a.enabled == nil {
		a.enabled = a.Providers()
	}
	return a.enabled
}

func providerKeyRejected(err error) bool {
	var response *providers.UpstreamErrorResponse
	return errors.As(err, &response) && response.Status == http.StatusUnauthorized &&
		!response.BodyCapped && jsonpath.ValidBytes(response.Body) && jsonpath.GetBytes(response.Body, "error.code").Str == "invalid_api_key"
}

func (a *AutoRecovery) observe(ctx context.Context, attempt Attempt, err error) {
	if a == nil || a.disabled || err == nil {
		return
	}
	a.mark(attempt.Target.CatalogID)
	key := requestcontext.CredentialsFromContext(ctx)
	if a.Deployments != nil && key == nil {
		if a.deployedTried == nil {
			a.deployedTried = make(map[string]struct{})
		}
		a.deployedTried[attempt.Target.CatalogID] = struct{}{}
	} else if a.Deployments != nil && providers.CustomProtocol(attempt.Target.Provider) != "" && !slices.Contains(a.SavedModels, attempt.Target.CatalogID) {
		a.SavedModels = append(a.SavedModels, attempt.Target.CatalogID)
	}
	if providerKeyRejected(err) {
		observability.FromContext(ctx).Warn("Auto route refused the provider key; the walk carries on",
			"model", attempt.Target.CatalogID,
			"provider", attempt.Target.Provider,
			"upstream_status", upstreamStatus(err),
			"refusal_reason", "provider_key")
	}
}

func (a *AutoRecovery) skip(provider string) bool {
	if a == nil || !a.extended {
		return false
	}
	_, ok := a.providers()[provider]
	return !ok
}

func (a *AutoRecovery) skipSibling(d router.Decision) bool {
	if a == nil {
		return false
	}
	a.mark(d.Model)
	return a.skip(d.Provider)
}

func (a *AutoRecovery) cooling(provider string) bool {
	return a.skip(provider)
}

func (a *AutoRecovery) next(ctx context.Context) []router.Decision {
	if a == nil || a.disabled {
		return nil
	}
	if a.pending == nil {
		var exhausted bool
		a.pending, exhausted = a.More(ctx, a.tried, a.providers())
		if len(a.pending) == 0 && !exhausted {
			a.disabled = true
		}
	}
	return a.pending
}

func (a *AutoRecovery) takeNext(ctx context.Context) []router.Decision {
	order := a.next(ctx)
	if len(order) == 0 && !a.disabled && a.Deployments != nil {
		if !a.deploymentsSaved {
			a.deploymentsSaved = true
			a.savedDeployments = a.Deployments
			a.savedKeyMode = a.SavedKeys
		}
		a.enabled = a.Deployments()
		a.Deployments = nil
		a.SavedKeys = false
		a.tried = a.deployedTried
		order, _ = a.More(ctx, a.tried, a.enabled)
	}
	a.pending = nil
	a.extended = true
	return order
}

func (a *AutoRecovery) rewalk() {
	if a == nil {
		return
	}
	a.tried = nil
	a.deployedTried = nil
	a.SavedModels = nil
	a.pending = nil
	a.enabled = nil
	a.disabled = false
	if a.deploymentsSaved {
		a.Deployments = a.savedDeployments
		a.SavedKeys = a.savedKeyMode
	}
}

func (c *RescueChain) canTrySibling() bool {
	err := c.ProxyErr
	if err == nil || preludeCommitted(c.PreludeBuf) || isNonRetryableRouterRejection(err) {
		return false
	}
	return true
}

func (c *RescueChain) trySiblings(ctx context.Context, order []router.Decision, overflow bool) {
	tried, left := 0, 0
	defer func() { c.logLoopStop(tried, left) }()
	retry := c.autoRetry()
	retry.noteFailure(c.PrimaryFailureErr)
	retry.noteFailure(c.ProxyErr)
	baseOrder := order
	for {
		var done bool
		tried, left, done = c.walkSiblingRound(ctx, order, tried, overflow, retry)
		if done || overflow || !c.canRetryAuto(ctx, retry) || !retry.wait(ctx) || !c.canTrySibling() {
			return
		}
		c.Log.Warn("Auto route walk exhausted after a transient upstream failure; walking every route again",
			"failed_model", c.Decision.Model,
			"failed_provider", c.Decision.Provider,
			"upstream_status", providers.UpstreamStatus(c.ProxyErr),
			"retry_after_seconds", int(retry.remaining().Seconds()),
			"err", c.ProxyErr)
		retry.beginRound()
		order = c.nextAutoRound(ctx, baseOrder)
		if len(order) == 0 {
			return
		}
	}
}

func (c *RescueChain) walkSiblingRound(ctx context.Context, order []router.Decision, tried int, overflow bool, retry *autoRetryWait) (int, int, bool) {
	for len(order) > 0 {
		for i, d := range order {
			left := len(order) - i
			if !c.canTrySibling() {
				return tried, left, true
			}
			if c.Auto.skipSibling(d) {
				c.Log.Info("Auto skipped unavailable route", "model", d.Model, "provider", d.Provider, "reason", "ineligible_credential")
				continue
			}
			if c.Auto != nil && c.Auto.extended {
				c.customerKeyOnly = c.Auto.SavedKeys
			}
			c.dispatchSibling(ctx, d, order[i+1:])
			retry.noteFailure(c.ProxyErr)
			tried++
		}
		if overflow || c.Auto == nil || preludeCommitted(c.PreludeBuf) || !c.canExtendAuto() {
			return tried, 0, false
		}
		if !c.Routing.AutoRescueAllowed(ctx) {
			return tried, 0, true
		}
		order = c.Auto.takeNext(ctx)
	}
	return tried, 0, false
}

func (c *RescueChain) nextAutoRound(ctx context.Context, baseOrder []router.Decision) []router.Decision {
	if c.Auto != nil {
		c.Auto.rewalk()
		return c.Auto.takeNext(ctx)
	}
	var round []router.Decision
	if c.PrimaryDecision.Model != "" {
		round = append(round, c.PrimaryDecision)
	}
	for _, d := range baseOrder {
		if d.Model == c.PrimaryDecision.Model && d.Provider == c.PrimaryDecision.Provider {
			continue
		}
		round = append(round, d)
	}
	return round
}

func (c *RescueChain) canRetryAuto(ctx context.Context, retry *autoRetryWait) bool {
	if c.Credentials != nil && c.Credentials.IsSubscriptionPoolError(c.ProxyErr) && !recoverableSubscriptionPoolFailure(c.ProxyErr) {
		return false
	}
	return retry != nil && retry.transientSeen && ctx.Err() == nil &&
		(c.AutoRetry.Enabled || c.Auto != nil) &&
		c.canExtendAuto() && c.Routing.AutoRescueAllowed(ctx)
}

const (
	loopStopNoRouteLeft       = "no_route_left"
	loopStopAnswerSent        = "answer_already_sent"
	loopStopTerminalRejection = "non_retryable_rejection"
)

func (c *RescueChain) logLoopStop(tried, left int) {
	c.Log.Info("Failover loop stopped",
		"routes_tried", tried,
		"routes_left", left,
		"reason", c.loopStopReason())
}

func (c *RescueChain) loopStopReason() string {
	switch {
	case c.ProxyErr == nil || preludeCommitted(c.PreludeBuf):
		return loopStopAnswerSent
	case isNonRetryableRouterRejection(c.ProxyErr):
		return loopStopTerminalRejection
	default:
		return loopStopNoRouteLeft
	}
}

func (c *RescueChain) canExtendAuto() bool {
	err := c.ProxyErr
	if err == nil || isNonRetryableRouterRejection(err) {
		return false
	}
	return true
}
