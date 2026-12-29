package admin_test

import (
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
	"weave-os/router/internal/policyregistry"
	"weave-os/router/internal/server/middleware"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type healthPolicyStatus policyregistry.ManagerStatus

func (s healthPolicyStatus) Status() policyregistry.ManagerStatus {
	return policyregistry.ManagerStatus(s)
}

type healthOutcomeReaderFunc func(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error)

func (f healthOutcomeReaderFunc) ServingOutcomes(ctx context.Context, installationID string, from, to time.Time) (turnrecord.ServingOutcomes, error) {
	return f(ctx, installationID, from, to)
}

type healthOverview struct {
	admin.HealthOverviewResponse
	raw map[string]json.RawMessage
}

// healthEngine mounts the route exactly as the self-hosted server does: the
// admin-or-auth middleware in front of the handler, plus the installation the
// middleware would resolve for a saved provider key.
func healthEngine(handler admin.HealthOverviewHandler, keys ...*auth.ExternalAPIKey) *gin.Engine {
	gin.SetMode(gin.TestMode)
	repo := &fakeExternalAPIKeyRepo{keys: keys}
	svc := auth.NewService(nil, nil, repo, nil, auth.NoOpAPIKeyCache{}, nil, time.Now).WithAdminPassword("operator-password")
	handler.Auth = svc
	engine := gin.New()
	engine.POST("/admin/v1/auth/login", admin.LoginHandler(svc, admin.Config{}))
	inject := func(c *gin.Context) { c.Set("router_installation", &auth.Installation{ID: testInstallationID}) }
	engine.GET("/admin/v1/health", inject, middleware.WithAdminOrAuth(svc, false), handler.Handle)
	return engine
}

func requestHealth(t *testing.T, handler admin.HealthOverviewHandler) (int, healthOverview) {
	t.Helper()
	return requestHealthWithKeys(t, handler, "/admin/v1/health")
}

func requestHealthWithKeys(t *testing.T, handler admin.HealthOverviewHandler, path string, keys ...*auth.ExternalAPIKey) (int, healthOverview) {
	t.Helper()
	engine := healthEngine(handler, keys...)
	login := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/auth/login", strings.NewReader(`{"password":"operator-password"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.7:4321"
	engine.ServeHTTP(login, req)
	require.Equal(t, http.StatusOK, login.Code)
	cookies := login.Result().Cookies()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	engine.ServeHTTP(recorder, request)
	var response healthOverview
	if recorder.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response.raw))
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response.HealthOverviewResponse))
	}
	return recorder.Code, response
}

func stepByID(t *testing.T, response healthOverview, id string) admin.HealthStep {
	t.Helper()
	for _, step := range response.Steps {
		if step.ID == id {
			return step
		}
	}
	t.Fatalf("step %q missing", id)
	return admin.HealthStep{}
}

func TestHealthOverviewReportsUnknownWhenEvidenceIsMissing(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Now: func() time.Time { return now },
	})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "2026-12-30T09:00:00Z", response.GeneratedAt)
	assert.Equal(t, "unknown", response.Readiness.Status)
	assert.Equal(t, "unknown", response.Outcomes.Status)
	assert.Equal(t, 0, response.Endpoints.Configured)
	require.Len(t, response.Steps, 8)
	for _, step := range response.Steps {
		assert.Equal(t, "unknown", step.Status, step.ID)
		assert.Empty(t, step.ObservedAt, step.ID)
	}
	// Release facts the binary always carries are present; deployment facts are not.
	assert.NotEmpty(t, response.Release.Display)
	assert.Nil(t, response.Release.LastPolicyRefresh)
	assert.Nil(t, response.Release.SchemaVersion)
	assert.Nil(t, response.Release.ServingSource)
}

func TestHealthOverviewSeparatesReadinessReleaseAndServingEvidence(t *testing.T) {
	refreshed := time.Date(2026, 12, 30, 8, 55, 0, 0, time.UTC)
	var gotInstallation, gotFrom, gotTo = "", time.Time{}, time.Time{}
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Policy: healthPolicyStatus(policyregistry.ManagerStatus{ActiveReleaseID: "rel-7", ActivePolicySHA256: "abc", LastSuccessfulRefresh: refreshed, Polling: true}),
		Version: admin.VersionDetails{
			SchemaVersion: func(context.Context) (int64, error) { return 154, nil },
			ServingSource: &admin.ServingSource{Target: "candidate", ActivationID: "act-1"},
		},
		Readiness: healthCheckerFunc(func(context.Context) error { return nil }),
		Outcomes: healthOutcomeReaderFunc(func(_ context.Context, installationID string, from, to time.Time) (turnrecord.ServingOutcomes, error) {
			gotInstallation, gotFrom, gotTo = installationID, from, to
			return turnrecord.ServingOutcomes{Operations: 12, Answered: 10, Rescued: 3, Unanswered: 2}, nil
		}),
		EnvProviders: []string{"provider-b"},
	})
	require.Equal(t, http.StatusOK, code)

	assert.Equal(t, "ready", response.Readiness.Status)
	assert.Equal(t, "rel-7", response.Release.PolicyReleaseID)
	require.NotNil(t, response.Release.LastPolicyRefresh)
	assert.Equal(t, "2026-12-30T08:55:00Z", *response.Release.LastPolicyRefresh)
	assert.True(t, response.Release.PolicyPolling)
	require.NotNil(t, response.Release.SchemaVersion)
	assert.EqualValues(t, 154, *response.Release.SchemaVersion)
	require.NotNil(t, response.Release.ServingSource)
	assert.Equal(t, "candidate", response.Release.ServingSource.Target)

	assert.Equal(t, "ok", response.Outcomes.Status)
	assert.EqualValues(t, 12, response.Outcomes.Operations)
	assert.EqualValues(t, 10, response.Outcomes.Answered)
	assert.EqualValues(t, 3, response.Outcomes.Rescued)
	assert.EqualValues(t, 2, response.Outcomes.Unanswered)
	// A dashboard without a principal reads every installation over the last 24 hours.
	assert.Empty(t, gotInstallation)
	assert.Equal(t, 24*time.Hour, gotTo.Sub(gotFrom))

	ship := stepByID(t, response, "ship")
	assert.Equal(t, "observed", ship.Status)
	assert.Contains(t, ship.Evidence, response.Release.Display)
	assert.Equal(t, response.GeneratedAt, ship.ObservedAt)
	for _, step := range response.Steps[:7] {
		assert.Equal(t, "unknown", step.Status, step.ID)
	}
}

func TestHealthOverviewFailedReadinessIsNotMaskedByCatalog(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Readiness: healthCheckerFunc(func(context.Context) error { return errors.New("private db detail") }),
		Outcomes: healthOutcomeReaderFunc(func(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error) {
			return turnrecord.ServingOutcomes{}, nil
		}),
	})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "not_ready", response.Readiness.Status)
	assert.Equal(t, "ok", response.Outcomes.Status)
	assert.EqualValues(t, 0, response.Outcomes.Operations)
	ship := stepByID(t, response, "ship")
	assert.Equal(t, "failed", ship.Status)
	assert.NotContains(t, ship.Evidence, "private db detail")
	assert.NotContains(t, ship.Evidence, "rel-")
}

func TestHealthOverviewOutcomeStoreFailureLeavesOtherSignalsStanding(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Readiness: healthCheckerFunc(func(context.Context) error { return nil }),
		Outcomes: healthOutcomeReaderFunc(func(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error) {
			return turnrecord.ServingOutcomes{}, errors.New("private db detail")
		}),
	})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ready", response.Readiness.Status)
	assert.Equal(t, "unavailable", response.Outcomes.Status)
	assert.Positive(t, response.Catalog.ModelCount)
	assert.NotContains(t, response.raw, "error")
}

func TestHealthOverviewCatalogSeparatesConnectedAndUnconnectedProviders(t *testing.T) {
	_, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.NotEmpty(t, response.Catalog.CatalogProviders)
	// No provider is connected in this test, so every catalog provider is listed as unconnected.
	assert.Empty(t, response.Catalog.ConnectedProviders)
	assert.Equal(t, response.Catalog.CatalogProviders, response.Catalog.UnconnectedProviders)
	assert.Len(t, response.Catalog.UnconnectedProviders, len(response.Catalog.CatalogProviders))
	assert.Len(t, response.Catalog.Models, response.Catalog.ModelCount)

	var aliased int
	seen := map[string]map[string]string{}
	for _, model := range response.Catalog.Models {
		require.NotEmpty(t, model.Provider)
		for _, binding := range model.Bindings {
			if binding.Alias {
				aliased++
			}
			if seen[model.Model][binding.Provider] != "" {
				t.Fatalf("duplicate binding %s/%s", model.Model, binding.Provider)
			}
			if seen[model.Model] == nil {
				seen[model.Model] = map[string]string{}
			}
			seen[model.Model][binding.Provider] = binding.UpstreamID
		}
	}
	assert.Positive(t, aliased, "catalog carries at least one provider alias")
	assert.Equal(t, response.Catalog.BindingCount, func() int {
		n := 0
		for _, m := range response.Catalog.Models {
			n += len(m.Bindings)
		}
		return n
	}())

	// Connecting one provider moves exactly that provider out of the unconnected set.
	_, connected := requestHealth(t, admin.HealthOverviewHandler{EnvProviders: response.Catalog.UnconnectedProviders[:1]})
	assert.Equal(t, response.Catalog.UnconnectedProviders[:1], connected.Catalog.ConnectedProviders)
	assert.Equal(t, response.Catalog.UnconnectedProviders[1:], connected.Catalog.UnconnectedProviders)
	assert.Equal(t, response.Catalog.ModelCount, connected.Catalog.ModelCount, "connecting a provider does not change the catalog")
}

func TestHealthOverviewRejectsUnauthorizedCallers(t *testing.T) {
	engine := healthEngine(admin.HealthOverviewHandler{})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/health", nil))
	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "catalog")
}

func TestHealthOverviewCountsConnectedEndpointsAndAliasesWithoutKeyMaterial(t *testing.T) {
	host := "https://provider.example/v1"
	name := "team endpoint"
	keys := []*auth.ExternalAPIKey{
		{ID: "a", InstallationID: testInstallationID, Provider: "provider-a", Name: &name, KeyPrefix: "sk-aaaaa", KeySuffix: "zzzz", BaseURL: host, ModelAliases: map[string]string{"model-x": "vendor/model-x"}},
		{ID: "b", InstallationID: testInstallationID, Provider: "provider-a", KeyPrefix: "sk-bbbbb", KeySuffix: "yyyy"},
		{ID: "c", InstallationID: testInstallationID, Provider: "provider-b", KeyPrefix: "sk-ccccc", KeySuffix: "xxxx"},
	}
	code, response := requestHealthWithKeys(t, admin.HealthOverviewHandler{}, "/admin/v1/health", keys...)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 3, response.Endpoints.Configured)
	assert.Equal(t, map[string]int{"provider-a": 2, "provider-b": 1}, response.Endpoints.ByProvider)
	assert.Equal(t, 1, response.Endpoints.AliasCount)
	assert.Equal(t, 1, response.Endpoints.CustomHosts)
	body := response.raw
	for _, raw := range body {
		assert.NotContains(t, string(raw), "sk-aaaaa")
		assert.NotContains(t, string(raw), host)
		assert.NotContains(t, string(raw), name)
	}
}
