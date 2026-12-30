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
	"weave-os/router/internal/telemetry/capture"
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

func loggedTurnWithJournal(t *testing.T, stubs []*fakeProvider, choices []router.Decision, journal errorjournal.Writer, mode capture.Mode) *bytes.Buffer {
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
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(&capturingBillingRepo{}), ContentCapture: mode},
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
	return logs
}

const echoedUpstreamBody = `{"error":{"message":" Invalid value at 'messages[0].content': \"my private customer prompt\" for key sk-live-abcdef1234567890 (user@example.com)","type":"invalid_request_error","code":"context_length_exceeded"}}`

func echoedUpstreamRejection() *providers.UpstreamErrorResponse {
	return &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(echoedUpstreamBody),
	}
}

func TestAttemptLogKeepsTheUpstream4xxMessageWhenCaptureIsOn(t *testing.T) {
	choices, stubs := failingRoutes(t, echoedUpstreamRejection())

	logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{}, capture.Full)

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	require.Equal(t, "invalid_request_error", attempts[0].attr(t, "upstream_err_type"))
	text := fmt.Sprint(attempts[0].attr(t, "upstream_err_body"))
	require.Contains(t, text, "messages[0].content")
	require.NotContains(t, text, "sk-live-abcdef1234567890")
	require.NotContains(t, text, "user@example.com")
}

func TestAttemptLogKeepsTheUpstream4xxMessageOfAStreamedStatusWhenCaptureIsOn(t *testing.T) {
	choices, stubs := failingRoutes(t, &providers.UpstreamStatusError{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"tool schema rejected by the provider"}}`),
	})

	logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{}, capture.Hashed)

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	require.Equal(t, "tool schema rejected by the provider", attempts[0].attr(t, "upstream_err_body"))
}

func TestAttemptLogTruncatesTheUpstreamMessageWhenCaptureIsOn(t *testing.T) {
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"` + strings.Repeat("a", 5000) + `"}}`),
	})

	logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{}, capture.Full)

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	text := fmt.Sprint(attempts[0].attr(t, "upstream_err_body"))
	require.NotEmpty(t, text)
	require.LessOrEqual(t, len(text), 200)
}

func TestCaptureOffKeepsEchoedRequestTextAndCredentialsOutOfAttemptAndCompletionLogs(t *testing.T) {
	choices, stubs := failingRoutes(t, echoedUpstreamRejection())

	logs := loggedTurnWithJournal(t, stubs, choices, &capturedJournal{}, capture.Off)

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	for _, attempt := range attempts {
		require.Equal(t, "400", fmt.Sprint(attempt.attr(t, "upstream_status")))
		require.Empty(t, attempt.attr(t, "upstream_err_body"))
		require.Equal(t, "invalid_request_error", attempt.attr(t, "upstream_err_type"))
		_, hasCode := attempt.Attrs["upstream_err_code"]
		require.False(t, hasCode)
	}
	completions := turnLogRecords(t, logs, "ProxyOpenAIChatCompletion complete")
	require.NotEmpty(t, completions)
	for _, completion := range completions {
		require.Equal(t, "400", fmt.Sprint(completion.attr(t, "upstream_status")))
		require.Empty(t, completion.attr(t, "upstream_err_body"))
		require.Equal(t, "invalid_request_error", completion.attr(t, "upstream_err_type"))
	}
	require.NotContains(t, logs.String(), "private customer prompt")
	require.NotContains(t, logs.String(), "sk-live-abcdef1234567890")
	require.NotContains(t, logs.String(), "user@example.com")
	require.NotContains(t, logs.String(), "context_length_exceeded")
}

func TestCaptureOffKeepsEchoedRequestTextAndCredentialsOutOfTheErrorJournal(t *testing.T) {
	journal := &capturedJournal{}
	choices, stubs := failingRoutes(t, echoedUpstreamRejection())

	loggedTurnWithJournal(t, stubs, choices, journal, capture.Off)

	events := journal.all()
	require.NotEmpty(t, events)
	require.Equal(t, http.StatusBadRequest, events[0].UpstreamStatus)
	require.Equal(t, "upstream returned status 400 (buffered) type=invalid_request_error", events[0].Message)
	require.NotContains(t, events[0].Message, "private customer prompt")
	require.NotContains(t, events[0].Message, "sk-live-abcdef1234567890")
	require.NotContains(t, events[0].Message, "user@example.com")
	require.NotContains(t, events[0].Message, "context_length_exceeded")
}

func TestErrorJournalKeepsFreeTextOutOfTheMessageEvenWhenCaptureIsOn(t *testing.T) {
	journal := &capturedJournal{}
	choices, stubs := failingRoutes(t, echoedUpstreamRejection())

	loggedTurnWithJournal(t, stubs, choices, journal, capture.Full)

	events := journal.all()
	require.NotEmpty(t, events)
	require.NotContains(t, events[0].Message, "private customer prompt")
	require.NotContains(t, events[0].Message, "sk-live-abcdef1234567890")
	require.Contains(t, events[0].Message, "type=invalid_request_error")
}

func TestArbitraryUpstreamCodeAndTypeStayOutOfLogsAndJournalWithCaptureOff(t *testing.T) {
	opaque := "customer_identifier_a1b2c3d4"
	journal := &capturedJournal{}
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"rejected","type":"` + opaque + `","code":"` + opaque + `"}}`),
	})

	logs := loggedTurnWithJournal(t, stubs, choices, journal, capture.Off)

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	require.Equal(t, "400", fmt.Sprint(attempts[0].attr(t, "upstream_status")))
	require.Empty(t, attempts[0].attr(t, "upstream_err_type"))
	require.Empty(t, attempts[0].attr(t, "upstream_err_body"))
	require.NotContains(t, logs.String(), opaque)
	require.NotContains(t, logs.String(), "rejected")

	events := journal.all()
	require.NotEmpty(t, events)
	require.Equal(t, http.StatusBadRequest, events[0].UpstreamStatus)
	require.Equal(t, "upstream returned status 400 (buffered)", events[0].Message)
	require.NotContains(t, events[0].Message, opaque)
}

func TestArbitraryUpstreamCodeAndTypeStayOutOfLogsAndJournalWithCaptureOn(t *testing.T) {
	opaque := "customer_identifier_a1b2c3d4"
	journal := &capturedJournal{}
	choices, stubs := failingRoutes(t, &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"rejected","type":"` + opaque + `","code":"` + opaque + `"}}`),
	})

	logs := loggedTurnWithJournal(t, stubs, choices, journal, capture.Full)

	attempts := turnLogRecords(t, logs, "Upstream attempt ")
	require.NotEmpty(t, attempts)
	require.Empty(t, attempts[0].attr(t, "upstream_err_type"))
	require.Equal(t, "rejected", attempts[0].attr(t, "upstream_err_body"))
	require.NotContains(t, logs.String(), opaque)

	events := journal.all()
	require.NotEmpty(t, events)
	require.Equal(t, "upstream returned status 400 (buffered)", events[0].Message)
	require.NotContains(t, events[0].Message, opaque)
}
