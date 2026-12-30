package proxy_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

// Synthetic reproduction for #426 (test-only, delivered via go test -overlay).
//
// Scenario: an Auto turn on /v1/chat/completions carries an Auto reasoning
// intent ("reasoning_effort":"auto"). Auto ranks a model with no reasoning
// support (gemini-2.0-flash, Google-only binding) first, and a callable
// OpenAI-compatible sibling second. Building the primary attempt fails in
// translate.ApplyReasoningIntent with ErrReasoningIncompatible before any
// upstream call. chat_turn_dispatch.go returns that attemptBuildErr before
// ChatRescue exists, so the sibling is never tried and the caller gets 502.
// messages_turn_dispatch.go feeds the same error into MessagesRescue
// (AttemptBuildErr) and the walk reaches the sibling.
const incompatiblePrimary = "google/gemma-4-26b-a4b-it" // Gemini family, no reasoning levels in the catalog

func TestChatAutoReasoningBuildErrorSkipsRescue_UnlikeMessages(t *testing.T) {
	pool := backupPool(t, 3).choices
	alt := pool[1] // an OpenAI-compatible open-source model with a routable binding
	primary := router.Decision{Provider: providers.ProviderGoogle, Model: incompatiblePrimary}
	require.Empty(t, router.Lookup(incompatiblePrimary).Reasoning().Levels, "primary must have no reasoning support")

	const strategy router.Strategy = "test-auto-426"
	ranking := &rankingProbe{
		choices: []router.Decision{primary, alt},
		scores:  map[string]float32{primary.Model: 1.0, alt.Model: 0.9},
		order:   []string{primary.Model, alt.Model},
	}

	var (
		mu       sync.Mutex
		tried    []string
		upstream = &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(openAIChatSSE(alt.Model)))
		}}
		clients = map[string]providers.Client{
			primary.Provider: &orderProbe{fakeProvider: fakeProvider{}, mu: &mu, tried: &tried},
			alt.Provider:     &orderProbe{fakeProvider: *upstream, mu: &mu, tried: &tried},
		}
		keyed = map[string]struct{}{primary.Provider: {}, alt.Provider: {}}
	)

	// Sanity: the sibling can serve the turn when it is the only route.
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(&capturingBillingRepo{})},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: ranking})
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())

	turn := func(path, body string) (*httptest.ResponseRecorder, error) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
		serve := svc.ProxyOpenAIChatCompletion
		if path == "/v1/messages" {
			serve = svc.ProxyMessages
		}
		err := serve(ctx, []byte(body), rec, req)
		return rec, err
	}

	t.Run("messages baseline reaches the sibling", func(t *testing.T) {
		mu.Lock()
		tried = nil
		mu.Unlock()
		// Anthropic "adaptive" thinking is the Messages-side Auto reasoning intent.
		rec, err := turn("/v1/messages", `{"model":"auto","max_tokens":64,"stream":true,"thinking":{"type":"adaptive"},`+
			`"messages":[{"role":"user","content":"hi"}]}`)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"text":"hi"`)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{alt.Model}, tried, "sibling must be the only upstream call")
	})

	t.Run("chat completions must reach the sibling too", func(t *testing.T) {
		mu.Lock()
		tried = nil
		mu.Unlock()
		rec, err := turn("/v1/chat/completions", `{"model":"auto","max_tokens":64,"stream":true,"reasoning_effort":"auto",`+
			`"messages":[{"role":"user","content":"hi"}]}`)
		if err != nil {
			t.Fatalf("BUG #426 reproduced: chat path returned before ChatRescue: err=%v (incompatible=%v) status=%d body=%s",
				err, errors.Is(err, translate.ErrReasoningIncompatible), rec.Code, rec.Body.String())
		}
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"content":"hi"`)
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{alt.Model}, tried, "sibling must be the only upstream call")
	})
}
