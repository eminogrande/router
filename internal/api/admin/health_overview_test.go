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
	"weave-os/router/internal/router/catalog"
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

type healthChecklistReaderFunc func(context.Context) (catalog.RefreshChecklist, bool, error)

func (f healthChecklistReaderFunc) ReadRefreshChecklist(ctx context.Context) (catalog.RefreshChecklist, bool, error) {
	return f(ctx)
}

// healthInstallationRepo returns the configured admin installation without
// ever creating one; the handler must not write during a GET.
type healthInstallationRepo struct {
	*fastModeInstallationRepo
	installations []*auth.Installation
	createCalls   int
	listErr       error
}

func (r *healthInstallationRepo) Create(context.Context, auth.CreateInstallationParams) (*auth.Installation, error) {
	r.createCalls++
	return nil, errors.New("GET must not create an installation")
}

func (r *healthInstallationRepo) ListForExternalID(context.Context, string) ([]*auth.Installation, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.installations, nil
}

type healthOverview struct {
	admin.HealthOverviewResponse
	raw map[string]json.RawMessage
}

type healthFixture struct {
	repo *healthInstallationRepo
	keys []*auth.ExternalAPIKey
}

// healthEngine mounts the route the way the self-hosted server does: an
// admin-only route, never the routing-key path.
func healthEngine(handler admin.HealthOverviewHandler, fixture healthFixture) *gin.Engine {
	gin.SetMode(gin.TestMode)
	repo := fixture.repo
	if repo == nil {
		repo = &healthInstallationRepo{fastModeInstallationRepo: &fastModeInstallationRepo{}}
	}
	keys := &fakeExternalAPIKeyRepo{keys: fixture.keys}
	svc := auth.NewService(repo, nil, keys, nil, auth.NoOpAPIKeyCache{}, nil, time.Now).WithAdminPassword("operator-password")
	handler.Auth = svc
	engine := gin.New()
	engine.POST("/admin/v1/auth/login", admin.LoginHandler(svc, admin.Config{}))
	engine.GET("/admin/v1/health", middleware.WithAdminOnly(svc), handler.Handle)
	return engine
}

func requestHealthWithKeys(t *testing.T, handler admin.HealthOverviewHandler, keys ...*auth.ExternalAPIKey) (int, healthOverview) {
	t.Helper()
	return requestHealthFixture(t, handler, healthFixture{keys: keys})
}

func requestHealthFixture(t *testing.T, handler admin.HealthOverviewHandler, fixture healthFixture) (int, healthOverview) {
	t.Helper()
	engine := healthEngine(handler, fixture)
	login := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/auth/login", strings.NewReader(`{"password":"operator-password"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.7:4321"
	engine.ServeHTTP(login, req)
	require.Equal(t, http.StatusOK, login.Code)
	cookies := login.Result().Cookies()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/health", nil)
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

func requestHealth(t *testing.T, handler admin.HealthOverviewHandler) (int, healthOverview) {
	t.Helper()
	return requestHealthWithKeys(t, handler)
}

func stepIDs(response healthOverview) []string {
	ids := make([]string, 0, len(response.Steps))
	for _, step := range response.Steps {
		ids = append(ids, string(step.ID))
	}
	return ids
}

func TestHealthOverviewStepsCarryNoCommandsAndKeepScriptIdsAndOrder(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.Equal(t, http.StatusOK, code)
	require.Len(t, response.Steps, 8)
	assert.Equal(t, []string{"discover", "normalize", "reconcile", "probe", "benchmark", "simulate", "compare", "publish"}, stepIDs(response))
	reconcile := response.Steps[2]
	assert.Contains(t, reconcile.NextAction, "disposable checkout")
	assert.Contains(t, reconcile.NextAction, "lifecycle.json")
	body, err := json.Marshal(response.raw)
	require.NoError(t, err)
	assert.NotContains(t, string(body), "--json-out")
	assert.NotContains(t, string(body), "nuri_refresh_checklist.py")
	assert.NotContains(t, string(body), `"command"`)
}

func TestHealthOverviewChecklistStaysUnknownWithoutAReport(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unknown", response.RefreshChecklist.Status)
	assert.Empty(t, response.RefreshChecklist.AsOf)
	for _, step := range response.Steps {
		assert.Equal(t, admin.HealthStepStatusUnknown, step.Status, step.ID)
		assert.Empty(t, step.State, step.ID)
		assert.Nil(t, step.AgeHours, step.ID)
	}

	absent := admin.HealthOverviewHandler{Checklist: healthChecklistReaderFunc(func(context.Context) (catalog.RefreshChecklist, bool, error) {
		return catalog.RefreshChecklist{}, false, nil
	})}
	code, response = requestHealth(t, absent)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unknown", response.RefreshChecklist.Status)
	for _, step := range response.Steps {
		assert.Equal(t, admin.HealthStepStatusUnknown, step.Status, step.ID)
	}
}

func TestHealthOverviewChecklistReportEvidenceMapsEveryStepState(t *testing.T) {
	age := 2.5
	report := catalog.RefreshChecklist{
		AsOf: "2026-12-30T08:00:00Z", MaxAgeHours: 24, Overall: "review",
		Steps: []catalog.RefreshChecklistStep{
			{ID: "discover", State: "pass", AgeHours: &age},
			{ID: "normalize", State: "review", Reason: "2 unpriced offers need review"},
			{ID: "reconcile", State: "failed", Reason: "lifecycle PR is a draft"},
			{ID: "probe", State: "missing"},
			{ID: "benchmark", State: "stale", Reason: "timestamp is 30h old"},
			// An id outside the eight steps is ignored; "publish" stays unknown.
			{ID: "unexpected", State: "pass"},
		},
	}
	handler := admin.HealthOverviewHandler{Checklist: healthChecklistReaderFunc(func(context.Context) (catalog.RefreshChecklist, bool, error) {
		return report, true, nil
	})}
	code, response := requestHealth(t, handler)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", response.RefreshChecklist.Status)
	assert.Equal(t, "2026-12-30T08:00:00Z", response.RefreshChecklist.AsOf)
	assert.Equal(t, "review", response.RefreshChecklist.Overall)
	assert.InDelta(t, 24, response.RefreshChecklist.MaxAgeHours, 1e-9)

	require.Len(t, response.Steps, 8)
	byID := map[string]admin.HealthStep{}
	for _, step := range response.Steps {
		byID[step.ID] = step
	}
	assert.Equal(t, "pass", byID["discover"].State)
	assert.Equal(t, admin.HealthStepStatusObserved, byID["discover"].Status)
	require.NotNil(t, byID["discover"].AgeHours)
	assert.InDelta(t, age, *byID["discover"].AgeHours, 1e-9)

	assert.Equal(t, "review", byID["normalize"].State)
	assert.Equal(t, admin.HealthStepStatusUnknown, byID["normalize"].Status, "review is evidence, never observed")
	assert.Equal(t, "2 unpriced offers need review", byID["normalize"].Reason)

	assert.Equal(t, "failed", byID["reconcile"].State)
	assert.Equal(t, admin.HealthStepStatusFailed, byID["reconcile"].Status)
	assert.Equal(t, "lifecycle PR is a draft", byID["reconcile"].Reason)

	assert.Equal(t, "missing", byID["probe"].State)
	assert.Equal(t, admin.HealthStepStatusUnknown, byID["probe"].Status)
	assert.Equal(t, "stale", byID["benchmark"].State)
	assert.Equal(t, admin.HealthStepStatusUnknown, byID["benchmark"].Status)
	assert.Equal(t, "timestamp is 30h old", byID["benchmark"].Reason)

	assert.Empty(t, byID["publish"].State, "a step the report did not name stays unknown")
	assert.Equal(t, admin.HealthStepStatusUnknown, byID["publish"].Status)
	assert.NotEmpty(t, byID["publish"].NextAction)
}

func TestHealthOverviewChecklistReadFailureKeepsStepsUnknown(t *testing.T) {
	handler := admin.HealthOverviewHandler{Checklist: healthChecklistReaderFunc(func(context.Context) (catalog.RefreshChecklist, bool, error) {
		return catalog.RefreshChecklist{}, false, errors.New("permission denied: /srv/operator/report")
	})}
	code, response := requestHealth(t, handler)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unavailable", response.RefreshChecklist.Status)
	assert.Empty(t, response.RefreshChecklist.AsOf)
	for _, step := range response.Steps {
		assert.Equal(t, admin.HealthStepStatusUnknown, step.Status, step.ID)
		assert.Empty(t, step.Reason, step.ID)
	}
	body, err := json.Marshal(response.raw)
	require.NoError(t, err)
	assert.NotContains(t, string(body), "permission denied")
	assert.NotContains(t, string(body), "/srv/operator")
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
	assert.Equal(t, "unknown", response.Endpoints.Status)
	assert.Equal(t, 0, response.Endpoints.Configured)

	assert.Equal(t, []string{"discover", "normalize", "reconcile", "probe", "benchmark", "simulate", "compare", "publish"}, stepIDs(response))
	require.Len(t, response.Steps, 8)
	for _, step := range response.Steps {
		assert.Equal(t, admin.HealthStepStatusUnknown, step.Status, step.ID)
	}

	// Release facts the binary always carries are present; deployment facts are not.
	assert.NotEmpty(t, response.Release.Display)
	assert.Nil(t, response.Release.LastPolicyRefresh)
	assert.Nil(t, response.Release.SchemaVersion)
	assert.Nil(t, response.Release.ServingSource)
	// The policy release is named as serving policy, never as a model pool revision.
	release := mustObject(t, response.raw["release"])
	assert.Contains(t, release, "serving_policy_release_id")
	assert.NotContains(t, release, "policy_release_id")
}

func TestHealthOverviewSerializesEmptyArraysAsArrays(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.Equal(t, http.StatusOK, code)
	var catalog map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.raw["catalog"], &catalog))
	assert.Equal(t, "[]", string(catalog["configured_providers"]))
	var endpoints map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.raw["endpoints"], &endpoints))
	assert.Equal(t, "{}", string(endpoints["by_provider"]))

	// A fully configured catalog leaves the unconfigured list empty, never null.
	_, full := requestHealth(t, admin.HealthOverviewHandler{ConfiguredProviders: response.Catalog.CatalogProviders})
	var fullCatalog map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(full.raw["catalog"], &fullCatalog))
	assert.Equal(t, "[]", string(fullCatalog["unconfigured_providers"]))
	for _, raw := range []json.RawMessage{response.raw["steps"], catalog["catalog_providers"], catalog["models"]} {
		assert.NotEqual(t, "null", string(raw))
	}
}

func mustObject(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &object))
	return object
}

func mustField(t *testing.T, raw json.RawMessage, field string) json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &object))
	return object[field]
}

func TestHealthOverviewSeparatesReadinessReleaseAndServingEvidence(t *testing.T) {
	refreshed := time.Date(2026, 12, 30, 8, 55, 0, 0, time.UTC)
	var gotInstallation string
	var gotFrom, gotTo time.Time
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
		ConfiguredProviders: []string{"provider-b"},
	})
	require.Equal(t, http.StatusOK, code)

	assert.Equal(t, "ready", response.Readiness.Status)
	assert.Equal(t, "rel-7", response.Release.ServingPolicyReleaseID)
	require.NotNil(t, response.Release.LastPolicyRefresh)
	assert.Equal(t, "2026-12-30T08:55:00Z", *response.Release.LastPolicyRefresh)
	assert.True(t, response.Release.PolicyPolling)
	require.NotNil(t, response.Release.SchemaVersion)
	assert.EqualValues(t, 154, *response.Release.SchemaVersion)
	require.NotNil(t, response.Release.ServingSource)
	assert.Equal(t, "candidate", response.Release.ServingSource.Target)

	assert.Equal(t, "ok", response.Outcomes.Status)
	assert.EqualValues(t, 12, response.Outcomes.RecordedOperations)
	assert.EqualValues(t, 10, response.Outcomes.Answered)
	assert.EqualValues(t, 3, response.Outcomes.Rescued)
	assert.EqualValues(t, 2, response.Outcomes.Unanswered)
	assert.Empty(t, gotInstallation)
	assert.Equal(t, 24*time.Hour, gotTo.Sub(gotFrom))

	// No refresh step can turn observed from process state alone: the report
	// files are not read by the router.
	assert.Equal(t, []string{"discover", "normalize", "reconcile", "probe", "benchmark", "simulate", "compare", "publish"}, stepIDs(response))
	for _, step := range response.Steps {
		assert.Equal(t, admin.HealthStepStatusUnknown, step.Status, step.ID)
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
	assert.EqualValues(t, 0, response.Outcomes.RecordedOperations)
	assert.NotContains(t, string(mustField(t, response.raw["readiness"], "status")), "private db detail")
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
	assert.NotContains(t, string(mustField(t, response.raw["outcomes"], "status")), "private db detail")
}

func TestHealthOverviewCatalogSeparatesConfiguredAndUnconfiguredProviders(t *testing.T) {
	_, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.NotEmpty(t, response.Catalog.CatalogProviders)
	assert.Empty(t, response.Catalog.ConfiguredProviders)
	assert.Equal(t, response.Catalog.CatalogProviders, response.Catalog.UnconfiguredProviders)
	assert.Len(t, response.Catalog.Models, response.Catalog.ModelCount)

	var aliased int
	seen := map[string]map[string]string{}
	for _, model := range response.Catalog.Models {
		require.NotEmpty(t, model.Provider)
		for _, binding := range model.Bindings {
			if binding.Alias {
				aliased++
			}
			assert.False(t, binding.Configured, "no provider is configured in this fixture")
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
	total := 0
	for _, model := range response.Catalog.Models {
		total += len(model.Bindings)
	}
	assert.Equal(t, response.Catalog.BindingCount, total)

	// Configuring one provider moves exactly that provider out of the unconfigured set
	// and marks only its bindings configured: configured is not availability.
	configured := response.Catalog.UnconfiguredProviders[:1]
	_, connected := requestHealth(t, admin.HealthOverviewHandler{ConfiguredProviders: configured})
	assert.Equal(t, configured, connected.Catalog.ConfiguredProviders)
	assert.Equal(t, response.Catalog.UnconfiguredProviders[1:], connected.Catalog.UnconfiguredProviders)
	assert.Equal(t, response.Catalog.ModelCount, connected.Catalog.ModelCount, "configuring a provider does not change the catalog")
	for _, model := range connected.Catalog.Models {
		for _, binding := range model.Bindings {
			assert.Equal(t, binding.Provider == configured[0], binding.Configured, binding.Provider)
		}
	}
}

func TestHealthOverviewCatalogBindingsCarryAnEndpointPlan(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.Equal(t, http.StatusOK, code)
	allowed := map[string]bool{"included_subscription": true, "metered": true, "unknown": true}
	plans := map[string]int{}
	for _, model := range response.Catalog.Models {
		for _, binding := range model.Bindings {
			assert.True(t, allowed[binding.Plan], "binding %s/%s must carry a known endpoint plan, got %q", model.Model, binding.Provider, binding.Plan)
			plans[binding.Plan]++
			if !binding.Priced {
				assert.Equal(t, "unknown", binding.Plan, "an unpriced binding is unknown, never assumed included (%s/%s)", model.Model, binding.Provider)
			}
		}
	}
	// The live catalog really does distinguish included subscription endpoints
	// from metered ones; the unpriced-reads-unknown case is pinned synthetically
	// in TestHealthCatalogBindingCarriesItsEndpointPlan.
	assert.Positive(t, plans["included_subscription"], "the catalog surfaces included subscription bindings")
	assert.Positive(t, plans["metered"], "the catalog surfaces metered bindings")
	assert.Contains(t, string(mustField(t, response.raw["catalog"], "models")), `"plan"`, "the raw JSON carries the plan key on every binding")
}

func TestHealthOverviewReadsConfiguredEndpointsWithoutWritingOrLeakingKeys(t *testing.T) {
	host := "https://provider.example/v1"
	name := "team endpoint"
	keys := []*auth.ExternalAPIKey{
		{ID: "a", InstallationID: testInstallationID, Provider: "provider-a", Name: &name, KeyPrefix: "sk-aaaaa", KeySuffix: "zzzz", BaseURL: host, ModelAliases: map[string]string{"model-x": "vendor/model-x"}},
		{ID: "b", InstallationID: testInstallationID, Provider: "provider-a", KeyPrefix: "sk-bbbbb", KeySuffix: "yyyy"},
		{ID: "c", InstallationID: testInstallationID, Provider: "provider-b", KeyPrefix: "sk-ccccc", KeySuffix: "xxxx"},
	}
	repo := &healthInstallationRepo{
		fastModeInstallationRepo: &fastModeInstallationRepo{},
		installations:            []*auth.Installation{{ID: testInstallationID, ExternalID: auth.AdminInstallationExternalID}},
	}
	code, response := requestHealthFixture(t, admin.HealthOverviewHandler{ConfiguredProviders: []string{"provider-a"}}, healthFixture{repo: repo, keys: keys})
	require.Equal(t, http.StatusOK, code)
	assert.Zero(t, repo.createCalls, "a GET must read the admin installation, never create one")
	assert.Equal(t, "ok", response.Endpoints.Status)
	assert.Equal(t, []string{"provider-a", "provider-b"}, response.Catalog.ConfiguredProviders, "saved endpoint providers union with env configured providers, deduped")
	assert.NotContains(t, response.Catalog.UnconfiguredProviders, "provider-a")
	assert.NotContains(t, response.Catalog.UnconfiguredProviders, "provider-b")
	assert.Equal(t, 3, response.Endpoints.Configured)
	assert.Equal(t, map[string]int{"provider-a": 2, "provider-b": 1}, response.Endpoints.ByProvider)
	assert.Equal(t, 1, response.Endpoints.AliasCount)
	assert.Equal(t, 1, response.Endpoints.CustomHosts)
	for _, raw := range response.raw {
		assert.NotContains(t, string(raw), "sk-aaaaa")
		assert.NotContains(t, string(raw), host)
		assert.NotContains(t, string(raw), name)
	}
}

func TestHealthOverviewEndpointLookupFailureStaysUnknownWithoutWriting(t *testing.T) {
	repo := &healthInstallationRepo{
		fastModeInstallationRepo: &fastModeInstallationRepo{},
		listErr:                  errors.New("private database detail"),
	}
	code, response := requestHealthFixture(t, admin.HealthOverviewHandler{ConfiguredProviders: []string{"provider-a"}}, healthFixture{repo: repo})
	require.Equal(t, http.StatusOK, code)
	assert.Zero(t, repo.createCalls)
	assert.Equal(t, "unknown", response.Endpoints.Status)
	assert.Equal(t, 0, response.Endpoints.Configured)
	assert.Equal(t, "unknown", response.Readiness.Status)
	assert.Equal(t, []string{"provider-a"}, response.Catalog.ConfiguredProviders, "failed saved lookup must not add unconfirmed providers")
	assert.NotContains(t, string(response.raw["endpoints"]), "private database detail")
}

func TestHealthOverviewRejectsUnauthorizedCallers(t *testing.T) {
	engine := healthEngine(admin.HealthOverviewHandler{}, healthFixture{})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/health", nil))
	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "catalog")
}

func TestHealthOverviewSeparatesUserRequestsFromAncillaryOperations(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Now: func() time.Time { return now },
		Outcomes: healthOutcomeReaderFunc(func(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error) {
			return turnrecord.ServingOutcomes{
				Operations: 5, Answered: 3, Rescued: 1, Unanswered: 2,
				UserRequests:        turnrecord.OutcomeBreakdown{Recorded: 4, Answered: 3, Rescued: 1, ConfirmedExhausted: 1},
				AncillaryOperations: turnrecord.OutcomeBreakdown{Recorded: 1, PredispatchFailed: 1},
			}, nil
		}),
	})
	require.Equal(t, http.StatusOK, code)

	assert.Equal(t, "ok", response.Outcomes.Status)
	assert.EqualValues(t, 5, response.Outcomes.RecordedOperations)
	assert.EqualValues(t, 4, response.Outcomes.UserRequests.Recorded)
	assert.EqualValues(t, 3, response.Outcomes.UserRequests.Answered)
	assert.EqualValues(t, 1, response.Outcomes.UserRequests.Rescued)
	assert.EqualValues(t, 1, response.Outcomes.UserRequests.ConfirmedExhausted)
	assert.EqualValues(t, 0, response.Outcomes.UserRequests.Cancelled)
	assert.EqualValues(t, 0, response.Outcomes.UserRequests.PredispatchFailed)
	assert.EqualValues(t, 0, response.Outcomes.UserRequests.Incomplete)
	assert.EqualValues(t, 1, response.Outcomes.AncillaryOperations.Recorded)
	assert.EqualValues(t, 1, response.Outcomes.AncillaryOperations.PredispatchFailed)
	assert.EqualValues(t, 0, response.Outcomes.AncillaryOperations.ConfirmedExhausted)

	requests := mustObject(t, mustField(t, response.raw["outcomes"], "user_requests"))
	ancillary := mustObject(t, mustField(t, response.raw["outcomes"], "ancillary_operations"))
	assert.Contains(t, requests, "recorded")
	assert.Contains(t, requests, "confirmed_exhausted")
	assert.Contains(t, requests, "predispatch_failed")
	assert.Contains(t, requests, "incomplete")
	assert.Contains(t, ancillary, "recorded")
	assert.NotContains(t, string(response.raw["outcomes"]), "request-id")
}

func TestHealthOverviewAttributesAnsweredUserRequestsToTheServingProvider(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Now: func() time.Time { return now },
		Outcomes: healthOutcomeReaderFunc(func(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error) {
			return turnrecord.ServingOutcomes{
				Operations:   3,
				Answered:     3,
				UserRequests: turnrecord.OutcomeBreakdown{Recorded: 4, Answered: 3, Rescued: 1, ConfirmedExhausted: 1},
				ServedProviders: []turnrecord.ServedProvider{
					{Provider: "provider-b", Requests: 2},
					{Provider: "provider-a", Requests: 1},
					{Provider: "provider-c", Requests: 0},
				},
			}, nil
		}),
	})
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, response.Outcomes.ServedByProvider)
	assert.EqualValues(t, 3, response.Outcomes.ServedByProvider.SampleSize)
	assert.Equal(t, response.Outcomes.UserRequests.Answered, response.Outcomes.ServedByProvider.SampleSize)
	assert.Equal(t, []admin.HealthServedProvider{
		{Provider: "provider-b", Requests: 2},
		{Provider: "provider-a", Requests: 1},
	}, response.Outcomes.ServedByProvider.Providers)
	assert.Equal(t, "2026-12-29T09:00:00Z", response.Outcomes.From)
	assert.Equal(t, "2026-12-30T09:00:00Z", response.Outcomes.To)

	served := mustObject(t, mustField(t, response.raw["outcomes"], "served_by_provider"))
	assert.Contains(t, served, "sample_size")
	assert.Contains(t, served, "providers")
	assert.NotContains(t, string(mustField(t, response.raw["outcomes"], "served_by_provider")), "plan")
	assert.NotContains(t, string(mustField(t, response.raw["outcomes"], "served_by_provider")), "requested")
}

func TestHealthOverviewServedByProviderIsEmptyNotUnknownOnZeroServedTraffic(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Outcomes: healthOutcomeReaderFunc(func(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error) {
			return turnrecord.ServingOutcomes{}, nil
		}),
	})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", response.Outcomes.Status)
	require.NotNil(t, response.Outcomes.ServedByProvider)
	assert.Zero(t, response.Outcomes.ServedByProvider.SampleSize)
	assert.NotNil(t, response.Outcomes.ServedByProvider.Providers)
	assert.Empty(t, response.Outcomes.ServedByProvider.Providers)
	raw := mustField(t, response.raw["outcomes"], "served_by_provider")
	assert.Contains(t, string(raw), `"providers":[]`)
	assert.NotContains(t, string(raw), "null")
}

func TestHealthOverviewServedByProviderStandsOrFallsWithTheOutcomeRead(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{
		Outcomes: healthOutcomeReaderFunc(func(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error) {
			return turnrecord.ServingOutcomes{}, errors.New("private db detail")
		}),
	})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unavailable", response.Outcomes.Status)
	assert.Nil(t, response.Outcomes.ServedByProvider)
	assert.NotContains(t, string(response.raw["outcomes"]), "served_by_provider")
	assert.NotContains(t, string(response.raw["outcomes"]), "private db detail")

	code, unknown := requestHealth(t, admin.HealthOverviewHandler{})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unknown", unknown.Outcomes.Status)
	assert.Nil(t, unknown.Outcomes.ServedByProvider)
}

// The catalog snapshot time is the checklist report's own as_of, never the
// request-time generated_at. A readable, dated report surfaces it; the pool
// revision has no artifact on trunk and stays unknown.
func TestHealthOverviewSnapshotTimeIsChecklistAsOfNotRequestTime(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	report := catalog.RefreshChecklist{AsOf: "2026-12-30T06:00:00Z", MaxAgeHours: 24, Overall: "pass"}
	handler := admin.HealthOverviewHandler{
		Now: func() time.Time { return now },
		Checklist: healthChecklistReaderFunc(func(context.Context) (catalog.RefreshChecklist, bool, error) {
			return report, true, nil
		}),
	}
	code, response := requestHealth(t, handler)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "2026-12-30T06:00:00Z", response.SnapshotTime)
	assert.Equal(t, "2026-12-30T09:00:00Z", response.GeneratedAt)
	assert.NotEqual(t, response.GeneratedAt, response.SnapshotTime, "snapshot time is evidence time, not request time")
	assert.Equal(t, "unknown", response.Release.PoolRevision, "no catalog artifact carries a pool revision")
	// The serving policy release is never relabeled as the model pool revision.
	assert.NotEqual(t, response.Release.ServingPolicyReleaseID, response.Release.PoolRevision)
}

func TestHealthOverviewSnapshotTimeAndPoolRevisionUnknownWithoutEvidence(t *testing.T) {
	// No reader wired at all.
	code, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unknown", response.SnapshotTime)
	assert.Equal(t, "unknown", response.Release.PoolRevision)

	// A reader that finds no report.
	absent := admin.HealthOverviewHandler{Checklist: healthChecklistReaderFunc(func(context.Context) (catalog.RefreshChecklist, bool, error) {
		return catalog.RefreshChecklist{}, false, nil
	})}
	code, response = requestHealth(t, absent)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unknown", response.SnapshotTime)

	// An unreadable report never leaks a snapshot time.
	failing := admin.HealthOverviewHandler{Checklist: healthChecklistReaderFunc(func(context.Context) (catalog.RefreshChecklist, bool, error) {
		return catalog.RefreshChecklist{}, false, errors.New("permission denied")
	})}
	code, response = requestHealth(t, failing)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unknown", response.SnapshotTime)

	// A readable but undated report has no snapshot time.
	undated := admin.HealthOverviewHandler{Checklist: healthChecklistReaderFunc(func(context.Context) (catalog.RefreshChecklist, bool, error) {
		return catalog.RefreshChecklist{Overall: "pass"}, true, nil
	})}
	code, response = requestHealth(t, undated)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "unknown", response.SnapshotTime)
}

func TestHealthOverviewStepsCarryARunbookLinkAndStillNoCommand(t *testing.T) {
	code, response := requestHealth(t, admin.HealthOverviewHandler{})
	require.Equal(t, http.StatusOK, code)
	require.Len(t, response.Steps, 8)
	for _, step := range response.Steps {
		assert.NotEmpty(t, step.RunbookURL, step.ID)
		assert.Contains(t, step.RunbookURL, "docs/", "runbook points at an in-repo doc")
		assert.NotContains(t, step.RunbookURL, "scripts/", "a runbook link is not a command")
	}
	body, err := json.Marshal(response.raw)
	require.NoError(t, err)
	assert.NotContains(t, string(body), `"command"`)
	assert.NotContains(t, string(body), "nuri_refresh_checklist.py")
}
