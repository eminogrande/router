package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/server"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const modelDiscoveryTestToken = "internal-model-discovery-token"

type fixedEntryLister struct{}

func (fixedEntryLister) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

func (fixedEntryLister) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

func (fixedEntryLister) ListModelEntries(_ context.Context) ([]providers.ModelListEntry, error) {
	return []providers.ModelListEntry{{ID: "vendor/model", Priced: true, InputUSDPer1M: 0.3, OutputUSDPer1M: 1.2}}, nil
}

func registerModelDiscoveryEngine(t *testing.T, token string, configured []string, withLister bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	services := server.Services{}
	if withLister {
		services.UpstreamModelEntries = dispatch.NewEngine(dispatch.NewClients(map[string]providers.Client{
			providers.ProviderMiniMax: fixedEntryLister{},
		}))
	}
	server.RegisterWithFeatures(engine, nil, services, nil, server.DeploymentModeSelfHosted, nil, nil, nil, nil, server.Features{
		UIDisabled:              true,
		InternalServiceToken:    token,
		ModelDiscoveryProviders: configured,
	})
	return engine
}

func TestRegisterMountsModelDiscoveryOnlyWithTokenListerAndConfiguredProviders(t *testing.T) {
	mounted := routeSet(registerModelDiscoveryEngine(t, modelDiscoveryTestToken, []string{providers.ProviderMiniMax}, true))
	assert.Contains(t, mounted, "GET /internal/v1/model-discovery")

	withoutToken := routeSet(registerModelDiscoveryEngine(t, "", []string{providers.ProviderMiniMax}, true))
	assert.NotContains(t, withoutToken, "GET /internal/v1/model-discovery")

	withoutProviders := routeSet(registerModelDiscoveryEngine(t, modelDiscoveryTestToken, nil, true))
	assert.NotContains(t, withoutProviders, "GET /internal/v1/model-discovery")

	withoutLister := routeSet(registerModelDiscoveryEngine(t, modelDiscoveryTestToken, []string{providers.ProviderMiniMax}, false))
	assert.NotContains(t, withoutLister, "GET /internal/v1/model-discovery")
}

func TestModelDiscoveryRouteRequiresTheInternalServiceToken(t *testing.T) {
	engine := registerModelDiscoveryEngine(t, modelDiscoveryTestToken, []string{providers.ProviderMiniMax}, true)

	unauthorized := httptest.NewRecorder()
	engine.ServeHTTP(unauthorized, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/internal/v1/model-discovery", nil))
	assert.Equal(t, http.StatusUnauthorized, unauthorized.Code)

	authorized := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/internal/v1/model-discovery", nil)
	req.Header.Set("X-Weave-Internal-Token", modelDiscoveryTestToken)
	engine.ServeHTTP(authorized, req)
	require.Equal(t, http.StatusOK, authorized.Code)
	var response admin.ModelDiscoveryResponse
	require.NoError(t, json.Unmarshal(authorized.Body.Bytes(), &response))
	require.Len(t, response.Providers, 1)
	assert.Equal(t, providers.ProviderMiniMax, response.Providers[0].Provider)
	assert.Equal(t, admin.ModelDiscoveryStatusListed, response.Providers[0].Status)
	require.Len(t, response.Providers[0].Models, 1)
	assert.Equal(t, "vendor/model", response.Providers[0].Models[0].ID)
	assert.True(t, response.Providers[0].Models[0].Priced)
}
