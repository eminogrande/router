package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

// An authoritative policy owns the model for the turn, so the router may not
// add a route. It may still hold the caller open and repeat the walk it already
// had while the upstream is only temporarily unavailable.
type authoritativeHoldHarness struct {
	svc  *proxy.Service
	repo *capturingBillingRepo
	ctx  context.Context
}

func newAuthoritativeHoldHarness(t *testing.T, r router.Router, clients map[string]providers.Client, keyed map[string]struct{}, formats ingress.Formats) *authoritativeHoldHarness {
	t.Helper()
	const strategy router.Strategy = "test-authoritative-hold"
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(
		proxy.WithStrategyPorts(
			proxy.NewService(r, dispatch.NewClients(clients), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil),
			hmm.ServingPorts(),
		),
		proxy.Deps{
			DeploymentKeyedProviders: keyed,
			Ingress:                  &formats,
			Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
		},
	).WithPolicyStrategy(policy.StrategySpec{
		Strategy: strategy,
		Router:   r,
		Capabilities: policy.Capabilities{
			SchemaVersion:                 policy.SchemaVersionV1,
			AuthoritativePerTurnSelection: true,
		},
	})
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	return &authoritativeHoldHarness{svc: svc, repo: repo, ctx: ctx}
}

func authoritativeHoldFormats() ingress.Formats {
	formats := ingress.New(500 * time.Millisecond)
	formats.PrimeDelay = 200 * time.Millisecond
	return formats
}

// callAuthoritativeSurface sends a main-loop turn: tools, more than three
// messages and max_tokens above the classifier threshold keep turntype.Detect
// from classifying the turn as a utility call, which is the only turn type an
// authoritative policy leaves unheld.
func callAuthoritativeSurface(ctx context.Context, svc *proxy.Service, surface string) (*httptest.ResponseRecorder, error) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/"+surface, nil)
	var body []byte
	switch surface {
	case "chat":
		body = []byte(`{"model":"auto","stream":true,"max_tokens":1024,"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object","properties":{}}}}],` +
			`"messages":[{"role":"user","content":"Explain a tree."},{"role":"assistant","content":"A tree."},{"role":"user","content":"Explain a leaf."},{"role":"user","content":"Explain a root."}]}`)
		return rec, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
	case "messages":
		body = []byte(`{"model":"auto","stream":true,"max_tokens":1024,"tools":[{"name":"read","input_schema":{"type":"object","properties":{}}}],` +
			`"messages":[{"role":"user","content":"Explain a tree."},{"role":"assistant","content":"A tree."},{"role":"user","content":"Explain a leaf."},{"role":"user","content":"Explain a root."}]}`)
		return rec, svc.ProxyMessages(ctx, body, rec, req)
	case "responses":
		body = []byte(`{"model":"auto","stream":true,"max_output_tokens":1024,"tools":[{"type":"function","name":"read","parameters":{"type":"object","properties":{}}}],` +
			`"input":[{"role":"user","content":"Explain a tree."},{"role":"assistant","content":"A tree."},{"role":"user","content":"Explain a leaf."},{"role":"user","content":"Explain a root."}]}`)
		return rec, svc.ProxyOpenAIResponses(ctx, body, rec, req)
	default:
		panic("unknown surface: " + surface)
	}
}

// The production main-loop turn is authoritative, so it must wait out a
// transient outage and serve the caller instead of cutting the connection.
func TestProxyAuthoritativeAutoTurnHoldsThroughTransientOutage(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}

	for _, tc := range []struct {
		surface   string
		pingFrame string
		answerKey string
	}{
		{surface: "chat", pingFrame: ": keepalive", answerKey: `"content":"hi"`},
		{surface: "messages", pingFrame: "event: ping", answerKey: "event: message_start"},
		{surface: "responses", pingFrame: ": keepalive", answerKey: `"delta":"hi"`},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			a := &scriptedAutoProvider{
				steps: []func(http.ResponseWriter) error{
					failStep(err503), failStep(err503), failStep(err503),
				},
				last: succeedChatSSE(pool[0].Model),
			}
			b := &scriptedAutoProvider{last: failStep(err503)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAuthoritativeHoldHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, authoritativeHoldFormats())

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAuthoritativeSurface(h.ctx, h.svc, tc.surface)
				require.NoError(t, err)
				assertAutoSurfaceServed(t, tc.surface, true, rec, pool[0].Model)
				assert.GreaterOrEqual(t, time.Since(start), time.Second, "the authoritative turn must wait out the transient outage")
				got := rec.Body.String()
				assert.Contains(t, got, tc.pingFrame, "the held stream must keep the caller connected")
				assert.Less(t, strings.Index(got, tc.pingFrame), strings.Index(got, tc.answerKey),
					"keepalives emitted during the retry wait must precede answer bytes")
				require.Len(t, h.repo.recordedDebits(), 1)
			})
		})
	}
}

// An authoritative hold must end with the protocol's own terminal error when
// the routes stay unavailable for the whole budget: no silent EOF, no raw JSON
// appended after the stream started, and nothing debited.
func TestProxyAuthoritativeAutoTurnExhaustsCleanlyAfterPrimedKeepalives(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	outageErr := &providers.UpstreamErrorResponse{
		Status: http.StatusServiceUnavailable,
		Body:   []byte(`{"error":{"message":"private-upstream-503"}}`),
	}

	for _, tc := range []struct {
		surface   string
		pingFrame string
	}{
		{surface: "chat", pingFrame: ": keepalive"},
		{surface: "messages", pingFrame: "event: ping"},
		{surface: "responses", pingFrame: ": keepalive"},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			a := &scriptedAutoProvider{last: failStep(outageErr)}
			b := &scriptedAutoProvider{last: failStep(outageErr)}
			clients := map[string]providers.Client{pool[0].Provider: a, pool[1].Provider: b}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			h := newAuthoritativeHoldHarness(t, fixedRosterScorer{choices: pool}, clients, keyed, authoritativeHoldFormats())

			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rec, err := callAuthoritativeSurface(h.ctx, h.svc, tc.surface)
				require.Error(t, err)
				assert.GreaterOrEqual(t, time.Since(start), dispatch.AutoRetryBudget(), "a keepalive-held authoritative stream gets the configured budget")
				assert.Less(t, time.Since(start), dispatch.AutoRetryBudget()+30*time.Second)
				got := rec.Body.String()
				assert.Equal(t, http.StatusOK, rec.Code, "the stream was primed, so the turn cannot answer with an HTTP error status")
				assert.Contains(t, got, tc.pingFrame)
				assert.Contains(t, got, "All models are busy right now")
				assert.NotContains(t, got, "private-upstream-503")
				assert.Empty(t, h.repo.recordedDebits())
			})
		})
	}
}

// The hold may only repeat the walk the authoritative decision already had, so
// a retry round may never reach a route outside that decision. The fixture
// keys a second provider that serves other catalog models, so an armed auto
// recovery would reach it.
func TestProxyAuthoritativeAutoTurnHoldNeverAddsARoute(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]
	sole := pool[:1]
	err503 := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}

	a := &scriptedAutoProvider{
		steps: []func(http.ResponseWriter) error{
			failStep(err503), failStep(err503), failStep(err503),
		},
		last: succeedChatSSE(sole[0].Model),
	}
	b := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
	clients := map[string]providers.Client{sole[0].Provider: a, pool[1].Provider: b}
	keyed := map[string]struct{}{sole[0].Provider: {}, pool[1].Provider: {}}
	h := newAuthoritativeHoldHarness(t, fixedRosterScorer{choices: sole}, clients, keyed, authoritativeHoldFormats())

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rec, err := callAuthoritativeSurface(h.ctx, h.svc, "chat")
		require.NoError(t, err)
		assertAutoSurfaceServed(t, "chat", true, rec, sole[0].Model)
		assert.GreaterOrEqual(t, time.Since(start), time.Second, "the turn must have retried after a wait")

		for _, body := range a.bodies {
			assert.Equal(t, sole[0].Model, gjson.GetBytes(body, "model").String(),
				"every attempted route must come from the authoritative decision")
		}
		assert.Zero(t, b.callCount(), "the hold must not dispatch a route outside the authoritative decision")
	})
}
