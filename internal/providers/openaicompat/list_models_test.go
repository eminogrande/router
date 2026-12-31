package openaicompat_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/httputil"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/requestcontext"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openAICompatibleDiscoveryClient(t *testing.T, origin string) *http.Client {
	t.Helper()
	client, err := httputil.NewModelDiscoveryClient(origin)
	require.NoError(t, err)
	return client
}

func TestListModels_ReturnsSortedDedupedIDs(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"llama3.1-70b"},{"id":"claude-fable-5"},{"id":"llama3.1-70b"},{"id":""}]}`))
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("deploy-token", srv.URL, openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	models, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-fable-5", "llama3.1-70b"}, models)
	assert.Equal(t, "/models", gotPath)
	assert.Equal(t, "Bearer deploy-token", gotAuth)
}

func TestListModels_BYOKCredentialsOverrideBaseURLAndKey(t *testing.T) {
	var gotAuth string
	byokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[{"id":"cortex-model"}]}`))
	}))
	defer byokSrv.Close()

	c := openaicompat.NewGatewayClient("deploy-token", "http://127.0.0.1:1/unreachable", openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, byokSrv.URL)))
	ctx := context.WithValue(context.Background(), requestcontext.CredentialsContextKey{}, &requestcontext.Credentials{
		APIKey:  []byte("byok-token"),
		BaseURL: byokSrv.URL,
	})
	models, err := c.ListModels(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"cortex-model"}, models)
	assert.Equal(t, "Bearer byok-token", gotAuth)
}

func TestListModels_UpstreamErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"nope"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("bad-token", srv.URL, openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestListModels_NoBaseURL(t *testing.T) {
	c := openaicompat.NewGatewayClient("token", "")
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
}

func TestListModels_MalformedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":"not-a-list"}`))
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("token", srv.URL, openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
}

// Cortex serves /api/v2/cortex/models next to /api/v2/cortex/v1/chat/completions,
// so a key whose base URL ends in /v1 must be retried one segment up.
func TestListModels_FallsBackAboveV1On404(t *testing.T) {
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		if r.URL.Path != "/api/v2/cortex/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"models":["openai-gpt-5.2","claude-opus-5"]}`))
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("gw-token", srv.URL+"/api/v2/cortex/v1", openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	models, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-opus-5", "openai-gpt-5.2"}, models)
	assert.Equal(t, []string{"/api/v2/cortex/v1/models", "/api/v2/cortex/models"}, gotPaths)
}

func TestListModels_RetriesWithEntityWhenGatewayDemandsOne(t *testing.T) {
	var attempts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		attempts = append(attempts, string(body))
		if len(body) == 0 {
			http.Error(w, `{"code":"391910","message":"Invalid input value. null"}`, http.StatusUnsupportedMediaType)
			return
		}
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "application/json", r.Header.Get("Accept"))
		_, _ = w.Write([]byte(`{"models":["claude-4-sonnet","openai-gpt-5"]}`))
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("token", srv.URL, openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	models, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-4-sonnet", "openai-gpt-5"}, models)
	assert.Equal(t, []string{"", "{}"}, attempts)
}

// A nil option value must not strip the constructor's destination-checked
// discovery client, which would turn a misconfigured call site into a panic
// on the first model-list request.
func TestListModels_NilModelListClientKeepsTheCheckedDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"cortex-model"}]}`))
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("tok", srv.URL, openaicompat.WithModelListHTTPClient(nil))

	// The retained default refuses this loopback destination rather than panicking.
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
	assert.ErrorIs(t, err, providers.ErrModelDiscoveryDestination)
}

func TestListModelEntries_CarriesAdvertisedPrice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"vendor/priced","pricing":{"prompt":"0.0000003","completion":"0.0000012"}},
			{"id":"vendor/unpriced"}
		]}`))
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("deploy-token", srv.URL, openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	entries, err := c.ListModelEntries(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 2)

	assert.Equal(t, "vendor/priced", entries[0].ID)
	assert.True(t, entries[0].Priced)
	assert.InDelta(t, 0.3, entries[0].InputUSDPer1M, 1e-9)
	assert.InDelta(t, 1.2, entries[0].OutputUSDPer1M, 1e-9)

	assert.Equal(t, "vendor/unpriced", entries[1].ID)
	assert.False(t, entries[1].Priced)
}

func TestListModels_MatchesEntryIDs(t *testing.T) {
	body := `{"data":[{"id":"vendor/priced","pricing":{"prompt":"0.0000003","completion":"0.0000012"}},{"id":"vendor/unpriced"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := openaicompat.NewGatewayClient("deploy-token", srv.URL, openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	ids, err := c.ListModels(context.Background())
	require.NoError(t, err)
	entries, err := c.ListModelEntries(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, len(ids))
	for index, entry := range entries {
		assert.Equal(t, ids[index], entry.ID)
	}
}

// A failed listing on a pinned per-API base (issue #571): the error keeps the
// status and an allowlisted machine code, never the upstream message, and a
// 403 does not trigger the 404 path fallback.
func TestListModels_ForbiddenKeepsAllowlistedCodeAndNeverTheBody(t *testing.T) {
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		assert.Equal(t, "Bearer deploy-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","message":"private note for a customer with key sk-live-abcdef","details":{"payg_excluded":true}}}`))
	}))
	defer srv.Close()

	c := openaicompat.NewClient("deploy-token", srv.URL+"/open-source-api/v1", openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	_, err := c.ListModels(context.Background())
	require.Error(t, err)
	var statusErr *providers.ModelListHTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusForbidden, statusErr.Status)
	assert.Equal(t, "no_active_package", statusErr.UpstreamCode)
	assert.Equal(t, "model listing failed with status 403 (upstream_status)", err.Error())
	assert.Equal(t, []string{"/open-source-api/v1/models"}, gotPaths, "a 403 is final; only a 404 falls back")
}

// Issue #571: before 402-v0.3.50 the PAYG OpenAI route named the aggregate
// catalog base, whose /models answers every caller without a key. That "listed"
// result was the public catalog, not an entitlement answer for the route, which
// is why the move to the published per-API base turned it into a 403.
func TestListModels_AggregateCatalogBaseListsWithoutAnyCredential(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"vendor/one"},{"id":"vendor/two"}]}`))
	}))
	defer srv.Close()

	c := openaicompat.NewClient("", srv.URL+"/v1", openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	ids, err := c.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"vendor/one", "vendor/two"}, ids)
	assert.Empty(t, gotAuth, "the retired aggregate-catalog base never needed the deployment key")
}

func TestListModels_NotFoundFallbackKeepsCodeOfLastAttempt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v1/models") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"error":{"code":"API_KEY_REQUIRED","message":"X-API-Key or Bearer API key is required"}}`))
	}))
	defer srv.Close()

	c := openaicompat.NewClient("deploy-token", srv.URL+"/open-source-api/v1", openaicompat.WithModelListHTTPClient(openAICompatibleDiscoveryClient(t, srv.URL)))
	_, err := c.ListModels(context.Background())
	var statusErr *providers.ModelListHTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusUnauthorized, statusErr.Status)
	assert.Equal(t, "api_key_required", statusErr.UpstreamCode)
}
