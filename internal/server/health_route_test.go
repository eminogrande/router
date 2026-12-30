package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/server"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const healthRouteToken = "rk_health_route_test"

type healthOutcomeStub struct {
	calls int
}

func (s *healthOutcomeStub) ServingOutcomes(context.Context, string, time.Time, time.Time) (turnrecord.ServingOutcomes, error) {
	s.calls++
	return turnrecord.ServingOutcomes{Operations: 4, Answered: 3, Rescued: 1, Unanswered: 1}, nil
}

func TestHealthRouteIsAdminOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	installation := &auth.Installation{ID: "installation-1"}
	repo := readKeyRepo{installation: installation, scopes: map[string]auth.APIKeyScope{healthRouteToken: auth.ScopeRouting}}
	svc := auth.NewService(nil, repo, nil, nil, auth.NoOpAPIKeyCache{}, nil, time.Now).WithAdminPassword("synthetic operator")
	outcomes := &healthOutcomeStub{}
	engine := gin.New()
	server.RegisterWithFeatures(engine, svc, server.Services{}, fakeHMMRosterSource{}, server.DeploymentModeSelfHosted, nil, healthCheckerFunc(func(context.Context) error { return nil }), nil, nil, server.Features{ServingOutcomes: outcomes})

	get := func(withCookie bool, cookie, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/health", nil)
		if token != "" {
			req.Header.Set(auth.RouterKeyHeader, token)
		}
		if withCookie {
			req.AddCookie(&http.Cookie{Name: auth.AdminSessionCookieName, Value: cookie, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w
	}

	session, _, err := svc.IssueAdminSession()
	require.NoError(t, err)

	routingKeyOnly := get(false, "", healthRouteToken)
	require.Equal(t, http.StatusUnauthorized, routingKeyOnly.Code, "a valid routing key must not read deployment details")
	assert.NotContains(t, routingKeyOnly.Body.String(), "steps")
	assert.Zero(t, outcomes.calls)

	require.Equal(t, http.StatusUnauthorized, get(true, "invalid", healthRouteToken).Code)
	require.Equal(t, http.StatusUnauthorized, get(false, "", "").Code)
	assert.Zero(t, outcomes.calls)

	admin := get(true, session, "")
	require.Equal(t, http.StatusOK, admin.Code, admin.Body.String())
	var body struct {
		Readiness struct {
			Status string `json:"status"`
		} `json:"readiness"`
		Outcomes struct {
			Status             string `json:"status"`
			RecordedOperations int64  `json:"recorded_operations"`
		} `json:"outcomes"`
		Steps []struct {
			ID string `json:"id"`
		} `json:"steps"`
	}
	require.NoError(t, json.Unmarshal(admin.Body.Bytes(), &body))
	assert.Equal(t, "ready", body.Readiness.Status)
	assert.Equal(t, "ok", body.Outcomes.Status)
	assert.EqualValues(t, 4, body.Outcomes.RecordedOperations)
	require.Len(t, body.Steps, 8)
	assert.Equal(t, "discover", body.Steps[0].ID)
	assert.Equal(t, "publish", body.Steps[7].ID)
	assert.Equal(t, 1, outcomes.calls)
}
