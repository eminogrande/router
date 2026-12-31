package dispatch

import (
	"context"
	"errors"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

func WithRescueReserveLimit(limit time.Duration) Option {
	return func(e *Executor) { e.reserve = limit }
}

func (in *FailoverInputs) hasBackup(ctx context.Context, a Attempt, remaining []indexedTarget, clients *Clients) bool {
	if in.Prelude == nil || in.Origin != "" || requestcontext.ChatSponsor(ctx) != nil {
		return false
	}
	if key := requestcontext.CredentialsFromContext(ctx); key != nil && key.Source != requestcontext.SourceBYOK {
		return false
	}
	if in.siblingReady != nil && a.Target.Provider == in.InitialDecision.Provider && in.siblingReady(ctx, false) {
		return true
	}
	req := in.SubscriptionStateRequest
	if len(remaining) == 0 || req == nil || req.ForceModel != "" || req.ForceCluster != "" ||
		(req.RequestedModel != router.ModelAutomaticAlias && router.CanonicalRoutingModel(req.RequestedModel) != router.ModelAutomatic) {
		return false
	}
	for _, next := range remaining {
		p := next.target.Provider
		if p != a.Target.Provider {
			if _, err := clients.Client(p); err == nil {
				return true
			}
		}
	}
	return false
}

func (e *Executor) runAttempt(ctx context.Context, a Attempt, client providers.Client, t Transport, remaining []indexedTarget) error {
	err := e.attemptWithBackupReserve(ctx, a, client, t, remaining)
	if err != nil && t.deferRefusedAccount != nil {
		t.deferRefusedAccount(ctx, a, err, remaining)
	}
	return err
}

func (e *Executor) attemptWithBackupReserve(ctx context.Context, a Attempt, client providers.Client, t Transport, remaining []indexedTarget) error {
	deadline, ok := ctx.Deadline()
	if !ok || t.hasBackup == nil || t.committed() || !t.hasBackup(ctx, a, remaining, e.clients) {
		return t.Attempt(ctx, a, client)
	}
	left := time.Until(deadline)
	reserve := left / 3
	if e.reserve > 0 {
		reserve = min(reserve, e.reserve)
	}
	if reserve <= 0 {
		return t.Attempt(ctx, a, client)
	}
	child, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(left-reserve, func() {
		if !t.committed() {
			cancel(providers.ErrUpstreamOutputStall)
		}
	})
	defer timer.Stop()
	err := t.Attempt(child, a, client)
	if ctx.Err() == nil && errors.Is(err, context.Canceled) && errors.Is(context.Cause(child), providers.ErrUpstreamOutputStall) {
		return providers.ErrUpstreamOutputStall
	}
	return err
}
