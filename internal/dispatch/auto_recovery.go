package dispatch

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

type AutoRecovery struct {
	Providers   func() map[string]string
	Deployments func() map[string]string

	More          func(context.Context, map[string]struct{}, map[string]string) (routes []router.Decision, exhausted bool)
	Allowed       func(context.Context, router.Decision) bool
	SavedKeys     bool
	SavedModels   []string
	enabled       map[string]string
	tried         map[string]struct{}
	deployedTried map[string]struct{}
	pending       []router.Decision
	rejected      bool
	extended      bool
	disabled      bool
}

func (a *AutoRecovery) respectBudget(limit int) {
	if a != nil && limit > 0 {
		a.disabled = true
	}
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

func invalidProviderKey(err error) bool {
	var response *providers.UpstreamErrorResponse
	return errors.As(err, &response) && response.Status == http.StatusUnauthorized &&
		!response.BodyCapped && gjson.ValidBytes(response.Body) && gjson.GetBytes(response.Body, "error.code").Str == "invalid_api_key"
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
	if !invalidProviderKey(err) || ctx.Err() != nil || isNonRetryableRouterRejection(err) {
		return
	}
	if a.SavedKeys && (key == nil || key.Source != requestcontext.SourceBYOK || key.OAuth || key.CredentialError != nil) ||
		!a.SavedKeys && key != nil {
		a.disabled = true
		return
	}
	a.rejected = true
	for provider, id := range a.providers() {
		if provider == attempt.Target.Provider || key != nil && id != "" && key.ExternalKeyID == id {
			delete(a.enabled, provider)
		}
	}
}

func (a *AutoRecovery) keyFailure(err error) bool {
	return a != nil && !a.disabled && a.rejected && !isNonRetryableRouterRejection(err) && invalidProviderKey(err)
}

func (a *AutoRecovery) skip(provider string) bool {
	if a == nil || !a.rejected && !a.extended {
		return false
	}
	_, ok := a.providers()[provider]
	return !ok
}

func (a *AutoRecovery) skipSibling(ctx context.Context, d router.Decision) bool {
	if a == nil {
		return false
	}
	a.mark(d.Model)
	return a.skip(d.Provider) || a.rejected && !a.Allowed(ctx, d)
}

func (a *AutoRecovery) cooling(ctx context.Context, provider string) bool {
	return requestcontext.TurnCreditBlocked(ctx, provider) || a.skip(provider)
}

func (a *AutoRecovery) next(ctx context.Context) []router.Decision {
	if a == nil || a.disabled || ctx.Err() != nil {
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
	if len(order) == 0 && !a.disabled && !a.rejected && a.Deployments != nil && ctx.Err() == nil {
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

func (c *RescueChain) canTrySibling(ctx context.Context) bool {
	err := c.ProxyErr
	if err == nil || preludeCommitted(c.PreludeBuf) || ctx.Err() != nil || errors.Is(err, context.Canceled) || isNonRetryableRouterRejection(err) {
		return false
	}
	status := providers.UpstreamStatus(err)
	if status == http.StatusForbidden && (c.Auto != nil || c.automaticRoute(ctx)) {
		return providers.IsUpstreamProviderBillingBlocked(err) || c.automaticRoute(ctx) && autoRouteFailure(err)
	}
	var response *providers.UpstreamErrorResponse
	if status == http.StatusBadRequest && errors.As(err, &response) && upstreamDenial(response) {
		return false
	}
	return c.Auto == nil || status != http.StatusUnauthorized || c.Auto.keyFailure(err)
}

func (c *RescueChain) trySiblings(ctx context.Context, order []router.Decision, overflow bool) {
	for len(order) > 0 {
		for i, d := range order {
			if !c.canTrySibling(ctx) {
				return
			}
			if c.Auto.skipSibling(ctx, d) {
				c.Log.Info("Auto skipped unavailable route", "model", d.Model, "provider", d.Provider, "reason", "ineligible_credential")
				continue
			}
			if c.Auto != nil && (c.Auto.rejected || c.Auto.extended) {
				c.customerKeyOnly = c.Auto.SavedKeys
			}
			c.dispatchSibling(ctx, d, order[i+1:])
		}
		if overflow || c.Auto == nil || preludeCommitted(c.PreludeBuf) || ctx.Err() != nil || !c.canExtendAuto(ctx) {
			return
		}
		order = c.Auto.takeNext(ctx)
	}
}

func (c *RescueChain) canExtendAuto(ctx context.Context) bool {
	err := c.ProxyErr
	return err != nil && !isNonRetryableRouterRejection(err) &&
		(isRetryableDispatchFailure(err) || providers.IsUpstreamModelNotFound(err) || providers.IsUpstreamProviderBillingBlocked(err) ||
			c.Auto.keyFailure(err) || c.automaticRoute(ctx) && autoRouteFailure(err) || c.autoUpstreamOverflow(ctx))
}
