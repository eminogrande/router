package anthropic_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/httputil"
	"weave-os/router/internal/requestcontext"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func anthropicDiscoveryClient(t *testing.T, origin string) *http.Client {
	t.Helper()
	client, err := httputil.NewModelDiscoveryClient(origin)
	require.NoError(t, err)
	return client
}

func TestListModels_GatewayBearerAuth(t *testing.T) {
	var gotPath, gotAuth, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotVersion = r.Header.Get("anthropic-version")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-fable-5"},{"id":"claude-haiku-4-5"}]}`))
	}))
	defer srv.Close()

	c := anthropic.NewClient("gw-token", srv.URL, anthropic.WithAuthScheme(anthropic.AuthBearer), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, srv.URL)))
	models, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-fable-5", "claude-haiku-4-5"}, models)
	assert.Equal(t, "/v1/models", gotPath)
	assert.Equal(t, "Bearer gw-token", gotAuth)
	assert.NotEmpty(t, gotVersion)
}

func TestListModels_BYOKCredentialsOverrideBaseURL(t *testing.T) {
	var gotAuth string
	byokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[{"id":"cortex-claude"}]}`))
	}))
	defer byokSrv.Close()

	c := anthropic.NewClient("", "", anthropic.WithAuthScheme(anthropic.AuthBearer), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, byokSrv.URL)))
	ctx := context.WithValue(context.Background(), requestcontext.CredentialsContextKey{}, &requestcontext.Credentials{
		APIKey:  []byte("byok-token"),
		BaseURL: byokSrv.URL,
	})
	models, err := c.ListModels(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"cortex-claude"}, models)
	assert.Equal(t, "Bearer byok-token", gotAuth)
}

func TestListModels_WalksAllPages(t *testing.T) {
	var afterIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after_id")
		afterIDs = append(afterIDs, after)
		switch after {
		case "":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-a"},{"id":"claude-b"}],"has_more":true,"last_id":"claude-b"}`))
		case "claude-b":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-c"}],"has_more":false,"last_id":"claude-c"}`))
		default:
			t.Errorf("unexpected after_id %q", after)
		}
	}))
	defer srv.Close()

	c := anthropic.NewClient("tok", srv.URL, anthropic.WithAuthScheme(anthropic.AuthBearer), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, srv.URL)))
	models, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-a", "claude-b", "claude-c"}, models)
	assert.Equal(t, []string{"", "claude-b"}, afterIDs)
}

func TestListModels_UpstreamErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"nope"}`, http.StatusForbidden)
	}))
	defer srv.Close()

	c := anthropic.NewClient("tok", srv.URL, anthropic.WithAuthScheme(anthropic.AuthBearer), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, srv.URL)))
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
}

// Snowflake Cortex speaks the Messages API at {base}/v1/messages but hosts no
// /v1/models; its catalog lives at {base}/models in a bare-array shape.
func TestListModels_FallsBackToGatewayCatalogOn404(t *testing.T) {
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		if r.URL.Path != "/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"models":["claude-opus-5","claude-haiku-4-5"]}`))
	}))
	defer srv.Close()

	c := anthropic.NewClient("gw-token", srv.URL, anthropic.WithAuthScheme(anthropic.AuthBearer), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, srv.URL)))
	models, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-haiku-4-5", "claude-opus-5"}, models)
	assert.Equal(t, []string{"/v1/models", "/models"}, gotPaths)
}

func TestListModels_RetriesGatewayCatalogWithEntity(t *testing.T) {
	var attempts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		attempts = append(attempts, string(body))
		if len(body) == 0 {
			http.Error(w, `{"code":"390400","message":"request entity required"}`, http.StatusBadRequest)
			return
		}
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "application/json", r.Header.Get("Accept"))
		_, _ = w.Write([]byte(`{"models":["claude-4-sonnet"]}`))
	}))
	defer srv.Close()

	c := anthropic.NewClient("gw-token", srv.URL, anthropic.WithAuthScheme(anthropic.AuthBearer), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, srv.URL)))
	models, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-4-sonnet"}, models)
	assert.Equal(t, []string{"", "{}"}, attempts)
}

// A nil option value must not strip the constructor's destination-checked
// discovery client, which would turn a misconfigured call site into a panic
// on the first model-list request.
func TestListModels_NilModelListClientKeepsTheCheckedDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-haiku-4-5"}]}`))
	}))
	defer srv.Close()

	c := anthropic.NewClient("tok", srv.URL, anthropic.WithModelListHTTPClient(nil))

	// The retained default refuses this loopback destination rather than panicking.
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
	assert.ErrorIs(t, err, providers.ErrModelDiscoveryDestination)
}

// A failed listing on a pinned per-API base (issue #571): the deployment shape
// is GET {base}/v1/models with x-api-key and anthropic-version; the error keeps
// the status and an allowlisted machine code, never the upstream message, and a
// 403 does not trigger the 404 gateway fallback.
func TestListModels_ForbiddenKeepsAllowlistedCodeAndNeverTheBody(t *testing.T) {
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		assert.Equal(t, "deploy-key", r.Header.Get("x-api-key"))
		assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"))
		assert.Equal(t, "1000", r.URL.Query().Get("limit"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"success":false,"error":{"code":"INSUFFICIENT_WALLET_BALANCE","message":"balance for acct-48151623 is 0; key sk-live-abcdef"}}`))
	}))
	defer srv.Close()

	c := anthropic.NewClient("deploy-key", srv.URL+"/claude-vertex-api", anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, srv.URL)))
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
	var statusErr *providers.ModelListHTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusForbidden, statusErr.Status)
	assert.Equal(t, "insufficient_wallet_balance", statusErr.UpstreamCode)
	assert.Equal(t, "model listing failed with status 403 (upstream_status)", err.Error())
	assert.Equal(t, []string{"/claude-vertex-api/v1/models"}, gotPaths, "a 403 is final; only a 404 falls back to {base}/models")
}

func TestListModels_GatewayFallbackKeepsCodeOfLastAttempt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"FORBIDDEN","message":"nope"}}`))
	}))
	defer srv.Close()

	c := anthropic.NewClient("deploy-key", srv.URL, anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey), anthropic.WithModelListHTTPClient(anthropicDiscoveryClient(t, srv.URL)))
	_, err := c.ListModels(context.Background())
	var statusErr *providers.ModelListHTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusForbidden, statusErr.Status)
	assert.Equal(t, "forbidden", statusErr.UpstreamCode)
}
