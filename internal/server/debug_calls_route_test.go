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

const debugCallsRouteToken = "rk_debug_calls_route_test"

type debugCallsOutcomeStub struct {
	calls int
}

func (s *debugCallsOutcomeStub) DebugCalls(context.Context, turnrecord.DebugCallsQuery) (turnrecord.DebugCallsResult, error) {
	s.calls++
	return turnrecord.DebugCallsResult{
		Summary: turnrecord.DebugCallsSummary{TotalCalls: 3, Answered: 2, Rescued: 1, FailedUnanswered: 1},
		Calls:   []turnrecord.DebugCall{{RequestID: "req-1", Answered: true, StatusCode: 200}},
	}, nil
}

func TestDebugCallsRouteIsAdminOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	installation := &auth.Installation{ID: "installation-1"}
	repo := readKeyRepo{installation: installation, scopes: map[string]auth.APIKeyScope{debugCallsRouteToken: auth.ScopeRouting}}
	svc := auth.NewService(nil, repo, nil, nil, auth.NoOpAPIKeyCache{}, nil, time.Now).WithAdminPassword("synthetic operator")
	reader := &debugCallsOutcomeStub{}
	engine := gin.New()
	server.RegisterWithFeatures(engine, svc, server.Services{}, fakeHMMRosterSource{}, server.DeploymentModeSelfHosted, nil, healthCheckerFunc(func(context.Context) error { return nil }), nil, nil, server.Features{DebugCalls: reader})

	get := func(withCookie bool, cookie, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/debug/calls", nil)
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

	routingKeyOnly := get(false, "", debugCallsRouteToken)
	require.Equal(t, http.StatusUnauthorized, routingKeyOnly.Code, "a valid routing key must not read call diagnostics")
	assert.Zero(t, reader.calls)

	require.Equal(t, http.StatusUnauthorized, get(true, "invalid", debugCallsRouteToken).Code)
	require.Equal(t, http.StatusUnauthorized, get(false, "", "").Code)
	assert.Zero(t, reader.calls)

	admin := get(true, session, "")
	require.Equal(t, http.StatusOK, admin.Code, admin.Body.String())
	var body struct {
		Summary struct {
			TotalCalls int64 `json:"total_calls"`
			Rescued    int64 `json:"rescued"`
		} `json:"summary"`
		Calls []struct {
			RequestID string `json:"request_id"`
		} `json:"calls"`
	}
	require.NoError(t, json.Unmarshal(admin.Body.Bytes(), &body))
	assert.EqualValues(t, 3, body.Summary.TotalCalls)
	assert.EqualValues(t, 1, body.Summary.Rescued)
	require.Len(t, body.Calls, 1)
	assert.Equal(t, "req-1", body.Calls[0].RequestID)
	assert.Equal(t, 1, reader.calls)
}
