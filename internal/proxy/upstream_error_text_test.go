package proxy_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/errorjournal"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

type capturedJournal struct {
	mu     sync.Mutex
	events []errorjournal.Event
}

func (c *capturedJournal) Record(_ context.Context, event errorjournal.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
}

func (c *capturedJournal) all() []errorjournal.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]errorjournal.Event(nil), c.events...)
}

func failingRoutes(t *testing.T, upstreamErr error) ([]router.Decision, []*fakeProvider) {
	t.Helper()
	choices, _ := unavailableRoutes(t)
	stubs := make([]*fakeProvider, 0, len(choices))
	for range choices {
		stubs = append(stubs, &fakeProvider{proxyErr: upstreamErr})
	}
	return choices, stubs
}

func loggedTurnWithJournal(t *testing.T, stubs []*fakeProvider, choices []router.Decision, journal errorjournal.Writer) (*httptest.ResponseRecorder, *bytes.Buffer) {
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
		ErrorJournal:             journal,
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

func TestAttemptLogKeepsTheUpstream4xxMessage(t *testing.T) {
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"Invalid value at 'messages[0].content'."}}`),
	})

	_, logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{})

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	require.Equal(t, "Invalid value at 'messages[0].content'.", attempts[0].attr(t, "upstream_err_body"))
}

func TestAttemptLogKeepsTheUpstream4xxMessageOfAStreamedStatus(t *testing.T) {
	choices, stubs := failingRoutes(t, &providers.UpstreamStatusError{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"tool schema rejected by the provider"}}`),
	})

	_, logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{})

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	require.Equal(t, "tool schema rejected by the provider", attempts[0].attr(t, "upstream_err_body"))
}

func TestAttemptLogRedactsSecretsInTheUpstreamMessage(t *testing.T) {
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"rejected key sk-live-abcdef1234567890 for user@example.com"}}`),
	})

	_, logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{})

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	text := fmt.Sprint(attempts[0].attr(t, "upstream_err_body"))
	require.NotContains(t, text, "sk-live-abcdef1234567890")
	require.NotContains(t, text, "user@example.com")
	require.Contains(t, text, "rejected key")
}

func TestAttemptLogTruncatesTheUpstreamMessage(t *testing.T) {
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"` + strings.Repeat("a", 5000) + `"}}`),
	})

	_, logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{})

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	text := fmt.Sprint(attempts[0].attr(t, "upstream_err_body"))
	require.NotEmpty(t, text)
	require.LessOrEqual(t, len(text), 200)
}

func TestErrorJournalKeepsTheUpstream4xxMessage(t *testing.T) {
	journal := &capturedJournal{}
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"Invalid value at 'messages[0].content'."}}`),
	})

	loggedTurnWithJournal(t, stubs, choices, journal)

	events := journal.all()
	require.NotEmpty(t, events)
	require.Contains(t, events[0].Message, "Invalid value at 'messages[0].content'.")
	require.Equal(t, http.StatusBadRequest, events[0].UpstreamStatus)
}

func TestErrorJournalRedactsSecretsInTheUpstreamMessage(t *testing.T) {
	journal := &capturedJournal{}
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"rejected key sk-live-abcdef1234567890 for user@example.com"}}`),
	})

	loggedTurnWithJournal(t, stubs, choices, journal)

	events := journal.all()
	require.NotEmpty(t, events)
	require.NotContains(t, events[0].Message, "sk-live-abcdef1234567890")
	require.NotContains(t, events[0].Message, "user@example.com")
}
