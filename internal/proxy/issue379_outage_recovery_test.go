package proxy_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func TestIssue379LastCallableRouteBeyondShortRanking(t *testing.T) {
	choices := issue379RoutePool(t)
	h, ranking, upstreams := issue379LastRouteHarness(t, compatOK(true, "last route served"))
	before := h.clock.Now()
	trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA})
	elapsed := h.clock.Now().Sub(before)

	require.Nil(t, trace.DispatchError)
	require.Equal(t, []string{
		providers.ProviderFireworks + "/" + goldenCompatModel + "/upstream_status_503",
		providers.ProviderOpenRouter + "/" + goldenCompatModel + "/upstream_status_429",
		providers.ProviderFireworks + "/deepseek/deepseek-v4.1-flash-1214/upstream_status_503",
		choices[2].Provider + "/" + choices[2].Model + "/error: read tcp: i/o timeout",
		choices[2].Provider + "/" + choices[2].Model + "/error: read tcp: i/o timeout",
		choices[2].Provider + "/" + choices[2].Model + "/error: read tcp: i/o timeout",
		choices[3].Provider + "/" + choices[3].Model + "/upstream_status_503",
		providers.ProviderOpenRouter + "/" + choices[3].Model + "/upstream_status_429",
		choices[4].Provider + "/" + choices[4].Model + "/upstream_status_403",
		choices[5].Provider + "/" + choices[5].Model + "/ok",
	}, issue379Attempts(trace))
	require.Equal(t, 750*time.Millisecond, elapsed, "with another route available, Retry-After must not delay rescue")
	require.Equal(t, choices[5].Provider, issue379Served(t, trace).Provider)
	require.Equal(t, choices[5].Model, issue379Served(t, trace).Model)
	require.Equal(t, []string{choices[5].Model}, issue379DebitModels(t, trace), "one answer, one settlement")

	requests, decisions := ranking.snapshot()
	require.GreaterOrEqual(t, len(requests), 2, "the short ranking must be rescored to reach the last route")
	require.Len(t, decisions[0].Metadata.CandidateModels, 2)
	require.NotContains(t, decisions[0].Metadata.CandidateModels, choices[5].Model)
	for _, d := range choices {
		_, ok := catalog.BindingFor(d.Model, d.Provider)
		require.True(t, ok, "an infrastructure failure must not remove %s/%s from the catalog", d.Provider, d.Model)
	}
	for _, event := range trace.PinEvents {
		require.NotContains(t, []string{"disable_provider", "expire_and_demote_model", "expire_and_cool_down_model"}, event.Op,
			"an infrastructure failure must not demote quality or disable a route")
	}
	for _, provider := range upstreams {
		calls, _ := provider.snapshot()
		for _, call := range calls {
			require.Equal(t, issue379InstallationA, call.InstallationID)
		}
	}
	t.Logf("attempts=%v served=%s/%s elapsed=%s debits=%v", issue379Attempts(trace), choices[5].Provider, choices[5].Model, elapsed, issue379DebitModels(t, trace))
}

func TestIssue379AllRoutesRefused(t *testing.T) {
	choices := issue379RoutePool(t)
	h, _, _ := issue379LastRouteHarness(t, issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"last route down"}}`, ""))
	trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA})

	require.NotNil(t, trace.DispatchError)
	require.Empty(t, trace.Billing, "a total failure must not settle usage")
	// Distinct bindings, not providers: a shared provider can host two bindings
	// of one model, and one model exists only on the down provider. Set equality
	// proves each was attempted regardless of how many retries each took.
	expected := map[string]bool{}
	for _, d := range choices {
		expected[d.Provider+"/"+d.Model] = true
	}
	for _, d := range []router.Decision{
		{Model: goldenCompatModel, Provider: providers.ProviderOpenRouter},
		{Model: choices[3].Model, Provider: providers.ProviderOpenRouter},
		// The last ranked route also refuses here, so its alternate binding is
		// walked too (unlike the success case in the test above).
		{Model: choices[5].Model, Provider: providers.ProviderOpenRouter},
	} {
		_, ok := catalog.BindingFor(d.Model, d.Provider)
		require.True(t, ok, "expected binding must exist in the catalog: %s/%s", d.Provider, d.Model)
		expected[d.Provider+"/"+d.Model] = true
	}
	attempted := map[string]bool{}
	for _, attempt := range trace.Attempts {
		require.NotEqual(t, "ok", attempt.Outcome)
		attempted[attempt.Provider+"/"+attempt.Model] = true
	}
	require.Equal(t, expected, attempted, "every distinct callable binding must refuse before the walk ends")
}

func TestIssue379RetryAfterWaitsOnlyForASoleRoute(t *testing.T) {
	sole := router.Decision{Model: "deepseek/deepseek-v4.1-flash-1214", Provider: providers.ProviderFireworks, Reason: "auto"}
	for _, tc := range []struct {
		name         string
		transient    bool
		alternate    bool
		wantAttempts []string
		wantElapsed  time.Duration
		wantServed   string
	}{
		{name: "default ignores retry after", wantAttempts: []string{
			providers.ProviderFireworks + "/" + sole.Model + "/upstream_status_429",
			providers.ProviderFireworks + "/" + sole.Model + "/ok",
		}, wantElapsed: 250 * time.Millisecond, wantServed: providers.ProviderFireworks},
		{name: "transient sole route waits", transient: true, wantAttempts: []string{
			providers.ProviderFireworks + "/" + sole.Model + "/upstream_status_429",
			providers.ProviderFireworks + "/" + sole.Model + "/ok",
		}, wantElapsed: 4 * time.Second, wantServed: providers.ProviderFireworks},
		{name: "transient alternate route rescues immediately", transient: true, alternate: true, wantAttempts: []string{
			providers.ProviderFireworks + "/" + sole.Model + "/upstream_status_429",
			providers.ProviderOpenRouter + "/" + goldenCompatModel + "/ok",
		}, wantServed: providers.ProviderOpenRouter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			choices := []router.Decision{sole}
			upstreams := map[string]*issue379Provider{providers.ProviderFireworks: {}}
			calls := 0
			upstreams[providers.ProviderFireworks].respond = func(context.Context, router.Decision) goldenStep {
				calls++
				if calls == 1 {
					return issue379UpstreamError(http.StatusTooManyRequests, `{"error":{"message":"retry after four seconds"}}`, "4")
				}
				return compatOK(true, "retry served")
			}
			if tc.alternate {
				choices = append(choices, router.Decision{Model: goldenCompatModel, Provider: providers.ProviderOpenRouter, Reason: "auto"})
				upstreams[providers.ProviderOpenRouter] = &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "alternate served") }}
			}
			h := newIssue379Harness(t, &issue379Ranking{choices: choices, ranked: len(choices)}, upstreams)
			if tc.transient {
				h.svc.WithTransientRateLimit(true, 45)
			}
			before := h.clock.Now()
			trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA})

			require.Nil(t, trace.DispatchError)
			require.Equal(t, tc.wantAttempts, issue379Attempts(trace))
			require.Equal(t, tc.wantElapsed, h.clock.Now().Sub(before))
			require.Equal(t, tc.wantServed, issue379Served(t, trace).Provider)
			require.Len(t, trace.Billing, 1)
		})
	}
}

func TestIssue379CommittedStreamAndCancellationStopTheWalk(t *testing.T) {
	primary := router.Decision{Model: goldenCompatModel, Provider: providers.ProviderFireworks, Reason: "auto"}
	frames := goldenCompatStream(goldenCompatWire, "partial")
	for _, tc := range []struct {
		name    string
		first   goldenStep
		outcome string
	}{
		{name: "committed", first: goldenStep{status: http.StatusOK, headers: map[string]string{"Content-Type": "text/event-stream"}, frames: frames[:2], err: io.ErrUnexpectedEOF}, outcome: "error: unexpected EOF"},
		{name: "cancelled", first: goldenStep{cancel: true}, outcome: "client_canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ranking := &issue379Ranking{choices: []router.Decision{primary}, ranked: 1}
			fireworks := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return tc.first }}
			openRouter := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "must never run") }}
			h := newIssue379Harness(t, ranking, map[string]*issue379Provider{
				providers.ProviderFireworks: fireworks, providers.ProviderOpenRouter: openRouter,
			})
			trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA})

			require.Equal(t, providers.ProviderFireworks+"/"+goldenCompatModel+"/"+tc.outcome, issue379Attempts(trace)[0])
			if tc.name == "committed" {
				require.Equal(t, []string{providers.ProviderFireworks + "/" + goldenCompatModel + "/" + tc.outcome}, issue379Attempts(trace))
				require.Empty(t, openRouter.snapshotCalls(), "no route may replay a committed turn")
			}
			for _, attempt := range trace.Attempts {
				require.Equal(t, tc.outcome, attempt.Outcome, "cancellation must not produce a later answer")
			}
			require.Empty(t, trace.Billing, "an unterminated stream has no duplicate settlement")
			require.NotNil(t, trace.DispatchError)
		})
	}
}

func TestIssue379OutageRecoveryAcrossTurnsAndInstallations(t *testing.T) {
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
			if installation == issue379InstallationB || primaryCalls[installation] == 2 || primaryCalls[installation] == 3 {
				return issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"temporary outage"}}`, "")
			}
			return compatOK(true, "primary")
		}},
		choices[1].Provider: {respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "backup") }},
		choices[2].Provider: {respond: func(context.Context, router.Decision) goldenStep {
			return issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"unused route down"}}`, "")
		}},
	}
	h := newIssue379Harness(t, ranking, upstreams)
	turns := []struct {
		turn         issue379Turn
		wantAttempts []string
		wantServed   router.Decision
	}{
		{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA},
			[]string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, choices[0]},
		{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA, advance: time.Minute},
			[]string{choices[0].Provider + "/" + choices[0].Model + "/upstream_status_503", choices[1].Provider + "/" + choices[1].Model + "/ok"}, choices[1]},
		{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA, advance: time.Minute},
			[]string{choices[0].Provider + "/" + choices[0].Model + "/upstream_status_503", choices[1].Provider + "/" + choices[1].Model + "/ok"}, choices[1]},
		{issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA, advance: time.Minute},
			[]string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, choices[0]},
		{issue379Turn{installationID: issue379InstallationB, organizationID: issue379OrganizationB, sessionID: issue379SessionB, advance: time.Second},
			[]string{choices[0].Provider + "/" + choices[0].Model + "/upstream_status_503", choices[1].Provider + "/" + choices[1].Model + "/ok"}, choices[1]},
	}
	var total []string
	for i, tc := range turns {
		before := h.clock.Now()
		trace := issue379Serve(t, h, tc.turn)
		elapsed := h.clock.Now().Sub(before)
		require.Nil(t, trace.DispatchError, "turn %d", i+1)
		require.Equal(t, tc.wantAttempts, issue379Attempts(trace), "turn %d", i+1)
		require.Equal(t, tc.wantServed.Provider, issue379Served(t, trace).Provider, "turn %d", i+1)
		require.Equal(t, []string{tc.wantServed.Model}, issue379DebitModels(t, trace), "turn %d", i+1)
		require.Equal(t, tc.turn.advance, elapsed, "turn %d: no wall-clock sleep or hidden cooldown", i+1)
		for _, event := range trace.PinEvents {
			require.NotContains(t, []string{"disable_provider", "expire_and_demote_model", "expire_and_cool_down_model"}, event.Op,
				"turn %d: an infrastructure outage must not demote quality or disable a route", i+1)
		}
		total = append(total, issue379DebitModels(t, trace)...)
		t.Logf("turn=%d installation=%s attempts=%v served=%s/%s elapsed=%s debit=%v", i+1, tc.turn.installationID,
			issue379Attempts(trace), tc.wantServed.Provider, tc.wantServed.Model, elapsed, issue379DebitModels(t, trace))
	}
	require.Len(t, total, len(turns), "every served turn settles exactly once")
	require.Equal(t, []int{4, 1}, []int{primaryCalls[issue379InstallationA], primaryCalls[issue379InstallationB]})

	calls, _ := upstreams[choices[0].Provider].snapshot()
	require.Equal(t, issue379InstallationB, calls[len(calls)-1].InstallationID, "another installation must not inherit installation A's session state")
	require.Equal(t, issue379OrganizationB, calls[len(calls)-1].OrganizationID)
	// The ranking fake assigns fixed candidate scores, so asserting their values
	// would be tautological and says nothing about production learning. Outage
	// safety is pinned above through pin events (no demotion/disable) and below
	// through intact catalog bindings.
	for _, d := range choices {
		_, ok := catalog.BindingFor(d.Model, d.Provider)
		require.True(t, ok, "recovery must not delete %s/%s", d.Provider, d.Model)
	}
}

func TestIssue379ListingFailureDoesNotHideHealthyInference(t *testing.T) {
	choice := backupPool(t, 3).choices[0]
	listingErr := errors.New("synthetic model listing offline")
	for _, tc := range []struct {
		name       string
		listingErr error
		respond    goldenStep
		wantServe  bool
	}{
		{name: "listing down inference healthy", listingErr: listingErr, respond: compatOK(true, "inference healthy"), wantServe: true},
		{name: "listing healthy inference down", respond: issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"inference down"}}`, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ranking := &issue379Ranking{choices: []router.Decision{choice}, ranked: 1}
			upstream := &issue379Provider{listingErr: tc.listingErr, models: []string{choice.Model}, respond: func(context.Context, router.Decision) goldenStep { return tc.respond }}
			h := newIssue379Harness(t, ranking, map[string]*issue379Provider{choice.Provider: upstream})
			engine := dispatch.NewEngine(dispatch.NewClients(map[string]providers.Client{choice.Provider: upstream}))
			listed, err := engine.ListUpstreamModels(t.Context(), choice.Provider, nil)
			if tc.listingErr != nil {
				require.ErrorIs(t, err, tc.listingErr)
				require.Nil(t, listed)
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{choice.Model}, listed)
			}

			for turn := range 2 {
				trace := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: issue379SessionA, advance: time.Second})
				if !tc.wantServe {
					require.NotNil(t, trace.DispatchError)
					require.Empty(t, trace.Billing)
					continue
				}
				require.Nil(t, trace.DispatchError)
				require.Equal(t, choice.Provider, issue379Served(t, trace).Provider, "turn %d", turn+1)
				require.Equal(t, []string{choice.Model}, issue379DebitModels(t, trace), "turn %d", turn+1)
			}
			calls, listings := upstream.snapshot()
			require.Equal(t, 1, listings, "listing is outside the inference path")
			if tc.wantServe {
				require.Len(t, calls, 2)
			} else {
				perRound := 1 + dispatch.MaxSameBindingRetries
				require.Greater(t, len(calls), 2*perRound)
				require.Zero(t, len(calls)%perRound)
			}
			_, ok := catalog.BindingFor(choice.Model, choice.Provider)
			require.True(t, ok, "a failed listing must not delete the last usable catalog entry")
		})
	}
}
