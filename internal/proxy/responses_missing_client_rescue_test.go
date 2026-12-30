package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

const missingClientStrategy router.Strategy = "missing-client-auto"

// cancelAwareProvider refuses an attempt the moment the caller's context is
// done, as the real provider adapters do.
type cancelAwareProvider struct {
	*fakeProvider
}

func (p *cancelAwareProvider) Proxy(ctx context.Context, decision router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	if err := ctx.Err(); err != nil {
		p.proxyBodies = append(p.proxyBodies, append([]byte(nil), prep.Body...))
		return err
	}
	return p.fakeProvider.Proxy(ctx, decision, prep, w, r)
}

func missingClientChatWire(stream bool) *fakeProvider {
	wire := capWireResponse("chat", stream, false)
	return &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, wire)
	}}
}

func missingClientPartialThenFail() *fakeProvider {
	chunk := `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"upstream","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}` + "\n\n"
	return &fakeProvider{
		proxyResponse: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, chunk)
		},
		proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable},
	}
}

type missingClientOptions struct {
	// callable maps a candidate index to the stub that owns a client for it.
	callable map[int]func() *fakeProvider
}

type missingClientSetup struct {
	choices []router.Decision
	stubs   map[string]*fakeProvider
	svc     *proxy.Service
	repo    *capturingBillingRepo
	ctx     context.Context
}

// newMissingClientSetup builds an Auto turn whose primary candidate has no
// client. The sibling rescue order follows the candidate score, so choices[1]
// is tried before choices[2].
func newMissingClientSetup(t *testing.T, opts missingClientOptions) *missingClientSetup {
	t.Helper()
	scorer := newBackupScorer(t)
	choices := []router.Decision{scorer.choices[0], scorer.choices[1], scorer.choices[2]}
	clients := map[string]providers.Client{}
	stubs := map[string]*fakeProvider{}
	keyed := map[string]struct{}{}
	for _, d := range choices {
		keyed[d.Provider] = struct{}{}
	}
	for idx, makeStub := range opts.callable {
		d := choices[idx]
		stub := makeStub()
		clients[d.Provider] = stub
		stubs[d.Provider] = stub
	}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: missingClientStrategy, Router: scorer}).
		WithIngress(responsesBroadFormats(true))
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), missingClientStrategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	return &missingClientSetup{choices: choices, stubs: stubs, svc: svc, repo: repo, ctx: ctx}
}

func (s *missingClientSetup) call(t *testing.T, surface string, stream bool, body string, decorate func(context.Context) context.Context) (*httptest.ResponseRecorder, error) {
	t.Helper()
	ctx := s.ctx
	if decorate != nil {
		ctx = decorate(ctx)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(body))
	var err error
	switch surface {
	case "responses":
		err = s.svc.ProxyOpenAIResponses(ctx, []byte(body), rec, req)
	case "chat":
		err = s.svc.ProxyOpenAIChatCompletion(ctx, []byte(body), rec, req)
	case "messages":
		err = s.svc.ProxyMessages(ctx, []byte(body), rec, req)
	default:
		t.Fatalf("unknown surface %q", surface)
	}
	return rec, err
}

func missingClientResponsesBody(stream bool) string {
	return `{"model":"auto","stream":` + map[bool]string{true: "true", false: "false"}[stream] + `,"input":"Explain a tree."}`
}

func responsesCompletedModel(t *testing.T, body string, stream bool) string {
	t.Helper()
	if !stream {
		require.Equal(t, "completed", gjson.Get(body, "status").String(), "non-stream Responses body must complete")
		return gjson.Get(body, "model").String()
	}
	var model string
	completed := 0
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if gjson.Get(payload, "type").String() != "response.completed" {
			continue
		}
		completed++
		model = gjson.Get(payload, "response.model").String()
		require.Equal(t, "completed", gjson.Get(payload, "response.status").String())
	}
	require.Equal(t, 1, completed, "streaming Responses body must complete exactly once")
	return model
}

func TestResponsesAutoMissingPrimaryClientReachesAlternate(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "non_stream"
		if stream {
			name = "stream"
		}
		t.Run("working_last_route/"+name, func(t *testing.T) {
			// Only the last sibling candidate has a client.
			s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return missingClientChatWire(stream) }}})
			served := s.choices[2]
			rec, err := s.call(t, "responses", stream, missingClientResponsesBody(stream), nil)
			require.NoError(t, err)
			require.Equal(t, served.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Equal(t, served.Model, rec.Header().Get(requestcontext.HeaderRouterModel))
			require.Equal(t, served.Model, responsesCompletedModel(t, rec.Body.String(), stream))
			debits := s.repo.recordedDebits()
			require.Len(t, debits, 1, "a rescued Responses turn is accounted exactly once")
			require.Equal(t, served.Model, debits[0].RouterModel)
			require.Len(t, s.stubs[served.Provider].proxyBodies, 1)
		})

		t.Run("compared_surfaces/"+name, func(t *testing.T) {
			for _, tc := range []struct {
				surface string
				body    string
			}{
				{"chat", `{"model":"auto","stream":` + map[bool]string{true: "true", false: "false"}[stream] + `,"messages":[{"role":"user","content":"Explain a tree."}]}`},
				{"messages", `{"model":"auto","stream":` + map[bool]string{true: "true", false: "false"}[stream] + `,"max_tokens":64,"messages":[{"role":"user","content":"Explain a tree."}]}`},
				{"responses", missingClientResponsesBody(stream)},
			} {
				t.Run(tc.surface, func(t *testing.T) {
					s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return missingClientChatWire(stream) }}})
					served := s.choices[2]
					rec, err := s.call(t, tc.surface, stream, tc.body, nil)
					require.NoError(t, err)
					require.Equal(t, served.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
					require.Equal(t, served.Model, rec.Header().Get(requestcontext.HeaderRouterModel))
					require.Len(t, s.repo.recordedDebits(), 1)
					require.Len(t, s.stubs[served.Provider].proxyBodies, 1)
					if tc.surface == "responses" {
						require.Equal(t, served.Model, responsesCompletedModel(t, rec.Body.String(), stream))
					} else {
						require.Contains(t, rec.Body.String(), "answer", "the alternate must serve usable output")
					}
				})
			}
		})
	}

	t.Run("tools_preserved", func(t *testing.T) {
		s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return missingClientChatWire(false) }}})
		served := s.choices[2]
		body := `{"model":"auto","stream":false,"input":"Read the file.","tools":[{"type":"function","name":"read_file","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]}`
		rec, err := s.call(t, "responses", false, body, nil)
		require.NoError(t, err)
		require.Equal(t, served.Model, responsesCompletedModel(t, rec.Body.String(), false))
		require.Len(t, s.stubs[served.Provider].proxyBodies, 1)
		require.Contains(t, string(s.stubs[served.Provider].proxyBodies[0]), "read_file", "the upstream request must keep the caller's tool")
		require.Len(t, s.repo.recordedDebits(), 1)
	})

	t.Run("media_preserved", func(t *testing.T) {
		s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return missingClientChatWire(false) }}})
		served := s.choices[2]
		body := `{"model":"auto","stream":false,"input":[{"role":"user","content":[{"type":"input_text","text":"Describe this."},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]}]}`
		// A Codex client keeps image parts in the upstream request.
		codex := func(ctx context.Context) context.Context {
			return context.WithValue(ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppCodex})
		}
		rec, err := s.call(t, "responses", false, body, codex)
		require.NoError(t, err)
		require.Equal(t, served.Model, responsesCompletedModel(t, rec.Body.String(), false))
		require.Len(t, s.stubs[served.Provider].proxyBodies, 1)
		require.Contains(t, string(s.stubs[served.Provider].proxyBodies[0]), "image_url", "the upstream request must keep the caller's media part")
	})
}

func TestResponsesMissingClientRescueBoundaries(t *testing.T) {
	t.Run("credential_scope_preserved", func(t *testing.T) {
		s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return missingClientChatWire(false) }}})
		served := s.choices[2]
		primary := s.choices[0]
		key := &auth.ExternalAPIKey{ID: "missing-client-primary-key", InstallationID: uuid.NewString(), Provider: primary.Provider, Plaintext: []byte("synthetic-primary-secret")}
		ctx := credentials.WithExternalKeys(s.ctx, []*auth.ExternalAPIKey{key}, nil)
		rec, err := s.call(t, "responses", false, missingClientResponsesBody(false), func(context.Context) context.Context { return ctx })
		require.NoError(t, err)
		require.Equal(t, served.Model, responsesCompletedModel(t, rec.Body.String(), false))
		for _, creds := range s.stubs[served.Provider].proxyCreds {
			if creds != nil {
				require.NotEqual(t, primary.Provider, creds.Provider)
				require.NotEqual(t, "synthetic-primary-secret", string(creds.APIKey))
			}
		}
		require.Len(t, s.repo.recordedDebits(), 1)
	})

	t.Run("explicit_model_is_refused_without_rescue", func(t *testing.T) {
		s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return missingClientChatWire(false) }}})
		primary := s.choices[0]
		body := `{"model":"` + primary.Model + `","stream":false,"input":"Explain a tree."}`
		_, err := s.call(t, "responses", false, body, nil)
		require.Error(t, err, "an explicit model choice is never rescued")
		require.Empty(t, s.repo.recordedDebits())
		require.Empty(t, s.stubs[s.choices[2].Provider].proxyBodies)
	})

	t.Run("credits_denied_never_dispatches", func(t *testing.T) {
		s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return missingClientChatWire(false) }}})
		_, err := s.call(t, "responses", false, missingClientResponsesBody(false), billing.WithWeaveCreditsDenied)
		require.Error(t, err)
		require.Empty(t, s.repo.recordedDebits())
		require.Empty(t, s.stubs[s.choices[2].Provider].proxyBodies)
	})

	t.Run("all_down_refused_without_debit", func(t *testing.T) {
		for _, stream := range []bool{false, true} {
			s := newMissingClientSetup(t, missingClientOptions{})
			rec, err := s.call(t, "responses", stream, missingClientResponsesBody(stream), nil)
			require.Error(t, err)
			require.Empty(t, s.repo.recordedDebits())
			require.NotContains(t, rec.Body.String(), "response.completed")
		}
	})

	t.Run("cancelled_turn_never_debits", func(t *testing.T) {
		s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{2: func() *fakeProvider { return &fakeProvider{} }}})
		served := s.choices[2]
		cancelled, cancel := context.WithCancel(s.ctx)
		cancel()
		clients := map[string]providers.Client{served.Provider: &cancelAwareProvider{fakeProvider: s.stubs[served.Provider]}}
		svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
			DeploymentKeyedProviders: map[string]struct{}{s.choices[0].Provider: {}, s.choices[1].Provider: {}, served.Provider: {}},
			Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(s.repo)},
		}).WithPolicyStrategy(policy.StrategySpec{Strategy: missingClientStrategy, Router: newBackupScorer(t)}).WithIngress(responsesBroadFormats(true))
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(cancelled, http.MethodPost, "/v1/responses", nil)
		err := svc.ProxyOpenAIResponses(cancelled, []byte(`{"model":"auto","stream":true,"input":"Explain a tree."}`), rec, req)
		require.Error(t, err)
		require.Empty(t, s.repo.recordedDebits())
		require.NotContains(t, rec.Body.String(), "response.completed")
	})

	t.Run("no_replay_after_output_commitment", func(t *testing.T) {
		// The first callable sibling streams partial output and then fails; a
		// later sibling exists but must not replay after answer bytes reached
		// the caller.
		s := newMissingClientSetup(t, missingClientOptions{callable: map[int]func() *fakeProvider{
			1: func() *fakeProvider { return missingClientPartialThenFail() },
			2: func() *fakeProvider { return missingClientChatWire(true) },
		}})
		first := s.stubs[s.choices[1].Provider]
		second := s.stubs[s.choices[2].Provider]
		rec, err := s.call(t, "responses", true, missingClientResponsesBody(true), nil)
		require.Error(t, err)
		require.Len(t, first.proxyBodies, 1)
		require.Empty(t, second.proxyBodies, "no second route may run after answer bytes are committed")
		require.Equal(t, 1, strings.Count(rec.Body.String(), `"delta":"partial"`), "the committed partial output is emitted once")
		require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.created"), "the turn opens exactly once")
		require.Contains(t, rec.Body.String(), "event: response.failed")
		require.NotContains(t, rec.Body.String(), `"text":"answer"`, "the later route must not append a replay")
		require.Empty(t, s.repo.recordedDebits(), "a failed committed turn is not billed")
	})
}
