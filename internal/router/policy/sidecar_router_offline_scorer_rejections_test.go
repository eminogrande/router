package policy_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/policyclient"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

const (
	offlineV5ReleaseID   = "b222222222222222222222222222222222222222222222222222222222222222"
	offlineV5SelectionID = "a111111111111111111111111111111111111111111111111111111111111111"
)

func soleCandidateScorerRequest() router.Request {
	return router.Request{
		RequestedModel:       "auto",
		OrganizationID:       "org-1",
		InstallationID:       "installation-1",
		EnabledProviders:     set(openRouterProvider),
		PromptText:           "classify only",
		EstimatedInputTokens: 1200,
	}
}

func newSoleCandidateScorerRouter(t *testing.T, serverURL string, v5 bool) *policy.SidecarRouter {
	t.Helper()
	decider := policyclient.New(serverURL, http.DefaultClient, 2*time.Second)
	config := policy.SidecarRouterConfig{Strategy: router.StrategyHMM}
	if v5 {
		config.ClassifierReleaseID = offlineV5ReleaseID
		config.ClassifierSelectionID = offlineV5SelectionID
		config.ClassifierVariantID = policy.ClassifierVariantPrimary
	}
	return policy.NewSidecarRouter(
		config,
		decider,
		policy.NewResolver(set(soleCandidateModel), set(openRouterProvider), catalogRosterID, policy.ProviderPolicy{}),
	)
}

func TestSidecarRouterDoesNotRescueOnSidecarRejectionOrProtocolError(t *testing.T) {
	v5InvalidFacts := fmt.Sprintf(
		`{"schema_version":%q,"request_id":"other-route","classifier_selection_id":%q,"classifier_release_id":%q,"classifier_variant_id":"primary"}`,
		policy.SchemaVersionV5, offlineV5SelectionID, offlineV5ReleaseID,
	)
	cases := []struct {
		name   string
		v5     bool
		status int
		body   string
	}{
		{name: "v5 classify 422 validation detail", v5: true, status: http.StatusUnprocessableEntity,
			body: `{"detail":[{"type":"string_too_short","loc":["body","tools",0,"name"],"msg":"String should have at least 1 character"}]}`},
		{name: "v5 classify 406 non-json", v5: true, status: http.StatusNotAcceptable,
			body: `<html><body>Not Acceptable</body></html>`},
		{name: "v5 classify 400 nontransient rejection", v5: true, status: http.StatusBadRequest,
			body: `{"error":"bad request"}`},
		{name: "v5 classify 200 malformed json", v5: true, status: http.StatusOK,
			body: `{`},
		{name: "v5 classify 200 invalid facts", v5: true, status: http.StatusOK,
			body: v5InvalidFacts},
		{name: "route 406 non-json", status: http.StatusNotAcceptable,
			body: `<html><body>Not Acceptable</body></html>`},
		{name: "route 422 validation detail", status: http.StatusUnprocessableEntity,
			body: `{"detail":[{"loc":["body","prompt"],"msg":"bad"}]}`},
		{name: "route 400 empty body", status: http.StatusBadRequest,
			body: ``},
		{name: "route 200 malformed json", status: http.StatusOK,
			body: `{`},
		{name: "route 200 unsupported schema", status: http.StatusOK,
			body: fmt.Sprintf(`{"schema_version":"policy_router_v99","selected_roster_id":%q}`, soleCandidateModel)},
		{name: "route 200 empty selection", status: http.StatusOK,
			body: fmt.Sprintf(`{"schema_version":%q}`, policy.SchemaVersionV1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			adapter := newSoleCandidateScorerRouter(t, server.URL, tc.v5)
			decision, err := adapter.Route(quietContext(), soleCandidateScorerRequest())
			require.Error(t, err)
			assert.Empty(t, decision.Model)
			assert.NotEqual(t, policy.OfflineScorerSoleCandidateReason, decision.Reason)
		})
	}
}

func TestSidecarRouterStillRescuesSoleCandidateOnRealTransportOutage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()

	adapter := newSoleCandidateScorerRouter(t, url, true)
	decision, err := adapter.Route(quietContext(), soleCandidateScorerRequest())
	require.NoError(t, err)
	assert.Equal(t, soleCandidateModel, decision.Model)
	assert.Equal(t, policy.OfflineScorerSoleCandidateReason, decision.Reason)
}

// TestSidecarRouterDoesNotRescueOnTruncatedRejection covers the truncated
// body of a rejection: the sidecar answered 400 and its body was cut short.
// The status is the scorer's answer, so it must survive the read failure and
// keep the sole candidate from being served behind the scorer's back.
func TestSidecarRouterDoesNotRescueOnTruncatedRejection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "128")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"no eligible candidates`))
	}))
	defer server.Close()

	adapter := newSoleCandidateScorerRouter(t, server.URL, false)
	decision, err := adapter.Route(quietContext(), soleCandidateScorerRequest())
	require.Error(t, err)
	assert.Empty(t, decision.Model)
	assert.NotEqual(t, policy.OfflineScorerSoleCandidateReason, decision.Reason)
}

// TestSidecarRouterDoesNotRescueAfterARejectionAndATransportFailure covers
// the relaxed automatic-exclusion retry: the first call rejected the strict
// singleton and the relaxed retry then hit a transport failure. The earlier
// rejection must not be discarded by the later failure, so the rejected
// candidate is not served.
func TestSidecarRouterDoesNotRescueAfterARejectionAndATransportFailure(t *testing.T) {
	sidecar, decider := newAutomaticExclusionSidecar(t,
		[]string{automaticallyWithdrawnModel, "gpt-4.1-mini", sidecarRejectedModel},
		set(providers.ProviderAnthropic, providers.ProviderOpenAI, providers.ProviderAllModels),
		func(query policy.Query) (policy.Result, error) {
			if len(query.Candidates) == 1 {
				return policy.Result{}, errSidecarRejectsRemainingCandidates
			}
			return policy.Result{}, fmt.Errorf("policy sidecar retries exhausted: %w", syscall.ECONNREFUSED)
		},
	)

	decision, err := sidecar.Route(quietContext(), router.Request{
		Candidates: router.Candidates{
			AutomaticExcludedModels: set(automaticallyWithdrawnModel, "gpt-4.1-mini"),
		},
	})

	require.Error(t, err)
	assert.Empty(t, decision.Model, "the candidate the sidecar rejected is never served")
	assert.NotEqual(t, policy.OfflineScorerSoleCandidateReason, decision.Reason)
	require.Len(t, decider.queries, 2, "the relaxed retry was attempted")
	var statusErr *policyclient.PolicyStatusError
	require.ErrorAs(t, err, &statusErr, "the earlier rejection stays part of the evidence")
	assert.Equal(t, 400, statusErr.Status)
}

// TestSidecarRouterRescuesSoleCandidateWhenTheRelaxedRetryFailsInTransport
// keeps the #168 rescue alive: a scorer that is simply unreachable is still
// an outage, even when the relaxed automatic-exclusion retry fails with it.
func TestSidecarRouterRescuesSoleCandidateWhenTheRelaxedRetryFailsInTransport(t *testing.T) {
	sidecar, decider := newAutomaticExclusionSidecar(t,
		[]string{automaticallyWithdrawnModel, "gpt-4.1-mini", sidecarRejectedModel},
		set(providers.ProviderAnthropic, providers.ProviderOpenAI, providers.ProviderAllModels),
		func(policy.Query) (policy.Result, error) {
			return policy.Result{}, fmt.Errorf("policy sidecar retries exhausted: %w", syscall.ECONNREFUSED)
		},
	)

	decision, err := sidecar.Route(quietContext(), router.Request{
		Candidates: router.Candidates{
			AutomaticExcludedModels: set(automaticallyWithdrawnModel, "gpt-4.1-mini"),
		},
	})

	require.NoError(t, err, "an unreachable scorer is still an outage")
	require.Len(t, decider.queries, 2)
	assert.Equal(t, sidecarRejectedModel, decision.Model)
	assert.Equal(t, policy.OfflineScorerSoleCandidateReason, decision.Reason)
}

func TestSidecarRouterDoesNotRescueOnProtocolErrorOrClassifierWarming(t *testing.T) {
	cases := map[string]error{
		"typed protocol error":   &policyclient.PolicyProtocolError{Err: errors.New("malformed route response")},
		"wrapped protocol error": fmt.Errorf("sidecar decide: %w", &policyclient.PolicyProtocolError{Err: errors.New("unsupported schema")}),
		"classifier warming":     policy.ErrClassifierWarming,
	}
	for name, failure := range cases {
		t.Run(name, func(t *testing.T) {
			adapter, _ := newOfflineScorerRouter(t, []string{soleCandidateModel}, set(openRouterProvider), failure)
			decision, err := adapter.Route(quietContext(), soleCandidateScorerRequest())
			require.Error(t, err)
			assert.Empty(t, decision.Model)
			assert.NotEqual(t, policy.OfflineScorerSoleCandidateReason, decision.Reason)
		})
	}
}
