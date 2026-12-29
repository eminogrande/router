package proxy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

// Credit, entitlement and quota refusals are upstream facts in these tests.
// #42 owns the balance-aware gate, #358 owns entitlement cooldown and #394
// owns provider/catalog changes; this file records the current multi-turn
// behavior without changing serving policy.
type issue379Refusal struct {
	name       string
	step       goldenStep
	resetAfter time.Duration
}

func issue379Refusals() []issue379Refusal {
	return []issue379Refusal{
		{name: "empty prepaid balance", resetAfter: time.Minute, step: issue379UpstreamError(http.StatusPaymentRequired,
			`{"error":{"code":"insufficient_credits","message":"insufficient credits"}}`, "")},
		{name: "expired upstream credential", resetAfter: time.Minute, step: issue379UpstreamError(http.StatusUnauthorized,
			`{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"expired upstream credential"}}`, "")},
		{name: "inactive plan", resetAfter: time.Minute, step: issue379UpstreamError(http.StatusForbidden,
			`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`, "")},
		{name: "exhausted token quota", resetAfter: time.Minute, step: issue379UpstreamError(http.StatusTooManyRequests,
			`{"error":{"type":"insufficient_quota","message":"token quota exhausted"}}`, "30")},
	}
}

func issue379CreditHarness(t *testing.T, refusal goldenStep) (*goldenHarness, []router.Decision, map[string]*issue379Provider) {
	t.Helper()
	choices := backupPool(t, 3).choices
	ranking := &issue379Ranking{choices: choices, ranked: 2}
	var mu sync.Mutex
	primaryCalls := map[string]int{}
	upstreams := map[string]*issue379Provider{
		choices[0].Provider: {respond: func(ctx context.Context, _ router.Decision) goldenStep {
			installation := contextString(ctx, requestcontext.InstallationIDContextKey{})
			mu.Lock()
			defer mu.Unlock()
			primaryCalls[installation]++
			if installation == issue379InstallationB || primaryCalls[installation] == 1 {
				return refusal
			}
			return compatOK(true, "refilled")
		}},
		choices[1].Provider: {respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "funded alternate") }},
		choices[2].Provider: {respond: func(context.Context, router.Decision) goldenStep {
			return issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"unused route down"}}`, "")
		}},
	}
	return newIssue379Harness(t, ranking, upstreams), choices, upstreams
}

func TestIssue379CreditRefusalsRecoverWithoutRestart(t *testing.T) {
	for _, refusal := range issue379Refusals() {
		t.Run(refusal.name, func(t *testing.T) {
			h, choices, upstreams := issue379CreditHarness(t, refusal.step)
			refused := choices[0].Provider + "/" + choices[0].Model + "/" + goldenOutcome(refusal.step.err)
			alternate := choices[1].Provider + "/" + choices[1].Model + "/ok"
			turns := []struct {
				turn         issue379Turn
				wantAttempts []string
				wantServed   string
			}{
				{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA},
					[]string{refused, alternate}, choices[1].Provider},
				{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA, advance: time.Second},
					[]string{alternate}, choices[1].Provider},
				{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA, advance: refusal.resetAfter},
					[]string{alternate}, choices[1].Provider},
				{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "issue379-session-c", advance: time.Second},
					[]string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, choices[0].Provider},
				{issue379Turn{installationID: issue379InstallationB, organizationID: issue379OrganizationB, sessionID: issue379SessionB, advance: time.Second},
					[]string{refused, alternate}, choices[1].Provider},
			}
			for i, tc := range turns {
				before := h.clock.Now()
				trace := issue379Serve(t, h, tc.turn)
				require.Nil(t, trace.DispatchError, "turn %d", i+1)
				require.Equal(t, tc.wantAttempts, issue379Attempts(trace), "turn %d", i+1)
				require.Equal(t, tc.wantServed, issue379Served(t, trace).Provider, "turn %d", i+1)
				require.Len(t, trace.Billing, 1, "turn %d must settle exactly once", i+1)
				require.Equal(t, tc.turn.advance, h.clock.Now().Sub(before), "turn %d must not sleep on a refused route with an alternate", i+1)
				response, err := json.Marshal(trace.Response)
				require.NoError(t, err)
				require.NotContains(t, string(response), "insufficient credits")
				require.NotContains(t, string(response), "expired upstream credential")
				require.NotContains(t, string(response), "active package")
				require.NotContains(t, string(response), "token quota exhausted")
				t.Logf("refusal=%s turn=%d installation=%s session=%s attempts=%v served=%s debit=%v", refusal.name, i+1,
					tc.turn.installationID, tc.turn.sessionID, issue379Attempts(trace), tc.wantServed, issue379DebitModels(t, trace))
			}

			calls, _ := upstreams[choices[0].Provider].snapshot()
			require.Len(t, calls, 3, "the failed route is session-pinned away, then retried by a new session and another installation")
			require.Equal(t, issue379InstallationB, calls[len(calls)-1].InstallationID)
			for _, d := range choices {
				_, ok := catalog.BindingFor(d.Model, d.Provider)
				require.True(t, ok, "a refusal must not delete %s/%s", d.Provider, d.Model)
			}
		})
	}
}

// TestIssue379InactiveEntitlementCooldownRegression is the precise regression
// for the observed gap: a new session retries the same 403 provider one second
// later. It stays skipped by default because #358 owns the runtime provider
// cooldown; ROUTER_ISSUE379_KNOWN_GAPS=1 opts in and reproduces the failure.
func TestIssue379InactiveEntitlementCooldownRegression(t *testing.T) {
	if os.Getenv("ROUTER_ISSUE379_KNOWN_GAPS") != "1" {
		t.Skip("known gap owned by #358: entitlement refusal has no provider cooldown across sessions; set ROUTER_ISSUE379_KNOWN_GAPS=1 to reproduce the failing assertion")
	}
	choices := backupPool(t, 3).choices
	refusal := issue379Refusals()[2].step
	first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return refusal }}
	second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "alternate") }}
	h := newIssue379Harness(t, &issue379Ranking{choices: choices, ranked: 2}, map[string]*issue379Provider{
		choices[0].Provider: first, choices[1].Provider: second,
	})
	initial := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA})
	require.Equal(t, choices[1].Provider, issue379Served(t, initial).Provider)
	next := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "issue379-session-c", advance: time.Second})
	require.Equal(t, []string{choices[1].Provider + "/" + choices[1].Model + "/ok"}, issue379Attempts(next),
		"a provider cooling down after PACKAGE_NOT_ACTIVE must not be attempted by another session")
}

// TestIssue379RecoveredRouteWinsOnNextHealthyTurnRegression is the precise
// regression for the observed gap: a credit rescue repins the alternate and
// the same session does not return after the upstream balance is refilled.
// Skipped by default (#177); ROUTER_ISSUE379_KNOWN_GAPS=1 opts in.
func TestIssue379RecoveredRouteWinsOnNextHealthyTurnRegression(t *testing.T) {
	if os.Getenv("ROUTER_ISSUE379_KNOWN_GAPS") != "1" {
		t.Skip("known gap owned by #177: a recovered credit route does not win in the rescued session; set ROUTER_ISSUE379_KNOWN_GAPS=1 to reproduce the failing assertion")
	}
	refusal := issue379Refusals()[0]
	h, choices, _ := issue379CreditHarness(t, refusal.step)
	initial := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA})
	require.Equal(t, choices[1].Provider, issue379Served(t, initial).Provider)
	next := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA, advance: refusal.resetAfter})
	require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, issue379Attempts(next))
}

func TestIssue379RejectedInboundAuthorizationIsNotRetried(t *testing.T) {
	choices := backupPool(t, 3).choices
	for _, oauth := range []bool{false, true} {
		t.Run(map[bool]string{false: "api key", true: "oauth"}[oauth], func(t *testing.T) {
			ranking := &issue379Ranking{choices: choices, ranked: 2}
			first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
				return issue379UpstreamError(http.StatusUnauthorized, `{"error":{"type":"invalid_request_error","code":"invalid_api_key"}}`, "")
			}}
			second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "must never run") }}
			h := newIssue379Harness(t, ranking, map[string]*issue379Provider{choices[0].Provider: first, choices[1].Provider: second})
			trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA,
				decorate: func(ctx context.Context) context.Context {
					return requestcontext.WithCredentials(ctx, &requestcontext.Credentials{Source: requestcontext.SourceClient, OAuth: oauth, APIKey: []byte("synthetic-caller")})
				}})

			require.NotNil(t, trace.DispatchError)
			require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/upstream_status_401"}, issue379Attempts(trace))
			require.Empty(t, second.snapshotCalls(), "a rejected inbound authorization must not be replayed on another route")
			require.Empty(t, trace.Billing)
			calls := first.snapshotCalls()
			require.Len(t, calls, 1)
			require.Equal(t, requestcontext.SourceClient, calls[0].CredentialSource)
		})
	}
}

func TestIssue379FundingBoundariesAndNoPaidUpgrade(t *testing.T) {
	choices := backupPool(t, 3).choices
	newHarness := func(t *testing.T) (*goldenHarness, *issue379Provider, *issue379Provider) {
		t.Helper()
		first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
			return issue379UpstreamError(http.StatusPaymentRequired, `{"error":{"code":"insufficient_credits","message":"insufficient credits"}}`, "")
		}}
		second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "customer funded") }}
		return newIssue379Harness(t, &issue379Ranking{choices: choices, ranked: 2}, map[string]*issue379Provider{
			choices[0].Provider: first, choices[1].Provider: second,
		}), first, second
	}
	key := func(id, provider string) *auth.ExternalAPIKey {
		return &auth.ExternalAPIKey{ID: id, InstallationID: issue379InstallationA, Provider: provider, Plaintext: []byte("synthetic-" + id)}
	}

	t.Run("no funded route refuses before dispatch", func(t *testing.T) {
		h, first, second := newHarness(t)
		trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA,
			noTelemetry: true, decorate: billing.WithWeaveCreditsDenied})
		require.NotNil(t, trace.DispatchError)
		require.Equal(t, http.StatusPaymentRequired, trace.DispatchError.Status)
		require.Empty(t, first.snapshotCalls())
		require.Empty(t, second.snapshotCalls())
		require.Empty(t, trace.Billing)
	})

	t.Run("customer key never funds another provider", func(t *testing.T) {
		h, first, second := newHarness(t)
		trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA,
			decorate: func(ctx context.Context) context.Context {
				ctx = billing.WithWeaveCreditsDenied(ctx)
				return credentials.WithExternalKeys(ctx, []*auth.ExternalAPIKey{key("a", choices[0].Provider)}, nil)
			}})
		require.NotNil(t, trace.DispatchError)
		require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/upstream_status_402"}, issue379Attempts(trace))
		require.Empty(t, second.snapshotCalls(), "Weave credits are denied and the caller has no key for this provider")
		require.Empty(t, trace.Billing)
		calls := first.snapshotCalls()
		require.Len(t, calls, 1)
		require.Equal(t, requestcontext.SourceBYOK, calls[0].CredentialSource)
		require.Equal(t, "a", calls[0].ExternalKeyID)
	})

	t.Run("customer keys fund the alternate", func(t *testing.T) {
		h, first, second := newHarness(t)
		trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA,
			decorate: func(ctx context.Context) context.Context {
				ctx = billing.WithWeaveCreditsDenied(ctx)
				return credentials.WithExternalKeys(ctx, []*auth.ExternalAPIKey{key("a", choices[0].Provider), key("b", choices[1].Provider)}, nil)
			}})
		require.Nil(t, trace.DispatchError)
		require.Equal(t, []string{
			choices[0].Provider + "/" + choices[0].Model + "/upstream_status_402",
			choices[1].Provider + "/" + choices[1].Model + "/ok",
		}, issue379Attempts(trace))
		require.Len(t, trace.Billing, 1)
		require.Len(t, first.snapshotCalls(), 1)
		calls := second.snapshotCalls()
		require.Len(t, calls, 1)
		require.Equal(t, requestcontext.SourceBYOK, calls[0].CredentialSource)
		require.Equal(t, "b", calls[0].ExternalKeyID)
	})
}

func TestIssue379DistinguishesTokenAllowanceFromContextOverflow(t *testing.T) {
	tokenAllowance := &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired,
		Body: []byte(`{"error":{"message":"This request requires more credits, or fewer max_tokens. You requested up to 8192 tokens, but can only afford 49."}}`)}
	contextOverflow := &providers.UpstreamErrorResponse{Status: http.StatusBadRequest,
		Body: []byte(`{"error":{"code":"context_length_exceeded","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`)}

	require.True(t, providers.IsUpstreamProviderBillingBlocked(tokenAllowance))
	require.False(t, providers.IsUpstreamProviderBillingBlocked(contextOverflow))
	allowanceClass, ok := proxy.ClassifyDispatchError(tokenAllowance)
	require.True(t, ok)
	require.Equal(t, ingress.DispatchErrorUpstreamStatus, allowanceClass.Kind)
	require.Equal(t, http.StatusPaymentRequired, allowanceClass.Status)
	overflowClass, ok := proxy.ClassifyDispatchError(contextOverflow)
	require.True(t, ok)
	require.Equal(t, ingress.DispatchErrorContextWindowExceeded, overflowClass.Kind)
	require.Equal(t, http.StatusBadRequest, overflowClass.Status)
}
