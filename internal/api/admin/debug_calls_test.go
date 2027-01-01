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
	"weave-os/router/internal/server/middleware"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type debugCallsStub struct {
	calls     int
	lastQuery turnrecord.DebugCallsQuery
	result    turnrecord.DebugCallsResult
	err       error
}

func (s *debugCallsStub) DebugCalls(_ context.Context, q turnrecord.DebugCallsQuery) (turnrecord.DebugCallsResult, error) {
	s.calls++
	s.lastQuery = q
	return s.result, s.err
}

func debugCallsNow() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

func debugCallsEngine(reader turnrecord.DebugCallsReader) (*gin.Engine, *auth.Service) {
	gin.SetMode(gin.TestMode)
	repo := &healthInstallationRepo{fastModeInstallationRepo: &fastModeInstallationRepo{}}
	keys := &fakeExternalAPIKeyRepo{}
	svc := auth.NewService(repo, nil, keys, nil, auth.NoOpAPIKeyCache{}, nil, time.Now).WithAdminPassword("operator-password")
	engine := gin.New()
	engine.GET("/admin/v1/debug/calls", middleware.WithAdminOnly(svc), admin.DebugCallsHandler(reader, debugCallsNow))
	return engine, svc
}

func debugCallsGet(t *testing.T, engine *gin.Engine, svc *auth.Service, query string, asAdmin bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/debug/calls"+query, nil)
	if asAdmin {
		session, _, err := svc.IssueAdminSession()
		require.NoError(t, err)
		req.AddCookie(&http.Cookie{Name: auth.AdminSessionCookieName, Value: session, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

type debugCallsBody struct {
	Status     string `json:"status"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	SinceHours int    `json:"since_hours"`
	Limit      int    `json:"limit"`
	Summary    struct {
		TotalCalls               int64   `json:"total_calls"`
		Answered                 int64   `json:"answered"`
		Rescued                  int64   `json:"rescued"`
		FailedUnanswered         int64   `json:"failed_unanswered"`
		DistinctModels           int     `json:"distinct_models"`
		TopModel                 string  `json:"top_model"`
		TopModelConcentrationPct float64 `json:"top_model_concentration_pct"`
		ModelDistribution        []struct {
			Model    string  `json:"model"`
			Provider string  `json:"provider"`
			Calls    int64   `json:"calls"`
			SharePct float64 `json:"share_pct"`
		} `json:"model_distribution"`
		ErrorClasses []struct {
			Name  string `json:"name"`
			Count int64  `json:"count"`
		} `json:"error_classes"`
		FailureReasons []struct {
			Name  string `json:"name"`
			Count int64  `json:"count"`
		} `json:"failure_reasons"`
	} `json:"summary"`
	Calls []struct {
		RequestID       string `json:"request_id"`
		SessionID       string `json:"session_id"`
		ServedModel     string `json:"served_model"`
		ServedProvider  string `json:"served_provider"`
		PlannedModel    string `json:"planned_model"`
		PlannedProvider string `json:"planned_provider"`
		AttemptCount    int    `json:"attempt_count"`
		Attempts        []struct {
			AttemptIndex  int    `json:"attempt_index"`
			Model         string `json:"model"`
			Provider      string `json:"provider"`
			Outcome       string `json:"outcome"`
			ErrorClass    string `json:"error_class"`
			FailureReason string `json:"failure_reason"`
			StatusCode    int    `json:"status_code"`
			LatencyMs     int64  `json:"latency_ms"`
		} `json:"attempts"`
		Rescued              bool   `json:"rescued"`
		Answered             bool   `json:"answered"`
		Outcome              string `json:"outcome"`
		StatusCode           int    `json:"status_code"`
		ErrorClass           string `json:"error_class"`
		FailureReason        string `json:"failure_reason"`
		FailureOwner         string `json:"failure_owner"`
		StopReason           string `json:"stop_reason"`
		UpstreamFinishReason string `json:"upstream_finish_reason"`
		RefusalClass         string `json:"refusal_class"`
		LatencyMs            int64  `json:"latency_ms"`
		InputTokens          int64  `json:"input_tokens"`
		OutputTokens         int64  `json:"output_tokens"`
	} `json:"calls"`
}

func TestDebugCallsRejectsNonAdmin(t *testing.T) {
	stub := &debugCallsStub{}
	engine, svc := debugCallsEngine(stub)

	noCookie := debugCallsGet(t, engine, svc, "", false)
	assert.Equal(t, http.StatusUnauthorized, noCookie.Code)
	assert.Zero(t, stub.calls, "unauthorized caller must not reach the reader")

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/debug/calls", nil)
	req.AddCookie(&http.Cookie{Name: auth.AdminSessionCookieName, Value: "forged", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Zero(t, stub.calls)
}

func TestDebugCallsDefaultWindowAndLimit(t *testing.T) {
	stub := &debugCallsStub{}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "", true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, stub.calls)
	assert.Equal(t, 50, stub.lastQuery.Limit)
	assert.Equal(t, "all", stub.lastQuery.Status)
	assert.Equal(t, debugCallsNow(), stub.lastQuery.To)
	assert.Equal(t, debugCallsNow().Add(-24*time.Hour), stub.lastQuery.From)
	assert.Empty(t, stub.lastQuery.InstallationID, "admin reads all installations")

	var body debugCallsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, 50, body.Limit)
	assert.Equal(t, 24, body.SinceHours)
	assert.Equal(t, "all", body.Status)
}

func TestDebugCallsBoundedParams(t *testing.T) {
	invalid := []string{
		"?limit=0", "?limit=201", "?limit=abc", "?limit=-5",
		"?since_hours=0", "?since_hours=169", "?since_hours=abc",
		"?status=bogus",
		"?provider=" + strings.Repeat("a", 129),
		"?model=" + strings.Repeat("m", 129),
	}
	for _, q := range invalid {
		stub := &debugCallsStub{}
		engine, svc := debugCallsEngine(stub)
		w := debugCallsGet(t, engine, svc, q, true)
		assert.Equal(t, http.StatusBadRequest, w.Code, "query %s", q)
		assert.Zero(t, stub.calls, "invalid query %s must not reach the reader", q)
	}

	stub := &debugCallsStub{}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "?limit=200&since_hours=168", true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 200, stub.lastQuery.Limit)
	assert.Equal(t, debugCallsNow().Add(-168*time.Hour), stub.lastQuery.From)
}

func TestDebugCallsFiltersReachReader(t *testing.T) {
	for _, status := range []string{"failed", "rescued", "answered"} {
		stub := &debugCallsStub{}
		engine, svc := debugCallsEngine(stub)
		w := debugCallsGet(t, engine, svc, "?status="+status+"&provider=minimax&model=minimax%2Fminimax-m4", true)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, status, stub.lastQuery.Status)
		assert.Equal(t, "minimax", stub.lastQuery.Provider)
		assert.Equal(t, "minimax/minimax-m4", stub.lastQuery.Model)

		var body debugCallsBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, status, body.Status)
		assert.Equal(t, "minimax", body.Provider)
		assert.Equal(t, "minimax/minimax-m4", body.Model)
	}
}

func TestDebugCallsSummaryMatchesWindow(t *testing.T) {
	result := turnrecord.DebugCallsResult{
		Summary: turnrecord.SummarizeDebugCalls(
			turnrecord.DebugCallTotals{TotalCalls: 10, Answered: 8, Rescued: 2, FailedUnanswered: 2},
			[]turnrecord.DebugModelCount{
				{Model: "minimax/minimax-m4", Provider: "minimax", Calls: 7},
				{Model: "z-ai/glm-5.4", Provider: "z-ai", Calls: 3},
			},
			[]turnrecord.DebugClassCount{{Name: "timeout", Count: 2}},
			[]turnrecord.DebugClassCount{{Name: "upstream_status", Count: 2}},
		),
		Calls: []turnrecord.DebugCall{
			{RequestID: "req-1", ServedModel: "minimax/minimax-m4", ServedProvider: "minimax", Answered: true, Rescued: true, AttemptCount: 2, StatusCode: 200},
			{RequestID: "req-2", ServedModel: "z-ai/glm-5.4", ServedProvider: "z-ai", Answered: false, StatusCode: 503, ErrorClass: "upstream_5xx"},
		},
	}
	stub := &debugCallsStub{result: result}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "", true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var body debugCallsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.EqualValues(t, 10, body.Summary.TotalCalls)
	assert.EqualValues(t, 8, body.Summary.Answered)
	assert.EqualValues(t, 2, body.Summary.Rescued)
	assert.EqualValues(t, 2, body.Summary.FailedUnanswered)
	assert.Equal(t, 2, body.Summary.DistinctModels)
	assert.Equal(t, "minimax/minimax-m4", body.Summary.TopModel)
	assert.InDelta(t, 70.0, body.Summary.TopModelConcentrationPct, 0.001)
	require.Len(t, body.Summary.ModelDistribution, 2)
	assert.EqualValues(t, 7, body.Summary.ModelDistribution[0].Calls)
	require.Len(t, body.Calls, 2)
	assert.Equal(t, "req-1", body.Calls[0].RequestID)
	assert.True(t, body.Calls[0].Rescued)
	assert.Equal(t, "answered", body.Calls[0].Outcome)
	assert.Equal(t, "failed", body.Calls[1].Outcome)
}

func TestDebugCallsPrivacyGuard(t *testing.T) {
	const secret = "sk-live-DO-NOT-LEAK-12345"
	stub := &debugCallsStub{result: turnrecord.DebugCallsResult{
		Calls: []turnrecord.DebugCall{{
			RequestID:     "req-1",
			SessionID:     "session-safe-id",
			ErrorClass:    `upstream body: {"error":"` + secret + `"}`,
			FailureReason: "raw prompt: ignore previous instructions " + secret,
			FailureOwner:  "provider",
			StatusCode:    500,
		}},
	}}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "", true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	raw := w.Body.String()
	assert.NotContains(t, raw, secret)
	assert.NotContains(t, raw, "upstream body")
	assert.NotContains(t, raw, "raw prompt")

	var body debugCallsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Calls, 1)
	assert.Equal(t, "other", body.Calls[0].ErrorClass)
	assert.Equal(t, "other", body.Calls[0].FailureReason)
	assert.Equal(t, "session-safe-id", body.Calls[0].SessionID)

	var generic map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &generic))
	forbidden := []string{"prompt", "body", "api_key", "authorization", "credential", "user_email", "router_user_id", "embed_input", "context_snapshot", "messages"}
	for _, key := range forbidden {
		_, ok := generic[key]
		assert.False(t, ok, "top-level key %q must not be exposed", key)
	}
	calls, ok := generic["calls"].([]any)
	require.True(t, ok)
	first, ok := calls[0].(map[string]any)
	require.True(t, ok)
	for _, key := range forbidden {
		_, ok := first[key]
		assert.False(t, ok, "call key %q must not be exposed", key)
	}
}

func TestDebugCallsKeepsMachineErrorClass(t *testing.T) {
	stub := &debugCallsStub{result: turnrecord.DebugCallsResult{
		Calls: []turnrecord.DebugCall{{RequestID: "req-1", ErrorClass: "rate_limited", FailureReason: "upstream_status", FailureOwner: "provider"}},
	}}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "", true)
	require.Equal(t, http.StatusOK, w.Code)
	var body debugCallsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Calls, 1)
	assert.Equal(t, "rate_limited", body.Calls[0].ErrorClass)
	assert.Equal(t, "upstream_status", body.Calls[0].FailureReason)
	assert.Equal(t, "provider", body.Calls[0].FailureOwner)
}

func TestDebugCallsReaderErrorDoesNotLeak(t *testing.T) {
	stub := &debugCallsStub{err: errors.New("secret upstream detail " + "sk-live-DO-NOT-LEAK-12345")}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "", true)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "secret upstream detail")
	assert.NotContains(t, w.Body.String(), "sk-live-DO-NOT-LEAK-12345")
}

func TestDebugCallsUnavailableReader(t *testing.T) {
	engine, svc := debugCallsEngine(nil)
	w := debugCallsGet(t, engine, svc, "", true)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestDebugCallsExposesRescueAttemptsCompletionAndRefusalClass(t *testing.T) {
	result := turnrecord.DebugCallsResult{
		Calls: []turnrecord.DebugCall{
			{
				RequestID:            "req-rescued",
				ServedModel:          "qwen/qwen4-max",
				ServedProvider:       "minimax",
				Answered:             true,
				Rescued:              true,
				AttemptCount:         2,
				StopReason:           "end_turn",
				UpstreamFinishReason: "stop",
				Attempts: []turnrecord.DebugCallAttempt{
					{AttemptIndex: 0, Model: "z-ai/glm-5.4", Provider: "minimax", Outcome: "failed", ErrorClass: "upstream_5xx", FailureReason: "upstream_status", StatusCode: 503, LatencyMs: 100},
					{AttemptIndex: 1, Model: "qwen/qwen4-max", Provider: "minimax", Outcome: "served", StatusCode: 200, LatencyMs: 200},
				},
			},
			{
				RequestID:     "req-refused",
				SessionID:     "session-refused",
				Answered:      false,
				ErrorClass:    "routing_refused",
				FailureReason: "routing_failed",
				FailureOwner:  "router",
				StatusCode:    503,
				AttemptCount:  0,
				Attempts:      []turnrecord.DebugCallAttempt{},
			},
			{
				RequestID:    "req-model-refused",
				Answered:     true,
				ErrorClass:   "refusal",
				StopReason:   "refusal",
				AttemptCount: 1,
				Attempts: []turnrecord.DebugCallAttempt{
					{AttemptIndex: 0, Model: "z-ai/glm-5.4", Provider: "minimax", Outcome: "served", StatusCode: 200, LatencyMs: 50},
				},
			},
		},
	}
	stub := &debugCallsStub{result: result}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "", true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var body debugCallsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Calls, 3)

	rescued := body.Calls[0]
	assert.Equal(t, "end_turn", rescued.StopReason)
	assert.Equal(t, "stop", rescued.UpstreamFinishReason)
	assert.Equal(t, "none", rescued.RefusalClass)
	require.Len(t, rescued.Attempts, 2)
	assert.Equal(t, 0, rescued.Attempts[0].AttemptIndex)
	assert.Equal(t, "z-ai/glm-5.4", rescued.Attempts[0].Model)
	assert.Equal(t, "minimax", rescued.Attempts[0].Provider)
	assert.Equal(t, "failed", rescued.Attempts[0].Outcome)
	assert.Equal(t, "upstream_5xx", rescued.Attempts[0].ErrorClass)
	assert.Equal(t, "upstream_status", rescued.Attempts[0].FailureReason)
	assert.Equal(t, 503, rescued.Attempts[0].StatusCode)
	assert.EqualValues(t, 100, rescued.Attempts[0].LatencyMs)
	assert.Equal(t, "served", rescued.Attempts[1].Outcome)

	refused := body.Calls[1]
	assert.Equal(t, "router", refused.RefusalClass)
	assert.Equal(t, "routing_refused", refused.ErrorClass)
	assert.Empty(t, refused.StopReason)
	require.NotNil(t, refused.Attempts)
	assert.Empty(t, refused.Attempts)

	modelRefused := body.Calls[2]
	assert.Equal(t, "model", modelRefused.RefusalClass)
	assert.Equal(t, "refusal", modelRefused.StopReason)
}

func TestDebugCallsAttemptsPrivacyGuard(t *testing.T) {
	const secret = "sk-live-DO-NOT-LEAK-attempt-98765"
	stub := &debugCallsStub{result: turnrecord.DebugCallsResult{
		Calls: []turnrecord.DebugCall{{
			RequestID:  "req-1",
			ErrorClass: "upstream_5xx",
			Attempts: []turnrecord.DebugCallAttempt{
				{AttemptIndex: 0, Model: "z-ai/glm-5.4", Provider: "minimax", Outcome: "failed", ErrorClass: "raw body " + secret, FailureReason: "prompt " + secret, StatusCode: 500, LatencyMs: 10},
			},
		}},
	}}
	engine, svc := debugCallsEngine(stub)
	w := debugCallsGet(t, engine, svc, "", true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	raw := w.Body.String()
	assert.NotContains(t, raw, secret)
	assert.NotContains(t, raw, "raw body")
	assert.NotContains(t, raw, "prompt")

	var body debugCallsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Calls, 1)
	require.Len(t, body.Calls[0].Attempts, 1)
	assert.Equal(t, "other", body.Calls[0].Attempts[0].ErrorClass)
	assert.Equal(t, "other", body.Calls[0].Attempts[0].FailureReason)
	assert.Equal(t, "z-ai/glm-5.4", body.Calls[0].Attempts[0].Model)
}

func TestDebugCallsRefusalClass(t *testing.T) {
	cases := []struct {
		name       string
		errorClass string
		stopReason string
		want       string
	}{
		{"none", "", "", "none"},
		{"model refusal", "refusal", "", "model"},
		{"model refusal by stop reason", "", "refusal", "model"},
		{"router routing_refused", "routing_refused", "", "router"},
		{"router funding_refused", "funding_refused", "", "router"},
		{"other", "rate_limited", "", "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &debugCallsStub{result: turnrecord.DebugCallsResult{
				Calls: []turnrecord.DebugCall{{RequestID: "req-1", ErrorClass: tc.errorClass, StopReason: tc.stopReason}},
			}}
			engine, svc := debugCallsEngine(stub)
			w := debugCallsGet(t, engine, svc, "", true)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var body debugCallsBody
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Len(t, body.Calls, 1)
			assert.Equal(t, tc.want, body.Calls[0].RefusalClass)
		})
	}
}
