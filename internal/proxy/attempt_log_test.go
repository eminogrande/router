package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

type turnLogRecord struct {
	Msg   string
	Attrs map[string]any
}

func (r turnLogRecord) attr(t *testing.T, key string) any {
	t.Helper()
	value, ok := r.Attrs[key]
	require.True(t, ok, "%s line has no %s: %v", r.Msg, key, r.Attrs)
	return value
}

func (r turnLogRecord) number(t *testing.T, key string) json.Number {
	t.Helper()
	number, ok := r.attr(t, key).(json.Number)
	require.True(t, ok, "%s line %s is not a number: %v", r.Msg, key, r.Attrs)
	return number
}

func turnLogRecords(t *testing.T, logs *bytes.Buffer, prefix string) []turnLogRecord {
	t.Helper()
	var records []turnLogRecord
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var attrs map[string]any
		require.NoError(t, decoder.Decode(&attrs))
		msg, _ := attrs["msg"].(string)
		if strings.HasPrefix(msg, prefix) {
			records = append(records, turnLogRecord{Msg: msg, Attrs: attrs})
		}
	}
	return records
}

func loggedTurn(t *testing.T, stubs []*fakeProvider, choices []router.Decision) (*httptest.ResponseRecorder, *bytes.Buffer) {
	t.Helper()
	const strategy router.Strategy = "test-auto"
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	for i, d := range choices {
		clients[d.Provider] = stubs[i]
		keyed[d.Provider] = struct{}{}
	}
	scorer := &backupScorer{choices: choices}
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(&capturingBillingRepo{})},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer})
	logs := &bytes.Buffer{}
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	ctx = observability.WithLogger(ctx, slog.New(slog.NewJSONHandler(logs, nil)))
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"Explain a tree."}]}`)
	_ = svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
	return rec, logs
}

func unavailableRoutes(t *testing.T) (choices []router.Decision, stubs []*fakeProvider) {
	t.Helper()
	choices = backupPool(t, 3).choices
	for range choices {
		stubs = append(stubs, &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{
			Status: http.StatusServiceUnavailable,
			Body:   []byte(`{"error":{"message":"overloaded\ntry again"}}`),
		}})
	}
	return choices, stubs
}

func TestTurnLogsListEveryAttemptAndTheStopReason(t *testing.T) {
	choices, stubs := unavailableRoutes(t)

	rec, logs := loggedTurn(t, stubs, choices)

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	calls := 0
	for _, stub := range stubs {
		calls += len(stub.proxyBodies)
	}
	require.Greater(t, calls, len(stubs), "the turn must walk past the routed model")
	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.Len(t, attempts, calls, "one log line per upstream attempt")
	for index, attempt := range attempts {
		require.Equal(t, json.Number(strconv.Itoa(index)), attempt.number(t, "attempt_index"))
		require.Equal(t, "failed", attempt.attr(t, "outcome"))
		require.Equal(t, json.Number(strconv.Itoa(http.StatusServiceUnavailable)), attempt.number(t, "upstream_status"))
		require.Equal(t, "upstream_5xx", attempt.attr(t, "error_class"))
		require.Equal(t, "upstream returned status 503 (buffered)", attempt.attr(t, "message"))
		require.NotEmpty(t, attempt.attr(t, "model"))
		require.NotEmpty(t, attempt.attr(t, "provider"))
	}
	stops := turnLogRecords(t, logs, "Failover loop stopped")
	require.Len(t, stops, 1, "one stop line per turn")
	require.Equal(t, "no_route_left", stops[0].attr(t, "reason"))
	require.Equal(t, json.Number("0"), stops[0].number(t, "routes_left"))
	tried, err := stops[0].number(t, "routes_tried").Int64()
	require.NoError(t, err)
	require.Positive(t, tried)
}

func TestTurnLogStopReasonIsAnswerSentWhenARescueServes(t *testing.T) {
	choices, stubs := unavailableRoutes(t)
	last := len(stubs) - 1
	stubs[last] = &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
		writeOpenAISuccess(w, choices[last].Model)
	}}

	rec, logs := loggedTurn(t, stubs, choices)

	require.Equal(t, http.StatusOK, rec.Code)
	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	served := attempts[len(attempts)-1]
	require.Equal(t, "served", served.attr(t, "outcome"))
	require.Equal(t, choices[last].Model, served.attr(t, "model"))
	require.Equal(t, json.Number(strconv.Itoa(http.StatusOK)), served.number(t, "upstream_status"))
	stops := turnLogRecords(t, logs, "Failover loop stopped")
	require.Len(t, stops, 1)
	require.Equal(t, "answer_already_sent", stops[0].attr(t, "reason"))
}
