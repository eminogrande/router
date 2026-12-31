package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// modelListingClient is a providers.Client whose upstream publishes a model
// list; it records the credentials it received.
type modelListingClient struct {
	models    []string
	err       error
	seenCreds *requestcontext.Credentials
}

func (c *modelListingClient) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *modelListingClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *modelListingClient) ListModels(ctx context.Context) ([]string, error) {
	c.seenCreds = credentials.CredentialsFromContext(ctx)
	return c.models, c.err
}

// plainClient has no model-listing surface.
type plainClient struct{}

func (plainClient) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (plainClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

func upstreamModelsEngine(authSvc *auth.Service, proxySvc *proxy.Service) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/admin/v1/provider-keys/:id/models", func(c *gin.Context) {
		c.Set("router_installation", &auth.Installation{ID: testInstallationID})
	}, admin.ListUpstreamModelsHandler(authSvc, proxy.DispatchEngine(proxySvc)))
	return engine
}

func upstreamModelsAuthService(keys []*auth.ExternalAPIKey) *auth.Service {
	repo := &fakeExternalAPIKeyRepo{keys: keys}
	return auth.NewService(nil, nil, repo, nil, auth.NoOpAPIKeyCache{}, nil, func() time.Time { return time.Unix(0, 0) })
}

func upstreamModelsProxyService(providerMap map[string]providers.Client) *proxy.Service {
	return proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(providerMap), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts())
}

func TestListUpstreamModelsHandler_ReturnsEndpointModels(t *testing.T) {
	key := &auth.ExternalAPIKey{
		ID:             "ext-1",
		InstallationID: testInstallationID,
		Provider:       providers.ProviderOpenAIGateway,
		Plaintext:      []byte("sk-byok"),
		BaseURL:        "https://cortex.example/api/v2/cortex/v1",
	}
	lister := &modelListingClient{models: []string{"claude-fable-5", "snowflake-llama-70b"}}
	engine := upstreamModelsEngine(
		upstreamModelsAuthService([]*auth.ExternalAPIKey{key}),
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderOpenAIGateway: lister}),
	)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/provider-keys/ext-1/models", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Models []string `json:"models"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, []string{"claude-fable-5", "snowflake-llama-70b"}, body.Models)
	require.NotNil(t, lister.seenCreds, "the stored key's credential must reach the adapter")
	assert.Equal(t, "sk-byok", string(lister.seenCreds.APIKey))
	assert.Equal(t, key.BaseURL, lister.seenCreds.BaseURL)
}

func TestListUpstreamModelsHandler_UnknownKeyIs404(t *testing.T) {
	engine := upstreamModelsEngine(
		upstreamModelsAuthService(nil),
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderOpenAIGateway: &modelListingClient{}}),
	)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/provider-keys/missing/models", nil))

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestListUpstreamModelsHandler_UnsupportedProviderIs501(t *testing.T) {
	key := &auth.ExternalAPIKey{
		ID:             "ext-1",
		InstallationID: testInstallationID,
		Provider:       providers.ProviderGoogle,
		Plaintext:      []byte("sk-byok"),
	}
	engine := upstreamModelsEngine(
		upstreamModelsAuthService([]*auth.ExternalAPIKey{key}),
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderGoogle: plainClient{}}),
	)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/provider-keys/ext-1/models", nil))

	assert.Equal(t, http.StatusNotImplemented, rec.Code,
		"a provider with no model-listing surface must tell the dashboard to keep manual entry")
}

func discoverModelsEngine(proxySvc *proxy.Service) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/admin/v1/provider-keys/discover-models", admin.DiscoverModelsHandler(proxy.DispatchEngine(proxySvc)))
	return engine
}

func TestDiscoverModelsHandler_UsesBodyCredentials(t *testing.T) {
	lister := &modelListingClient{models: []string{"cortex-a"}}
	engine := discoverModelsEngine(
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderOpenAIGateway: lister}),
	)

	body, _ := json.Marshal(map[string]string{
		"provider": providers.ProviderOpenAIGateway,
		"key":      "sk-unsaved",
		"base_url": "https://cortex.example/api/v2/cortex/v1/",
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/provider-keys/discover-models", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, lister.seenCreds)
	assert.Equal(t, "sk-unsaved", string(lister.seenCreds.APIKey))
	assert.Equal(t, "https://cortex.example/api/v2/cortex/v1", lister.seenCreds.BaseURL,
		"the trailing slash must be trimmed like the save path does")
}

func TestDiscoverModelsHandler_RejectsMissingKey(t *testing.T) {
	engine := discoverModelsEngine(
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderOpenAIGateway: &modelListingClient{}}),
	)

	body, _ := json.Marshal(map[string]string{"provider": providers.ProviderOpenAIGateway})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/provider-keys/discover-models", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestDiscoverModelsHandler_RejectsBlockedDestinationAs400(t *testing.T) {
	lister := &modelListingClient{err: providers.ErrModelDiscoveryDestination}
	engine := discoverModelsEngine(
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderOpenAIGateway: lister}),
	)

	body, err := json.Marshal(map[string]string{
		"provider": providers.ProviderOpenAIGateway,
		"key":      "sk-unsaved",
		"base_url": "https://gateway.example/v1",
	})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/provider-keys/discover-models", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.NotContains(t, rec.Body.String(), "gateway.example")
	assert.NotContains(t, rec.Body.String(), "sk-unsaved")
}

func TestListUpstreamModelsHandler_EndpointFailureIs502(t *testing.T) {
	key := &auth.ExternalAPIKey{
		ID:             "ext-1",
		InstallationID: testInstallationID,
		Provider:       providers.ProviderOpenAIGateway,
		Plaintext:      []byte("sk-byok"),
		BaseURL:        "https://cortex.example/api/v2/cortex/v1",
	}
	const upstreamSecret = "sentinel-upstream-response-secret"
	lister := &modelListingClient{err: errors.New("model listing returned status 401: " + upstreamSecret)}
	engine := upstreamModelsEngine(
		upstreamModelsAuthService([]*auth.ExternalAPIKey{key}),
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderOpenAIGateway: lister}),
	)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/provider-keys/ext-1/models", nil))

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.NotContains(t, rec.Body.String(), upstreamSecret)
}

// A saved key pointed at a refused destination is a rejected configuration,
// not an endpoint outage; a 502 here would send an operator to debug the
// customer's gateway instead of their own base URL.
func TestListUpstreamModelsHandler_BlockedDestinationIs400(t *testing.T) {
	key := &auth.ExternalAPIKey{
		ID:             "ext-1",
		InstallationID: testInstallationID,
		Provider:       providers.ProviderOpenAIGateway,
		Plaintext:      []byte("sk-byok"),
		BaseURL:        "https://gateway.example/v1",
	}
	lister := &modelListingClient{err: providers.ErrModelDiscoveryDestination}
	engine := upstreamModelsEngine(
		upstreamModelsAuthService([]*auth.ExternalAPIKey{key}),
		upstreamModelsProxyService(map[string]providers.Client{providers.ProviderOpenAIGateway: lister}),
	)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/provider-keys/ext-1/models", nil))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.NotContains(t, rec.Body.String(), "gateway.example")
	assert.NotContains(t, rec.Body.String(), "sk-byok")
}

type modelEntryListingClient struct {
	entries []providers.ModelListEntry
	err     error
}

func (c *modelEntryListingClient) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *modelEntryListingClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *modelEntryListingClient) ListModelEntries(context.Context) ([]providers.ModelListEntry, error) {
	return c.entries, c.err
}

func modelDiscoveryEngine(proxySvc *proxy.Service, configured []string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/internal/v1/model-discovery", admin.InternalModelDiscoveryHandler(proxy.DispatchEngine(proxySvc), configured))
	return engine
}

func getModelDiscovery(t *testing.T, engine *gin.Engine) admin.ModelDiscoveryResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/internal/v1/model-discovery", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var response admin.ModelDiscoveryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	return response
}

func TestInternalModelDiscoveryHandler_ListsEveryConfiguredProvider(t *testing.T) {
	engine := modelDiscoveryEngine(
		upstreamModelsProxyService(map[string]providers.Client{
			providers.ProviderOpenAI: &modelEntryListingClient{entries: []providers.ModelListEntry{
				{ID: "vendor/priced", InputUSDPer1M: 0.3, OutputUSDPer1M: 1.2, Priced: true},
				{ID: "vendor/unpriced"},
			}},
			providers.ProviderGoogle: plainClient{},
		}),
		[]string{providers.ProviderGoogle, providers.ProviderOpenAI},
	)

	response := getModelDiscovery(t, engine)

	require.Len(t, response.Providers, 2)
	assert.Equal(t, providers.ProviderGoogle, response.Providers[0].Provider, "providers are reported in sorted order")
	assert.Equal(t, admin.ModelDiscoveryStatusUnsupported, response.Providers[0].Status)
	assert.Equal(t, providers.ProviderOpenAI, response.Providers[1].Provider)
	assert.Equal(t, admin.ModelDiscoveryStatusListed, response.Providers[1].Status)
	require.Len(t, response.Providers[1].Models, 2)
	assert.Equal(t, "vendor/priced", response.Providers[1].Models[0].ID)
	assert.True(t, response.Providers[1].Models[0].Priced)
	assert.InDelta(t, 0.3, response.Providers[1].Models[0].InputUSDPer1M, 1e-9)
	assert.False(t, response.Providers[1].Models[1].Priced)
}

func TestInternalModelDiscoveryHandler_ClassifiesUpstreamStatus(t *testing.T) {
	engine := modelDiscoveryEngine(
		upstreamModelsProxyService(map[string]providers.Client{
			providers.ProviderMiniMax: &modelEntryListingClient{err: providers.NewModelListStatusError(http.StatusNotFound)},
			providers.ProviderXAI:     &modelEntryListingClient{err: providers.NewModelListStatusError(http.StatusUnauthorized)},
		}),
		[]string{providers.ProviderMiniMax, providers.ProviderXAI},
	)

	response := getModelDiscovery(t, engine)

	require.Len(t, response.Providers, 2)
	assert.Equal(t, admin.ModelDiscoveryStatusUnsupported, response.Providers[0].Status)
	assert.Equal(t, "upstream_status", response.Providers[0].ErrorClass)
	assert.Equal(t, http.StatusNotFound, response.Providers[0].StatusCode)
	assert.Equal(t, admin.ModelDiscoveryStatusFailed, response.Providers[1].Status)
	assert.Equal(t, http.StatusUnauthorized, response.Providers[1].StatusCode)
}

func TestInternalModelDiscoveryHandler_NeverEchoesUpstreamDetail(t *testing.T) {
	engine := modelDiscoveryEngine(
		upstreamModelsProxyService(map[string]providers.Client{
			providers.ProviderOpenAIGateway: &modelEntryListingClient{
				err: errors.New("dial https://gateway.internal.example:443 with key sk-secret failed"),
			},
		}),
		[]string{providers.ProviderOpenAIGateway},
	)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/internal/v1/model-discovery", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "gateway.internal.example")
	assert.NotContains(t, rec.Body.String(), "sk-secret")
	var response admin.ModelDiscoveryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Len(t, response.Providers, 1)
	assert.Equal(t, admin.ModelDiscoveryStatusFailed, response.Providers[0].Status)
	assert.Equal(t, "other", response.Providers[0].ErrorClass)
}

// Issue #571: a 403 from a pinned per-API listing reaches the discovery report
// with its allowlisted machine code and nothing else from the upstream body.
func TestInternalModelDiscoveryHandler_PublishesAllowlistedUpstreamCodeOnly(t *testing.T) {
	engine := modelDiscoveryEngine(
		upstreamModelsProxyService(map[string]providers.Client{
			providers.ProviderCodeFastPAYGOpenAI: &modelEntryListingClient{err: providers.NewModelListStatusErrorFromReader(http.StatusForbidden,
				strings.NewReader(`{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","message":"private note sk-live-abcdef","details":{"payg_excluded":true}}}`))},
			providers.ProviderCodeFastPAYGAnthropic: &modelEntryListingClient{err: providers.NewModelListStatusErrorFromReader(http.StatusForbidden,
				strings.NewReader(`{"error":{"code":"acct-48151623-ORG","message":"private"}}`))},
		}),
		[]string{providers.ProviderCodeFastPAYGOpenAI, providers.ProviderCodeFastPAYGAnthropic},
	)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/internal/v1/model-discovery", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.NotContains(t, body, "sk-live")
	assert.NotContains(t, body, "acct-48151623")
	assert.NotContains(t, body, "private")
	var response admin.ModelDiscoveryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Len(t, response.Providers, 2)
	for _, provider := range response.Providers {
		assert.Equal(t, admin.ModelDiscoveryStatusFailed, provider.Status, provider.Provider)
		assert.Equal(t, "upstream_status", provider.ErrorClass, provider.Provider)
		assert.Equal(t, http.StatusForbidden, provider.StatusCode, provider.Provider)
	}
	// The handler lists providers in sorted name order: anthropic, then openai.
	assert.Empty(t, response.Providers[0].UpstreamCode, "an unknown code is dropped, never echoed")
	assert.Equal(t, "no_active_package", response.Providers[1].UpstreamCode)
	assert.Contains(t, body, `"upstream_code":"no_active_package"`)
	assert.NotContains(t, body, `"upstream_code":""`)
}
