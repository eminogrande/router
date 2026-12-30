package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/server"
	"weave-os/router/internal/subscriptions/entitlement"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func modelListEngine(t *testing.T, inventory func(context.Context, http.Header) []string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	installation := &auth.Installation{ID: "installation-1"}
	repo := readKeyRepo{installation: installation, scopes: map[string]auth.APIKeyScope{
		"rk_models": auth.ScopeRouting,
		"ra_models": auth.ScopeAnalyticsRead,
	}}
	authSvc := auth.NewService(nil, repo, nil, nil, auth.NoOpAPIKeyCache{}, nil, time.Now)
	engine := gin.New()
	server.RegisterWithFeatures(engine, authSvc, server.Services{SelectableModels: inventory}, nil, server.DeploymentModeManaged, nil, nil, nil, nil, server.Features{})
	return engine
}

func modelListRequest(t *testing.T, engine *gin.Engine, token, clientApp string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	request.Header.Set(auth.RouterKeyHeader, token)
	if clientApp != "" {
		request.Header.Set("X-App", clientApp)
	}
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	return response
}

func TestRoutingKeyModelListComesFromTheInstallationSelection(t *testing.T) {
	calls := 0
	engine := modelListEngine(t, func(context.Context, http.Header) []string {
		calls++
		return []string{"model-b", "model-a", "model-b"}
	})

	response := modelListRequest(t, engine, "rk_models", "")

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var listing struct {
		Object string `json:"object"`
		Data   []struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &listing))
	assert.Equal(t, "list", listing.Object)
	ids := make([]string, 0, len(listing.Data))
	for _, entry := range listing.Data {
		assert.Equal(t, "model", entry.Object)
		ids = append(ids, entry.ID)
	}
	assert.Equal(t, []string{"auto", "model-b", "model-a"}, ids, "the auto model comes first and the inventory is deduped")
	assert.Equal(t, 1, calls, "the inventory is read once per request")
}

func TestRoutingKeyModelListLeavesTheCodexClientOnItsOwnPath(t *testing.T) {
	engine := modelListEngine(t, func(context.Context, http.Header) []string {
		t.Fatal("the Codex client must not read the installation inventory")
		return nil
	})

	response := modelListRequest(t, engine, "rk_models", "codex")

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.JSONEq(t, `{"models":[]}`, response.Body.String())
}

func TestRoutingKeyModelListNeverAnswersAnotherScope(t *testing.T) {
	engine := modelListEngine(t, func(context.Context, http.Header) []string {
		t.Fatal("a key outside the routing scope must not read the installation inventory")
		return nil
	})

	response := modelListRequest(t, engine, "ra_models", "")

	require.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
}

type modelListEntitlements struct {
	entitlement.EntitlementRepository
	err   error
	reads int
}

func (r *modelListEntitlements) Get(context.Context, entitlement.SubscriberID) (entitlement.Entitlement, error) {
	r.reads++
	return entitlement.Entitlement{Plan: entitlement.PlanMax}, r.err
}

func TestRoutingKeyModelListUsesPlanWithoutCharging(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const subject = "44444444-4444-4444-4444-444444444444"
	repo := readKeyRepo{
		installation: &auth.Installation{ID: "installation-1"},
		scopes:       map[string]auth.APIKeyScope{"rk_models": auth.ScopeRouting},
		subjectIDs:   map[string]string{"rk_models": subject},
	}
	authSvc := auth.NewService(nil, repo, nil, nil, auth.NoOpAPIKeyCache{}, nil, time.Now)
	projected := &modelListEntitlements{}
	features := server.Features{SubscriberAllowance: entitlement.NewService(projected, nil)}
	calls := 0
	inventory := func(ctx context.Context, _ http.Header) []string {
		calls++
		plan, ok := entitlement.ProductScopeFromContext(ctx)
		if ok && plan == entitlement.PlanMax {
			return []string{"included"}
		}
		return []string{"outside-plan"}
	}
	engine := gin.New()
	server.RegisterWithFeatures(engine, authSvc, server.Services{SelectableModels: inventory}, nil, server.DeploymentModeManaged, nil, nil, nil, nil, features)
	response := modelListRequest(t, engine, "rk_models", "")
	require.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Body.String(), "included")
	assert.NotContains(t, response.Body.String(), "outside-plan")
	projected.err = errors.New("unavailable")
	response = modelListRequest(t, engine, "rk_models", "")
	assert.Equal(t, http.StatusServiceUnavailable, response.Code)
	assert.Equal(t, 1, calls, "an unreadable plan must not expose inventory")
	response = modelListRequest(t, engine, "rk_models", "codex")
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Equal(t, 2, projected.reads, "the native client uses a separate path")
}
