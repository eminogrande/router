package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

type backupScorer struct {
	choices   []router.Decision
	calls     int
	repickErr error
}

func newBackupScorer(t *testing.T) *backupScorer {
	t.Helper()
	return backupPool(t, 3)
}

func backupPool(t *testing.T, size int) *backupScorer {
	t.Helper()
	s := &backupScorer{}
	for _, model := range catalog.Models {
		bindings := catalog.RoutableBindings(model)
		if model.Source != catalog.SourceOpenSource || model.Tier == catalog.TierUnknown || len(bindings) == 0 {
			continue
		}
		p := bindings[0].Provider
		if providers.IsGateway(p) || !providers.IsOpenAICompat(p) {
			continue
		}
		if slices.ContainsFunc(s.choices, func(other router.Decision) bool {
			_, sharesModel := catalog.BindingFor(other.Model, p)
			_, sharesProvider := catalog.BindingFor(model.ID, other.Provider)
			return sharesModel || sharesProvider
		}) {
			continue
		}
		s.choices = append(s.choices, router.Decision{Provider: p, Model: model.ID, Reason: "auto"})
		if len(s.choices) == size {
			break
		}
	}
	require.GreaterOrEqual(t, len(s.choices), 3, "need three independent chat bindings for Auto")
	return s
}

func (s *backupScorer) Route(_ context.Context, req router.Request) (router.Decision, error) {
	s.calls++
	a, b, c := s.choices[0], s.choices[1], s.choices[2]
	if _, enabled := req.EnabledProviders[a.Provider]; !enabled {
		return b, s.repickErr
	}
	a.Metadata = &router.RoutingMetadata{
		CandidateModels:    []string{a.Model, c.Model, b.Model},
		CandidateProviders: map[string]string{a.Model: a.Provider, b.Model: b.Provider, c.Model: c.Provider},
		CandidateScores:    map[string]float32{b.Model: 0.9, c.Model: 0.1},
	}
	for _, d := range s.choices[3:] {
		a.Metadata.CandidateModels = append(a.Metadata.CandidateModels, d.Model)
		a.Metadata.CandidateProviders[d.Model] = d.Provider
	}
	return a, nil
}

func (s *backupScorer) turn(stubs [3]*fakeProvider) (*httptest.ResponseRecorder, []billing.DebitParams, error) {
	return s.turns(stubs[:])()
}

func (s *backupScorer) turns(stubs []*fakeProvider) func() (*httptest.ResponseRecorder, []billing.DebitParams, error) {
	const strategy router.Strategy = "test-auto"
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	for i, d := range s.choices {
		clients[d.Provider] = stubs[i]
		keyed[d.Provider] = struct{}{}
	}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: s})
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	return func() (*httptest.ResponseRecorder, []billing.DebitParams, error) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"Explain a tree."}]}`)
		err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
		return rec, repo.recordedDebits(), err
	}
}

func TestAutoRecoversCreditOnNextTurn(t *testing.T) {
	scorer := backupPool(t, 5)
	n := len(scorer.choices)
	t.Logf("rotating credit across %d independent bindings", n)
	stubs := make([]*fakeProvider, n)
	for i := range stubs {
		stubs[i] = &fakeProvider{}
	}
	turn := scorer.turns(stubs)
	for step := range n + 2 {
		winner := (step + n - 1) % n
		for i, d := range scorer.choices {
			if i == winner {
				stubs[i].proxyErr = nil
				stubs[i].proxyResponse = func(w http.ResponseWriter) { writeOpenAISuccess(w, d.Model) }
			} else {
				stubs[i].proxyResponse = nil
				stubs[i].proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired}
			}
		}
		rec, debits, err := turn()
		require.NoError(t, err, "turn %d", step)
		require.Equal(t, scorer.choices[winner].Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
		require.Equal(t, 1, strings.Count(rec.Body.String(), `"content":"hi"`))
		require.NotContains(t, rec.Body.String(), "error")
		require.Len(t, debits, step+1)
		require.Equal(t, scorer.choices[winner].Model, debits[step].RouterModel)
	}
}

func TestAutoOneSurvivor(t *testing.T) {
	status := func(code int) *fakeProvider {
		return &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: code, Body: []byte(`{"error":"rejected"}`)}}
	}
	turns, failed := 0, 0
	for _, tc := range []struct {
		name    string
		outages func() [3]*fakeProvider
	}{
		{"status", func() [3]*fakeProvider { return [3]*fakeProvider{status(402), status(429), status(503)} }},
		{"overload", func() [3]*fakeProvider { return [3]*fakeProvider{status(503), status(402), status(429)} }},
		{"transport", func() [3]*fakeProvider {
			return [3]*fakeProvider{scriptedStream(nil), status(503), {proxyErr: syscall.ECONNRESET}}
		}},
	} {
		for i, state := range []string{"all-down", "A", "B", "C"} {
			ok := t.Run(tc.name+"/"+state, func(t *testing.T) {
				if i != 0 {
					turns++
				}
				checkAutoSurvivor(t, tc.outages(), i-1)
			})
			if i != 0 && !ok {
				failed++
			}
		}
	}
	if turns > 0 {
		t.Logf("%d failures in %d single-survivor turns (%.1f per 1,000)", failed, turns, 1000*float64(failed)/float64(turns))
	}
}

func checkAutoSurvivor(t *testing.T, stubs [3]*fakeProvider, survivor int) {
	t.Helper()
	scorer := newBackupScorer(t)
	if survivor >= 0 {
		stubs[survivor] = &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
			writeOpenAISuccess(w, scorer.choices[survivor].Model)
		}}
	}
	rec, debits, err := scorer.turn(stubs)
	for _, stub := range stubs {
		require.LessOrEqual(t, len(stub.proxyBodies), 1+dispatch.MaxSameBindingRetries)
	}
	require.NotContains(t, rec.Body.String(), "rejected")
	if survivor < 0 {
		require.Error(t, err)
		require.Empty(t, debits)
		for _, stub := range stubs {
			require.NotEmpty(t, stub.proxyBodies)
		}
		return
	}
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, stubs[survivor].proxyBodies, 1)
	require.Equal(t, scorer.choices[survivor].Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
	require.Equal(t, 1, strings.Count(rec.Body.String(), `"content":"hi"`))
	require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
	require.NotContains(t, rec.Body.String(), "error")
	require.Len(t, debits, 1)
	require.Equal(t, scorer.choices[survivor].Model, debits[0].RouterModel)
}
