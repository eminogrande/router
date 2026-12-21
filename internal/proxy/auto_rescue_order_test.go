package proxy_test

import (
	"context"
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
)

// rankingProbe ranks choices by score but reports them in a different metadata
// order, so a rescue order taken from routing metadata differs from auto's.
type rankingProbe struct {
	choices []router.Decision
	scores  map[string]float32
	order   []string
}

func (r *rankingProbe) Route(_ context.Context, req router.Request) (router.Decision, error) {
	var selected router.Decision
	best := float32(-1)
	for _, d := range r.choices {
		if _, enabled := req.EnabledProviders[d.Provider]; !enabled {
			continue
		}
		if _, excluded := req.Candidates.HardFilterViolation(d.Model); excluded || req.Candidates.AutomaticallyExcludes(d.Model) {
			continue
		}
		if score := r.scores[d.Model]; score > best {
			selected, best = d, score
		}
	}
	if selected.Model == "" {
		return router.Decision{}, policy.ErrNoEligibleArm
	}
	md := &router.RoutingMetadata{CandidateProviders: map[string]string{}, CandidateScores: r.scores}
	for _, id := range r.order {
		for _, d := range r.choices {
			if d.Model == id {
				md.CandidateModels = append(md.CandidateModels, id)
				md.CandidateProviders[id] = d.Provider
			}
		}
	}
	selected.Metadata = md
	return selected, nil
}

type orderProbe struct {
	fakeProvider
	mu    *sync.Mutex
	tried *[]string
}

func (o *orderProbe) Proxy(ctx context.Context, d router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	o.mu.Lock()
	*o.tried = append(*o.tried, d.Model)
	o.mu.Unlock()
	return o.fakeProvider.Proxy(ctx, d, prep, w, r)
}

// TestAutoRescueOrderIsAutoRanking pins that the failover order is whatever
// auto ranks. Extra rescue ordering rules (a fixed sibling order from routing
// metadata, ranked-backup checks, saved-endpoint peers and a tier floor for
// pinned sessions) must not reorder it.
func TestAutoRescueOrderIsAutoRanking(t *testing.T) {
	pool := backupPool(t, 3).choices
	a, b, c := pool[0], pool[1], pool[2]

	const strategy router.Strategy = "test-auto"
	// Auto ranks a > b > c by score; metadata lists a > c > b.
	ranking := &rankingProbe{
		choices: []router.Decision{a, b, c},
		scores:  map[string]float32{a.Model: 1.0, b.Model: 0.9, c.Model: 0.1},
		order:   []string{a.Model, c.Model, b.Model},
	}

	var mu sync.Mutex
	var tried []string
	failed := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	for _, d := range pool {
		clients[d.Provider] = &orderProbe{fakeProvider: fakeProvider{proxyErr: failed}, mu: &mu, tried: &tried}
		keyed[d.Provider] = struct{}{}
	}

	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry: proxy.TelemetryDeps{
			Billing: billing.NewService(&capturingBillingRepo{}),
		},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: ranking})
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
	require.Error(t, err, "every route refused")

	mu.Lock()
	defer mu.Unlock()
	var routes []string
	for _, model := range tried {
		if len(routes) == 0 || routes[len(routes)-1] != model {
			routes = append(routes, model)
		}
	}
	require.Equal(t, []string{a.Model, b.Model, c.Model}, routes,
		"tried order must equal auto's ranking order, with no extra rules")
}
