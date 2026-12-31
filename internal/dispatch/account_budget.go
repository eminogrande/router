package dispatch

import (
	"context"
	"net/http"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
)

type accountBudget func(ctx context.Context, provider string) string

type refusedAccountWalk struct {
	budget   accountBudget
	callable func(provider string) bool
	refused  map[string]struct{}
}

func (w *refusedAccountWalk) afterRefusal(attemptCtx context.Context, provider string, err error, remaining []indexedTarget) {
	if w == nil || upstreamStatus(err) != http.StatusTooManyRequests {
		return
	}
	if requestcontext.CredentialsFromContext(attemptCtx) != nil {
		return
	}
	account := w.budget(attemptCtx, provider)
	if account == "" {
		return
	}
	if w.refused == nil {
		w.refused = make(map[string]struct{}, 1)
	}
	w.refused[account] = struct{}{}
	w.deferRefusedAccount(attemptCtx, remaining)
}

func (w *refusedAccountWalk) deferRefusedAccount(walkCtx context.Context, remaining []indexedTarget) {
	if len(remaining) == 0 {
		return
	}
	deferred := remaining[0].target
	if _, refused := w.refused[w.budget(walkCtx, deferred.Provider)]; !refused {
		return
	}
	for index := 1; index < len(remaining); index++ {
		candidate := remaining[index].target
		account := w.budget(walkCtx, candidate.Provider)
		if _, refused := w.refused[account]; account == "" || refused || !w.callable(candidate.Provider) {
			continue
		}
		remaining[0], remaining[index] = remaining[index], remaining[0]
		observability.FromContext(walkCtx).Info("Deferred a route on a refused account behind an independent account",
			"model", deferred.CatalogID,
			"deferred_provider", deferred.Provider,
			"preferred_provider", candidate.Provider)
		return
	}
}

func (f Fallback) refusedAccountWalk(clients *Clients, model string, cooling func(provider string) bool) *refusedAccountWalk {
	return &refusedAccountWalk{
		budget: f.deploymentAccountBudget(model),
		callable: func(provider string) bool {
			if cooling != nil && cooling(provider) {
				return false
			}
			_, err := clients.Client(provider)
			return err == nil
		},
	}
}

func (f Fallback) deploymentAccountBudget(model string) accountBudget {
	return func(attemptCtx context.Context, provider string) string {
		account, ok := providers.CodeFastUnlimitedAccount(provider)
		if !ok {
			return ""
		}
		if requestcontext.CredentialsFromContext(f.Credentials.InjectCredentials(attemptCtx, provider, model)) != nil {
			return ""
		}
		return account
	}
}
