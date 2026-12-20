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
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

type mixedRanking struct {
	shortRanking
	limit int
}

func (m mixedRanking) Route(ctx context.Context, req router.Request) (router.Decision, error) {
	if _, enabled := req.EnabledProviders[m.choices[0].Provider]; enabled {
		m.choices = m.choices[:m.limit]
	}
	return m.shortRanking.Route(ctx, req)
}

func TestAutoMixedRescue(t *testing.T) {
	for _, mode := range []string{"buffered", "permission", "plain chat", "plain messages", "ping first", "ping before last", "excluded", "no siblings", "same model", "same model missing", "chat", "BYOK only"} {
		t.Run(mode, func(t *testing.T) {
			checkMixedRescue(t, mode)
		})
	}
}

func checkMixedRescue(t *testing.T, mode string) {
	t.Helper()
	id := uuid.NewString()
	keys, endpoint := testEndpointKeys(t, id, "single")
	pool := backupPool(t, 4).choices
	primary := router.Decision{Model: "b-new", Provider: endpoint}
	if strings.HasPrefix(mode, "same model") {
		primary.Model = pool[2].Model
		keys[0].ModelAliases = map[string]string{primary.Model: "wire-b"}
	}
	ranking := mixedRankingFor(mode, primary, pool)
	limited := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: 429}}
	if mode == "same model missing" {
		limited.proxyErr = &providers.UpstreamErrorResponse{Status: 404, Body: []byte(`{"error":{"code":"model_not_found"}}`)}
	}
	empty := &providers.UpstreamErrorResponse{Status: 402, Body: []byte(`{"error":{"type":"api_error","message":"Service temporarily unavailable."}}`)}
	first, second := &fakeProvider{proxyErr: empty}, &fakeProvider{proxyErr: empty}
	winner := scriptedStream([]string{openAIChatSSE(pool[2].Model)})
	delayMixedAttempt(mode, limited, second)
	const strategy router.Strategy = "test-auto"
	repo := &capturingBillingRepo{}
	clients := map[string]providers.Client{providers.CustomOpenAIAdapter: limited, pool[0].Provider: first, pool[1].Provider: second, pool[2].Provider: winner}
	keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}, pool[2].Provider: {}}
	rejected := &fakeProvider{}
	if hasMixedDenial(mode) {
		rejected.proxyErr = mixedDenial(mode)
		clients[pool[3].Provider] = rejected
		keyed[pool[3].Provider] = struct{}{}
	}
	sink := &purposeSink{}
	executor, buildErr := dispatch.NewExecutor(dispatch.NewClients(clients), dispatch.WithAttemptSink(sink))
	require.NoError(t, buildErr)
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		BYOKOnly:                 mode == "BYOK only",
		DeploymentKeyedProviders: keyed,
		Dispatch:                 &dispatch.Config{Executor: executor, Rescue: dispatch.RescueConfig{SiblingFailover: true}},
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: ranking}).WithRetrySleep(noRetrySleep)
	if strings.HasPrefix(mode, "ping") {
		svc.WithIngress(primedFormats())
	}
	if mode == "excluded" {
		svc.WithExcludedProvidersOverride([]string{pool[2].Provider})
	}
	ctx := router.WithStrategy(authedCtx(id), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	ctx = credentials.WithExternalKeys(ctx, keys, nil)
	path, serve := "/v1/messages", svc.ProxyMessages
	if mode == "chat" || mode == "plain chat" {
		path, serve = "/v1/chat/completions", svc.ProxyOpenAIChatCompletion
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	rec := httptest.NewRecorder()
	var err error
	synctest.Test(t, func(t *testing.T) {
		err = serve(ctx, []byte(`{"model":"auto","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"Name a tree."}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`), rec, req)
	})
	require.NotEmpty(t, limited.proxyBodies)
	require.NotNil(t, limited.proxyCreds[0])
	require.Equal(t, keys[0].ID, limited.proxyCreds[0].ExternalKeyID)
	if mode == "BYOK only" {
		require.Error(t, err)
		require.Empty(t, repo.recordedDebits())
		require.Empty(t, first.proxyBodies)
		require.Empty(t, second.proxyBodies)
		require.Empty(t, winner.proxyBodies)
		return
	}
	if !strings.HasPrefix(mode, "same model") {
		require.Len(t, first.proxyBodies, 1)
		require.Len(t, second.proxyBodies, 1)
	}
	if mode == "excluded" {
		require.Error(t, err)
		require.Empty(t, repo.recordedDebits())
		require.Empty(t, winner.proxyBodies)
		return
	}
	require.NoError(t, err)
	require.Len(t, winner.proxyBodies, 1)
	require.Nil(t, winner.proxyCreds[0])
	require.Contains(t, string(winner.proxyBodies[0]), "Name a tree.")
	require.Len(t, repo.recordedDebits(), 1)
	require.Equal(t, pool[2].Model, repo.recordedDebits()[0].RouterModel)
	checkMixedAnswer(t, mode, rec.Body.String(), string(winner.proxyBodies[0]))
	if hasMixedDenial(mode) {
		require.Len(t, limited.proxyBodies, 3)
		require.Len(t, rejected.proxyBodies, 1)
		require.Len(t, sink.events, 7)
	}
	require.Len(t, sink.events, len(limited.proxyBodies)+len(first.proxyBodies)+len(second.proxyBodies)+len(rejected.proxyBodies)+1)
	for index, event := range sink.events {
		require.Equal(t, index, event.AttemptIndex, "attempts must have distinct database keys across model switches")
	}
	require.Equal(t, pool[2].Provider, sink.events[len(sink.events)-1].Target.Provider)
}

func checkMixedAnswer(t *testing.T, mode, stream, body string) {
	t.Helper()
	require.NotContains(t, stream, "Service temporarily unavailable.")
	if mode == "chat" || mode == "plain chat" {
		require.Equal(t, 1, strings.Count(stream, "data: [DONE]"))
		return
	}
	if strings.HasPrefix(mode, "ping") {
		require.Contains(t, stream, "event: ping")
	}
	require.Contains(t, body, "lookup")
	require.NotContains(t, stream, "event: error")
	require.Equal(t, 1, strings.Count(stream, "event: message_start"))
	require.Equal(t, 1, strings.Count(stream, "event: message_stop"))
}

func mixedRankingFor(mode string, primary router.Decision, pool []router.Decision) mixedRanking {
	ranking := mixedRanking{shortRanking{choices: append([]router.Decision{primary}, pool...), allRanked: true}, 3}
	if strings.HasPrefix(mode, "same model") {
		ranking.choices = ranking.choices[:1]
		ranking.limit = 1
	}
	if mode == "no siblings" {
		ranking.limit = 1
	}
	if hasMixedDenial(mode) {
		ranking.choices[3], ranking.choices[4] = ranking.choices[4], ranking.choices[3]
	}
	return ranking
}

func delayMixedAttempt(mode string, limited, second *fakeProvider) {
	pause := func(http.ResponseWriter) { time.Sleep(60 * time.Millisecond) }
	if mode == "ping first" {
		limited.proxyResponse = pause
	}
	if mode == "ping before last" {
		second.proxyResponse = pause
	}
}

func hasMixedDenial(mode string) bool {
	return mode == "permission" || strings.HasPrefix(mode, "plain ")
}

func mixedDenial(mode string) error {
	body := []byte("Permission denied")
	if mode == "plain messages" {
		body = []byte("Access denied\n")
	}
	if mode == "permission" {
		body = []byte(`{"error":{"type":"permission_error","message":"The API key does not have access to this model"}}`)
	}
	return &providers.UpstreamErrorResponse{Status: 403, Body: body}
}
