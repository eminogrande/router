package policyclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router/policy"
)

func TestRouteNonOKStatusIsTypedRegardlessOfBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "non-json rejection", status: http.StatusNotAcceptable,
			body: `<html><body>Not Acceptable</body></html>`},
		{name: "validation detail rejection", status: http.StatusUnprocessableEntity,
			body: `{"detail":[{"loc":["body","prompt"],"msg":"bad"}]}`},
		{name: "empty rejection body", status: http.StatusBadRequest, body: ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, server.Client(), time.Second).Decide(context.Background(), policy.Query{
				SchemaVersion: policy.SchemaVersionV4,
				RouteID:       "route-status",
			})
			require.Error(t, err)
			var statusErr *PolicyStatusError
			require.ErrorAs(t, err, &statusErr)
			assert.Equal(t, tc.status, statusErr.Status)
			status, answered := statusErr.SidecarStatus()
			assert.True(t, answered)
			assert.Equal(t, tc.status, status)
		})
	}
}

func TestClassifierV5NonOKStatusIsTyped(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		contains string
	}{
		{name: "422 validation detail", status: http.StatusUnprocessableEntity,
			body:     `{"detail":[{"loc":["body","tools",0,"name"],"msg":"String should have at least 1 character"}]}`,
			contains: "status 422: body.tools.0.name: String should have at least 1 character"},
		{name: "406 non-json", status: http.StatusNotAcceptable,
			body: `<html><body>Not Acceptable</body></html>`},
		{name: "400 nontransient rejection", status: http.StatusBadRequest,
			body:     `{"error":"bad request"}`,
			contains: "bad request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, server.Client(), time.Second).Decide(context.Background(), policy.Query{
				SchemaVersion:         policy.SchemaVersionV5,
				ClassifierReleaseID:   classifierV5ReleaseID,
				ClassifierSelectionID: classifierV5SelectionID,
				ClassifierVariantID:   policy.ClassifierVariantPrimary,
				RouteID:               "route-v5",
				ExecutionMode:         policy.ExecutionModeServing,
			})
			require.Error(t, err)
			var statusErr *PolicyStatusError
			require.ErrorAs(t, err, &statusErr)
			assert.Equal(t, tc.status, statusErr.Status)
			status, answered := statusErr.SidecarStatus()
			assert.True(t, answered)
			assert.Equal(t, tc.status, status)
			if tc.contains != "" {
				assert.Contains(t, err.Error(), tc.contains)
			}
		})
	}
}

func TestRouteSuccessfulProtocolErrorsAreTyped(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		contains string
	}{
		{name: "malformed json", body: `{`, contains: "decode policy route response (status 200)"},
		{name: "unsupported schema", body: `{"schema_version":"policy_router_v99","selected_roster_id":"deepseek/deepseek-v4-flash"}`,
			contains: "unsupported policy route schema"},
		{name: "empty selection", body: `{"schema_version":"policy_router_v1"}`,
			contains: "empty arm and model"},
		{name: "v4 missing classifier facts", body: `{"schema_version":"policy_router_v4"}`,
			contains: "classifier response is missing artifact identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, server.Client(), time.Second).Decide(context.Background(), policy.Query{
				SchemaVersion: policy.SchemaVersionV4,
				RouteID:       "route-protocol",
			})
			require.Error(t, err)
			var protoErr *PolicyProtocolError
			require.ErrorAs(t, err, &protoErr)
			assert.True(t, protoErr.SidecarProtocol())
			var statusErr *PolicyStatusError
			assert.NotErrorAs(t, err, &statusErr)
			assert.Contains(t, err.Error(), tc.contains)
		})
	}
}

func TestClassifierV5SuccessfulProtocolErrorsAreTyped(t *testing.T) {
	valid := func() map[string]any {
		return map[string]any{
			"schema_version":             policy.SchemaVersionV5,
			"request_id":                 "route-v5",
			"classifier_selection_id":    classifierV5SelectionID,
			"classifier_release_id":      classifierV5ReleaseID,
			"classifier_variant_id":      policy.ClassifierVariantPrimary,
			"classifier_artifact_id":     "hmm-v5",
			"classifier_artifact_sha256": classifierV5ArtifactSHA,
			"classifier_taxonomy_sha256": strings.Repeat("f", 64),
			"predicted_label":            "fast",
			"class_order":                []string{"fast", "maximum"},
			"class_probabilities":        map[string]float64{"fast": 0.7, "maximum": 0.3},
		}
	}
	badRequestID := valid()
	badRequestID["request_id"] = "other-route"
	for _, tc := range []struct {
		name     string
		body     string
		contains string
	}{
		{name: "malformed json", body: `{`, contains: "decode v5 classifier /v5/classify response (status 200)"},
		{name: "unknown field", body: `{"unexpected":true}`, contains: "unknown field"},
		{name: "invalid facts answer another request", body: mustJSON(t, badRequestID), contains: "answers another request"},
		{name: "invalid taxonomy digest", body: mustJSON(t, valid()), contains: "taxonomy digest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, server.Client(), time.Second).Decide(context.Background(), policy.Query{
				SchemaVersion:         policy.SchemaVersionV5,
				ClassifierReleaseID:   classifierV5ReleaseID,
				ClassifierSelectionID: classifierV5SelectionID,
				ClassifierVariantID:   policy.ClassifierVariantPrimary,
				RouteID:               "route-v5",
				ExecutionMode:         policy.ExecutionModeServing,
			})
			require.Error(t, err)
			var protoErr *PolicyProtocolError
			require.ErrorAs(t, err, &protoErr)
			assert.True(t, protoErr.SidecarProtocol())
			var statusErr *PolicyStatusError
			assert.NotErrorAs(t, err, &statusErr)
			assert.Contains(t, err.Error(), tc.contains)
		})
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}
