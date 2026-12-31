package dispatch

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

// The four CodeFast Unlimited routes of one model: two protocol bindings per
// deployment account, in the order the catalog lists them.
func codeFastUnlimitedTargets() []inference.Target {
	return []inference.Target{
		{CatalogID: "qwen/qwen4-max", Provider: providers.ProviderCodeFastUnlimitedOpenAI, UpstreamID: "qwen4-max"},
		{CatalogID: "qwen/qwen4-max", Provider: providers.ProviderCodeFastUnlimitedAnthropic, UpstreamID: "qwen4-max"},
		{CatalogID: "qwen/qwen4-max", Provider: providers.ProviderCodeFastUnlimitedOpenAI2, UpstreamID: "qwen4-max"},
		{CatalogID: "qwen/qwen4-max", Provider: providers.ProviderCodeFastUnlimitedAnthropic2, UpstreamID: "qwen4-max"},
	}
}

type accountPlan struct {
	selected     inference.Target
	alternatives []inference.Target
}

func (p accountPlan) Purpose() inference.Purpose { return inference.PurposeHandoverSummary }
func (p accountPlan) DispatchClass() inference.DispatchClass {
	return inference.DispatchClassAuxiliaryInference
}
func (p accountPlan) PolicyID() inference.PolicyID             { return "handover-summary" }
func (p accountPlan) RegistryRevision() string                 { return "reg-1" }
func (p accountPlan) PolicyRevision() inference.PolicyRevision { return "pol-1" }
func (p accountPlan) SelectionStrategy() inference.SelectionStrategy {
	return inference.SelectionStrategyFixedCatalog
}
func (p accountPlan) SelectedTarget() inference.Target { return p.selected }
func (p accountPlan) AlternativeTargets() []inference.Target {
	return append([]inference.Target(nil), p.alternatives...)
}
func (p accountPlan) HardConstraints() []inference.Constraint     { return nil }
func (p accountPlan) SoftPreferences() []inference.SoftPreference { return nil }
func (p accountPlan) Budget() inference.BudgetSpec                { return inference.BudgetSpec{} }
func (p accountPlan) Provenance() inference.PlanProvenance        { return inference.PlanProvenance{} }

type accountClient struct{}

func (accountClient) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

func (accountClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

// deploymentAccounts answers the account a deployment-funded CodeFast Unlimited
// route draws on, and nothing for a route some other credential funds.
func deploymentAccounts(customerKeyed ...string) accountBudget {
	keyed := map[string]struct{}{}
	for _, provider := range customerKeyed {
		keyed[provider] = struct{}{}
	}
	return func(_ context.Context, provider string) string {
		if _, ok := keyed[provider]; ok {
			return ""
		}
		account, ok := providers.CodeFastUnlimitedAccount(provider)
		if !ok {
			return ""
		}
		return account
	}
}

func accountWalkFor(clients *Clients, budget accountBudget) *refusedAccountWalk {
	return &refusedAccountWalk{
		budget: budget,
		callable: func(provider string) bool {
			_, err := clients.Client(provider)
			return err == nil
		},
	}
}

func runCodeFastTargets(t *testing.T, clients map[string]providers.Client, budget accountBudget, outcomes map[string]error, targets []inference.Target) ([]string, error) {
	t.Helper()
	registry := NewClients(clients)
	executor, err := NewExecutor(registry, WithSleep(func(context.Context, time.Duration) error { return nil }))
	require.NoError(t, err)
	walk := accountWalkFor(registry, budget)
	var order []string
	transport := Transport{
		Attempt: func(_ context.Context, attempt Attempt, _ providers.Client) error {
			order = append(order, attempt.Target.Provider)
			return outcomes[attempt.Target.Provider]
		},
		deferRefusedAccount: func(attemptCtx context.Context, attempt Attempt, attemptErr error, remaining []indexedTarget) {
			walk.afterRefusal(attemptCtx, attempt.Target.Provider, attemptErr, remaining)
		},
	}
	_, runErr := executor.Run(context.Background(), inference.InvocationRequest{},
		accountPlan{selected: targets[0], alternatives: targets[1:]}, transport)
	return order, runErr
}

func accountRateLimited() error {
	return &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}
}

func codeFastUnlimitedClients() map[string]providers.Client {
	clients := map[string]providers.Client{}
	for _, target := range codeFastUnlimitedTargets() {
		clients[target.Provider] = accountClient{}
	}
	return clients
}

func allRefuse() map[string]error {
	return map[string]error{
		providers.ProviderCodeFastUnlimitedOpenAI:     accountRateLimited(),
		providers.ProviderCodeFastUnlimitedAnthropic:  accountRateLimited(),
		providers.ProviderCodeFastUnlimitedOpenAI2:    accountRateLimited(),
		providers.ProviderCodeFastUnlimitedAnthropic2: accountRateLimited(),
	}
}

// TestRunDefersTheRefusedAccountBehindAnIndependentAccount pins #568 at the walk:
// after a proven account-level 429 the other protocol binding of that account waits
// behind the independently funded account, and it is still asked when the earlier
// routes refuse.
func TestRunDefersTheRefusedAccountBehindAnIndependentAccount(t *testing.T) {
	order, err := runCodeFastTargets(t, codeFastUnlimitedClients(), deploymentAccounts(), allRefuse(), codeFastUnlimitedTargets())

	require.Error(t, err)
	assert.Equal(t, []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	}, order, "every route is still asked, the refused account's other protocol last")
}

// TestRunKeepsTheBindingOrderWithoutAnIndependentAccount pins #568 when no other
// account can answer: a sole account, or an alternative without a client.
func TestRunKeepsTheBindingOrderWithoutAnIndependentAccount(t *testing.T) {
	t.Run("sole account", func(t *testing.T) {
		order, err := runCodeFastTargets(t, codeFastUnlimitedClients(), deploymentAccounts(), allRefuse(), codeFastUnlimitedTargets()[:2])
		require.Error(t, err)
		assert.Equal(t, []string{
			providers.ProviderCodeFastUnlimitedOpenAI,
			providers.ProviderCodeFastUnlimitedAnthropic,
		}, order, "a sole account keeps the binding order")
	})
	t.Run("uncallable alternative", func(t *testing.T) {
		clients := codeFastUnlimitedClients()
		delete(clients, providers.ProviderCodeFastUnlimitedOpenAI2)
		delete(clients, providers.ProviderCodeFastUnlimitedAnthropic2)
		order, err := runCodeFastTargets(t, clients, deploymentAccounts(), allRefuse(), codeFastUnlimitedTargets())
		require.Error(t, err)
		assert.Equal(t, []string{
			providers.ProviderCodeFastUnlimitedOpenAI,
			providers.ProviderCodeFastUnlimitedAnthropic,
		}, order, "a route without a client buys no reordering")
	})
}

// TestRunDoesNotDeferForACustomerFundedAccount pins the scope of #568: a route a
// customer key funds draws on that key's own account, which the router cannot prove
// it shares with the account's other protocol binding.
func TestRunDoesNotDeferForACustomerFundedAccount(t *testing.T) {
	order, err := runCodeFastTargets(t, codeFastUnlimitedClients(),
		deploymentAccounts(providers.ProviderCodeFastUnlimitedOpenAI2, providers.ProviderCodeFastUnlimitedAnthropic2),
		allRefuse(), codeFastUnlimitedTargets())

	require.Error(t, err)
	assert.Equal(t, []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	}, order, "no proven shared account, no deferral")
}

// TestRunDoesNotDeferAfterACredentialCarriedRefusal pins the same scope on the
// refused route itself: an attempt a customer or client credential funded says
// nothing about a deployment account's budget.
func TestRunDoesNotDeferAfterACredentialCarriedRefusal(t *testing.T) {
	clients := NewClients(codeFastUnlimitedClients())
	walk := accountWalkFor(clients, deploymentAccounts())
	var order []string
	executor, err := NewExecutor(clients)
	require.NoError(t, err)
	transport := Transport{
		Prepare: func(ctx context.Context, _ Attempt) (context.Context, error) {
			return context.WithValue(ctx, requestcontext.CredentialsContextKey{},
				&requestcontext.Credentials{Provider: providers.ProviderCodeFastUnlimitedOpenAI, Source: requestcontext.SourceBYOK}), nil
		},
		Attempt: func(_ context.Context, attempt Attempt, _ providers.Client) error {
			order = append(order, attempt.Target.Provider)
			return accountRateLimited()
		},
		deferRefusedAccount: func(attemptCtx context.Context, attempt Attempt, attemptErr error, remaining []indexedTarget) {
			walk.afterRefusal(attemptCtx, attempt.Target.Provider, attemptErr, remaining)
		},
	}
	targets := codeFastUnlimitedTargets()
	_, err = executor.Run(context.Background(), inference.InvocationRequest{},
		accountPlan{selected: targets[0], alternatives: targets[1:]}, transport)

	require.Error(t, err)
	assert.Equal(t, []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	}, order)
}

// TestRunDoesNotDeferForAnotherRefusal pins the scope of #568 on the refusal: only
// an upstream 429 is the account's rate budget refusing.
func TestRunDoesNotDeferForAnotherRefusal(t *testing.T) {
	forbidden := &providers.UpstreamErrorResponse{Status: http.StatusForbidden}
	order, err := runCodeFastTargets(t, codeFastUnlimitedClients(), deploymentAccounts(), map[string]error{
		providers.ProviderCodeFastUnlimitedOpenAI:     forbidden,
		providers.ProviderCodeFastUnlimitedAnthropic:  forbidden,
		providers.ProviderCodeFastUnlimitedOpenAI2:    forbidden,
		providers.ProviderCodeFastUnlimitedAnthropic2: forbidden,
	}, codeFastUnlimitedTargets())

	require.Error(t, err)
	assert.Equal(t, []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	}, order)
}
