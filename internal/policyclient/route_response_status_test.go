package policyclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

// TestRouteAnswerCarriesTheSidecarStatus is the #168 fail-closed guarantee on
// the non-transient path: a 400 "no eligible candidates" is an answer the
// scorer gave, not an outage. The Go router keys on SidecarStatus to keep
// serving fail-closed, so every non-OK route answer must carry it, with the
// message text unchanged for the operators reading the logs.
func TestRouteAnswerCarriesTheSidecarStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		payload map[string]string
		want    string
	}{
		{name: "rejection with a message", status: http.StatusBadRequest,
			payload: map[string]string{"error": "no eligible candidates"},
			want:    "policy sidecar status 400: no eligible candidates"},
		{name: "rejection without a message", status: http.StatusUnprocessableEntity,
			payload: map[string]string{},
			want:    "policy sidecar status 422"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				assert.NoError(t, json.NewEncoder(w).Encode(tc.payload))
			}))
			defer server.Close()

			_, err := New(server.URL, server.Client(), 0).Decide(context.Background(), policy.Query{
				SchemaVersion: policy.SchemaVersionV4,
				Strategy:      router.StrategyHMM,
				PromptText:    "classify only",
			})

			require.Error(t, err)
			require.EqualError(t, err, tc.want)
			var statusErr *PolicyStatusError
			require.ErrorAs(t, err, &statusErr)
			assert.Equal(t, tc.status, statusErr.Status)
			_, answered := statusErr.SidecarStatus()
			assert.True(t, answered, "a non-OK answer is never a scorer outage")
		})
	}
}

// TestRouteTruncatedRejectionCarriesTheSidecarStatus covers the truncated
// body of a non-OK answer: the sidecar rejected the request and its body was
// cut short. The received status is the scorer's answer, so it has to survive
// the read failure and stay visible after the retries are exhausted.
func TestRouteTruncatedRejectionCarriesTheSidecarStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "128")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"no eligible candidates`))
	}))
	defer server.Close()

	_, err := New(server.URL, server.Client(), 0).Decide(context.Background(), policy.Query{
		SchemaVersion: policy.SchemaVersionV4,
		Strategy:      router.StrategyHMM,
		PromptText:    "classify only",
	})

	require.Error(t, err)
	var statusErr *PolicyStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusBadRequest, statusErr.Status)
	_, answered := statusErr.SidecarStatus()
	assert.True(t, answered, "a truncated rejection still answers with its status")
	assert.Contains(t, err.Error(), "read policy route response", "the read failure stays part of the evidence")
}

// TestRouteTruncatedSuccessKeepsTheReadFailure is the other half of the rule:
// an incomplete 200 is a broken answer, never a rejection. Without a status
// the failure stays a transport failure, which is what a scorer outage is.
func TestRouteTruncatedSuccessKeepsTheReadFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "128")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"schema_version":"policy_router_v1"`))
	}))
	defer server.Close()

	_, err := New(server.URL, server.Client(), 0).Decide(context.Background(), policy.Query{
		SchemaVersion: policy.SchemaVersionV4,
		Strategy:      router.StrategyHMM,
		PromptText:    "classify only",
	})

	require.Error(t, err)
	var statusErr *PolicyStatusError
	assert.NotErrorAs(t, err, &statusErr, "an incomplete answer is not a rejection")
	assert.Contains(t, err.Error(), "read policy route response")
}
