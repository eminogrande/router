package proxy_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/custom"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

// A newly configured model must be reachable without a pool edit or retraining
// (#120). With every built-in provider unavailable, one installed open text
// endpoint is the only working model: an explicit request and Auto must both
// serve it, two distinct IDs on that endpoint stay distinct, and a vision
// request still excludes it in normal selection.
const (
	soleEndpointModelA   = "vendor/sole-text"
	soleEndpointModelB   = "vendor/sole-text:pro"
	soleEndpointWireA    = "wire-sole-text"
	soleEndpointWireB    = "wire-sole-text-pro"
	soleEndpointStrategy = router.Strategy("test-sole-endpoint")
	soleEndpointKey      = "synthetic-sole-endpoint-key"
	soleEndpointTextBody = `{"model":%q,"stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`
	soleEndpointVision   = `"messages":[{"role":"user","content":[{"type":"text","text":"What is this?"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]`
)

// soleEndpointDecider records what Go offered the scorer and picks the first
// candidate, so the test can assert the offered candidate set itself.
type soleEndpointDecider struct{ offered [][]string }

func (d *soleEndpointDecider) Decide(_ context.Context, q policy.Query) (policy.Result, error) {
	ids := make([]string, 0, len(q.Candidates))
	for _, candidate := range q.Candidates {
		ids = append(ids, candidate.CatalogID)
	}
	d.offered = append(d.offered, ids)
	if len(q.Candidates) == 0 {
		return policy.Result{}, policy.ErrNoRoutableModels
	}
	first := q.Candidates[0]
	return policy.Result{SchemaVersion: policy.SchemaVersionV1, Model: first.RosterID, Provider: first.Provider}, nil
}

// soleEndpointUpstream is the fake open text endpoint behind the installed
// connection: it records every upstream request and answers an OpenAI stream.
type soleEndpointUpstream struct {
	mu      sync.Mutex
	bodies  [][]byte
	keys    []string
	baseURL string
}

func (u *soleEndpointUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	_ = r.Body.Close()
	u.mu.Lock()
	u.bodies = append(u.bodies, body)
	u.keys = append(u.keys, r.Header.Get("Authorization"))
	u.mu.Unlock()

	upstream := httptest.NewRecorder()
	upstream.Header().Set("Content-Type", "text/event-stream")
	writeOpenAISuccess(upstream, gjson.GetBytes(body, "model").String())
	return upstream.Result(), nil
}

func (u *soleEndpointUpstream) calls() ([][]byte, []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([][]byte(nil), u.bodies...), append([]string(nil), u.keys...)
}

type soleEndpointHarness struct {
	service  *proxy.Service
	decider  *soleEndpointDecider
	upstream *soleEndpointUpstream
	provider string
	ctx      context.Context
}

func newSoleEndpointHarness(t *testing.T) *soleEndpointHarness {
	t.Helper()
	installationID := uuid.NewString()
	provider, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	baseURL := "https://sole-endpoint.invalid/v1"
	keys := []*auth.ExternalAPIKey{{
		ID: "sole-endpoint", Provider: provider, InstallationID: installationID,
		Plaintext: []byte(soleEndpointKey), BaseURL: baseURL,
		ModelAliases: map[string]string{soleEndpointModelA: soleEndpointWireA, soleEndpointModelB: soleEndpointWireB},
	}}

	upstream := &soleEndpointUpstream{baseURL: baseURL}
	adapter := custom.New("openai", openaicompat.NewCustomClient(&http.Client{Transport: upstream}))
	clients := dispatch.NewClients(map[string]providers.Client{providers.CustomOpenAIAdapter: adapter})
	service := proxy.WithStrategyPorts(proxy.NewService(nil, clients, nil, nil, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())

	// Every built-in model is deployed, but no built-in provider is available:
	// the installed endpoint is the only route that can serve a turn.
	decider := &soleEndpointDecider{}
	resolver := policy.NewResolver(
		map[string]struct{}{"minimax/minimax-m4": {}, "deepseek/deepseek-v4-pro": {}},
		map[string]struct{}{provider: {}},
		func(m catalog.Model) string { return m.ID },
		policy.ProviderPolicy{},
	)
	scorer := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: soleEndpointStrategy}, decider, resolver)
	service.WithPolicyStrategy(policy.StrategySpec{Strategy: soleEndpointStrategy, Router: scorer})
	proxy.WithDeps(service, proxy.Deps{
		BYOKOnly:                 true,
		DeploymentKeyedProviders: map[string]struct{}{},
		Dispatch:                 &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}},
	})
	service.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })

	ctx := credentials.WithExternalKeys(router.WithStrategy(authedCtx(installationID), soleEndpointStrategy), keys, nil)
	return &soleEndpointHarness{service: service, decider: decider, upstream: upstream, provider: provider, ctx: ctx}
}

func (h *soleEndpointHarness) serve(t *testing.T, body string, passthrough bool) (*httptest.ResponseRecorder, error) {
	t.Helper()
	ctx := h.ctx
	if passthrough {
		ctx = auth.WithRoutingPolicy(ctx, auth.RoutingPolicy{Mode: auth.RoutingPolicyPassthrough})
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	return recorder, h.service.ProxyOpenAIChatCompletion(ctx, []byte(body), recorder, request)
}

func (h *soleEndpointHarness) requireServed(t *testing.T, recorder *httptest.ResponseRecorder, model, wire string) {
	t.Helper()
	require.Equal(t, h.provider, recorder.Header().Get(requestcontext.HeaderRouterProvider))
	require.Equal(t, model, recorder.Header().Get(requestcontext.HeaderRouterModel))
	bodies, keys := h.upstream.calls()
	require.Len(t, bodies, 1, "exactly one upstream attempt")
	require.Equal(t, wire, gjson.GetBytes(bodies[0], "model").String(), "the endpoint receives its declared wire name")
	require.Equal(t, []string{"Bearer " + soleEndpointKey}, keys, "the endpoint is paid by its own installed key")
}

func TestSoleCustomEndpointServesExplicitAndAuto(t *testing.T) {
	t.Run("explicit request serves the installed model", func(t *testing.T) {
		h := newSoleEndpointHarness(t)
		recorder, err := h.serve(t, fmt.Sprintf(soleEndpointTextBody, soleEndpointModelA), true)
		require.NoError(t, err)
		h.requireServed(t, recorder, soleEndpointModelA, soleEndpointWireA)
	})

	t.Run("auto serves the installed model without a pool edit", func(t *testing.T) {
		h := newSoleEndpointHarness(t)
		pool, err := os.ReadFile(filepath.Join("..", "..", "config", "nuri-models.yaml"))
		require.NoError(t, err)
		require.NotContains(t, string(pool), soleEndpointModelA,
			"the model must be reachable without a second manual pool edit")

		recorder, err := h.serve(t, `{"model":"auto","stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`, false)
		require.NoError(t, err)
		served := recorder.Header().Get(requestcontext.HeaderRouterModel)
		require.Contains(t, []string{soleEndpointModelA, soleEndpointModelB}, served)
		h.requireServed(t, recorder, served, map[string]string{soleEndpointModelA: soleEndpointWireA, soleEndpointModelB: soleEndpointWireB}[served])
		require.Len(t, h.decider.offered, 1)
		require.ElementsMatch(t, []string{soleEndpointModelA, soleEndpointModelB}, h.decider.offered[0],
			"Go offers only the installed connections, keeping their distinct IDs")
	})

	t.Run("a distinct id keeps its own identity", func(t *testing.T) {
		h := newSoleEndpointHarness(t)
		recorder, err := h.serve(t, fmt.Sprintf(soleEndpointTextBody, soleEndpointModelB), true)
		require.NoError(t, err)
		h.requireServed(t, recorder, soleEndpointModelB, soleEndpointWireB)
	})

	t.Run("auto excludes the text endpoint on a vision turn", func(t *testing.T) {
		h := newSoleEndpointHarness(t)
		recorder, err := h.serve(t, `{"model":"auto","stream":true,`+soleEndpointVision+`}`, false)
		require.Error(t, err, "a text-only endpoint must not be selected for a vision turn")
		bodies, _ := h.upstream.calls()
		require.Empty(t, bodies, "normal selection must not dispatch to the text endpoint")
		require.Empty(t, recorder.Header().Get(requestcontext.HeaderRouterModel))
	})

	t.Run("an explicit vision request is excluded too", func(t *testing.T) {
		h := newSoleEndpointHarness(t)
		_, err := h.serve(t, `{"model":"`+soleEndpointModelA+`","stream":true,`+soleEndpointVision+`}`, true)
		require.Error(t, err)
		bodies, _ := h.upstream.calls()
		require.Empty(t, bodies)
	})
}
