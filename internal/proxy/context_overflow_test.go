package proxy_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	anthropicapi "weave-os/router/internal/api/anthropic"
	openaiapi "weave-os/router/internal/api/openai"
	"weave-os/router/internal/auth"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const overflowInstallationID = "00000000-0000-0000-0000-000000000001"

func overflowingProvider(body string) *fakeProvider {
	return &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(body)}}
}

func TestAutoUpstreamOverflowUsesEligibleSibling(t *testing.T) {
	const overflow = `{"error":{"code":"context_length_exceeded"}}`
	const report = `{"error":{"message":"The input (800021 tokens) is longer than the model's context length (524288 tokens)."}}`
	for _, tc := range []struct {
		name                      string
		reply                     string
		explicit, forced, allFull bool
	}{
		{name: "another model fits", reply: overflow},
		{name: "reported context", reply: report},
		{name: "reported context plain", reply: `The input (800021 tokens) is longer than the model's context length (524288 tokens).`},
		{name: "reported explicit", reply: report, explicit: true},
		{name: "reported forced", reply: report, forced: true},
		{name: "ordinary output length", reply: `{"error":{"message":"The requested output (800021 tokens) is longer than the model's context length (524288 tokens)."}}`},
		{name: "inverted counts", reply: `{"error":{"message":"The input (100 tokens) is longer than the model's context length (524288 tokens)."}}`},
		{name: "generic malformed input", reply: `{"error":{"message":"The input is longer than the field limit."}}`},
		{name: "both full", reply: overflow, allFull: true},
		{name: "invalid request", reply: `{"error":{"code":"invalid_request_error"}}`},
		{name: "explicit model", reply: overflow, explicit: true},
		{name: "forced model", reply: overflow, forced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := slowSiblingDecision()
			second := first.Metadata.CandidateProviders[slowSiblingModel]
			model := router.ModelAutomaticAlias
			if tc.explicit {
				model = first.Model
			}
			if tc.forced {
				first.Reason = router.ReasonUserForceModel
			}
			a := overflowingProvider(tc.reply)
			b := &fakeProvider{proxyResponse: func(w http.ResponseWriter) { writeOpenAISuccess(w, slowSiblingModel) }}
			if tc.allFull {
				b = overflowingProvider(overflow)
			}
			svc := makeProxyService(first, map[string]providers.Client{first.Provider: a, second: b}).
				WithDeploymentKeyedProviders(map[string]struct{}{first.Provider: {}, second: {}})
			ctx := authedCtx(overflowInstallationID)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			rec := httptest.NewRecorder()
			body := []byte(fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"Explain a tree."}]}`, model))
			err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			if tc.allFull {
				require.Error(t, err)
				require.NotEmpty(t, a.proxyBodies)
				require.NotEmpty(t, b.proxyBodies)
				cls, ok := proxy.ClassifyDispatchError(err)
				require.True(t, ok)
				require.Equal(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind)
				return
			}
			require.Len(t, a.proxyBodies, 1)
			require.Len(t, b.proxyBodies, 1)
			require.NoError(t, err)
			require.Equal(t, second, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
			require.NotContains(t, rec.Body.String(), "context_length_exceeded")
		})
	}
}

// An upstream overflow must reach Claude Code as its native prompt-too-long,
// never the upstream's own body: the handler renders the classified error.
func TestProxyMessages_UpstreamOverflowIsLeftForNativeRendering(t *testing.T) {
	upstream := overflowingProvider(`{"error":{"message":"Your input exceeds the context window of this model.","code":"context_length_exceeded"}}`)
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-haiku-4-5", Reason: "cluster"}},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: upstream}),
		nil, newFakePinStore(), false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts())

	rec := httptest.NewRecorder()
	body := []byte(`{"model":"claude-haiku-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
	err := svc.ProxyMessages(authedCtx(overflowInstallationID), body, rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil))

	require.Error(t, err)
	cls, ok := proxy.ClassifyDispatchError(err)
	require.True(t, ok)
	assert.Equal(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind)
	assert.Len(t, upstream.proxyBodies, 1, "an overflow is not retried against the same window")
	assert.Zero(t, rec.Body.Len(), "the upstream's OpenAI-shaped body must not reach an Anthropic client")
}

// The pre-filter's ÷4 byte estimate counts JSON escape syntax, so an escaped
// prompt can look too large for a forced model it fits. The force must still
// dispatch and leave the verdict to the provider's exact token count; a real
// overflow then returns as the native prompt-too-long error tested above.
func TestProxyMessages_ForcedModelDispatchesPastByteEstimate(t *testing.T) {
	const forced = "claude-sonnet-4-5"
	upstream := &fakeProvider{}
	fr := &fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-opus-5", Reason: "cluster"}}
	svc := proxy.WithStrategyPorts(proxy.NewService(fr, dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: upstream}),
		nil, newFakePinStore(), false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithAvailableModels(map[string]struct{}{forced: {}, "claude-opus-5": {}})

	// 150k non-ASCII runes, each ASCII-escaped to a 6-byte JSON escape: ~900KB
	// on the wire, which the ÷4 estimate reads as ~225k tokens against the
	// forced model's 200k window.
	content := strconv.QuoteToASCII(strings.Repeat("中", 150_000))
	body := []byte(`{"model":"` + forced + `","max_tokens":1024,"messages":[{"role":"user","content":` + content + `}]}`)
	httpReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
	httpReq.Header.Set(requestcontext.ForceModelHeader, forced)
	require.NoError(t, svc.ProxyMessages(authedCtx(overflowInstallationID), body, httptest.NewRecorder(), httpReq))

	require.Len(t, upstream.proxyBodies, 1)
	assert.Equal(t, forced, gjson.GetBytes(upstream.proxyBodies[0], "model").String(),
		"the byte estimate alone must not reroute a forced pin")
	assert.Zero(t, fr.routeCalls, "a forced pin never consults the scorer")
}

func proxyResponsesOverflow(t *testing.T, stream bool) *httptest.ResponseRecorder {
	t.Helper()
	upstream := overflowingProvider(`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 1050000 tokens > 1000000 maximum"}}`)
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-haiku-4-5", Reason: "cluster"}},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: upstream}),
		nil, newFakePinStore(), false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts())

	rec := httptest.NewRecorder()
	body := `{"model":"claude-haiku-4-5","input":"hi","stream":false}`
	if stream {
		body = `{"model":"claude-haiku-4-5","input":"hi","stream":true}`
	}
	err := svc.ProxyOpenAIResponses(authedCtx(overflowInstallationID), []byte(body), rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", nil))
	require.Error(t, err)
	cls, ok := proxy.ClassifyDispatchError(err)
	require.True(t, ok)
	assert.Equal(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind)
	return rec
}

// Codex compacts only on an in-stream response.failed carrying
// context_length_exceeded; opencode classifies the same shape.
func TestProxyOpenAIResponses_StreamingOverflowIsNativeResponseFailed(t *testing.T) {
	rec := proxyResponsesOverflow(t, true)
	assert.Equal(t, http.StatusOK, rec.Code)
	out := rec.Body.String()
	assert.Contains(t, out, "event: response.created")
	assert.Contains(t, out, "event: response.failed")
	assert.Contains(t, out, `"code":"context_length_exceeded"`)
	assert.NotContains(t, out, "1050000 tokens", "the upstream's own body never leaks")
}

func TestProxyOpenAIResponses_NonStreamingOverflowIsNativeError(t *testing.T) {
	rec := proxyResponsesOverflow(t, false)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "context_length_exceeded", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
	assert.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
}

// responsesOverflowClient answers the way OpenAI's Responses API does for an
// over-window prompt: HTTP 200, then an in-stream error and response.failed.
type responsesOverflowClient struct {
	endpoints []providers.Endpoint
}

func (c *responsesOverflowClient) Proxy(_ context.Context, _ router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	c.endpoints = append(c.endpoints, prep.Endpoint)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, payload := range []string{
		`{"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]},"sequence_number":0}`,
		`{"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window of this model. Please adjust your input and try again.","param":"input"},"sequence_number":1}`,
		`{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model. Please adjust your input and try again."},"output":[]},"sequence_number":2}`,
	} {
		if _, err := io.WriteString(w, "data: "+payload+"\n\n"); err != nil {
			return err
		}
	}
	return nil
}

func (c *responsesOverflowClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return providers.ErrNotImplemented
}

// A GPT model reports an overflow inside a 200 stream. Translated for an
// Anthropic or chat client it must still classify as a context overflow, so
// the handler renders the native prompt-too-long rather than a generic 502.
func TestCrossFormatResponsesOverflowClassifiesAsContextWindowExceeded(t *testing.T) {
	ingresses := map[string]struct {
		path  string
		body  string
		proxy func(*proxy.Service) func(context.Context, []byte, http.ResponseWriter, *http.Request) error
	}{
		"messages": {
			path: "/v1/messages",
			body: `{"model":"gpt-5-mini","max_tokens":1024,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`,
			proxy: func(s *proxy.Service) func(context.Context, []byte, http.ResponseWriter, *http.Request) error {
				return s.ProxyMessages
			},
		},
		"chat_completions": {
			path: "/v1/chat/completions",
			body: `{"model":"gpt-5-mini","max_tokens":1024,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`,
			proxy: func(s *proxy.Service) func(context.Context, []byte, http.ResponseWriter, *http.Request) error {
				return s.ProxyOpenAIChatCompletion
			},
		},
	}
	for name, surface := range ingresses {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/stream=%t", name, stream), func(t *testing.T) {
				upstream := &responsesOverflowClient{}
				svc := proxy.WithStrategyPorts(proxy.NewService(
					&fakeRouter{decision: router.Decision{Provider: providers.ProviderOpenAI, Model: "gpt-5-mini", Reason: "cluster"}},
					dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenAI: upstream}),
					nil, newFakePinStore(), false, providers.ProviderOpenAI, "gpt-5-mini", nil), hmm.ServingPorts())

				rec := httptest.NewRecorder()
				body := []byte(fmt.Sprintf(surface.body, stream))
				err := surface.proxy(svc)(authedCtx(overflowInstallationID), body, rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, surface.path, nil))

				require.Error(t, err)
				cls, ok := proxy.ClassifyDispatchError(err)
				require.True(t, ok)
				assert.Equal(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind)
				require.Equal(t, []providers.Endpoint{providers.EndpointResponses}, upstream.endpoints,
					"served on the Responses API, and an overflow is not retried against the same window")
				assert.NotContains(t, rec.Body.String(), "upstream Responses request failed")
			})
		}
	}
}

// overflowPolicy is a sidecar that always picks the first offered candidate.
type overflowPolicy struct{}

func (overflowPolicy) Decide(_ context.Context, query policy.Query) (policy.Result, error) {
	if len(query.Candidates) == 0 {
		return policy.Result{}, errors.New("no candidates offered")
	}
	return policy.Result{Model: query.Candidates[0].CatalogID, Provider: query.Candidates[0].Provider}, nil
}

// hmmOverflowService routes on the HMM policy path over models, all served by
// provider through upstream.
func hmmOverflowService(provider string, upstream providers.Client, models ...string) *proxy.Service {
	available := make(map[string]struct{}, len(models))
	for _, model := range models {
		available[model] = struct{}{}
	}
	resolver := policy.NewResolver(available, map[string]struct{}{provider: {}}, func(m catalog.Model) string { return m.ID }, policy.ManagedProviderPolicy())
	routing := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: router.StrategyHMM, Unavailable: hmm.ErrHMMUnavailable}, overflowPolicy{}, resolver)
	return proxy.WithStrategyPorts(proxy.NewService(&fakeRouter{}, dispatch.NewClients(map[string]providers.Client{provider: upstream}),
		nil, newFakePinStore(), false, provider, models[0], nil), hmm.ServingPorts()).
		WithAvailableModels(available).
		WithPolicyStrategy(policy.StrategySpec{Strategy: router.StrategyHMM, Router: routing, Unavailable: hmm.ErrHMMUnavailable})
}

// A request whose estimate rules out every model reaches the widest one on
// the HMM path too, so the provider's exact count decides and a real overflow
// returns as the client's native prompt-too-long, never "no model is routable".
func TestHMMTotalOverflowReachesUpstreamOnEveryIngress(t *testing.T) {
	// ~1.08M tokens of user text: past every window, by the pre-filter's
	// estimate and the resolver's text estimate alike.
	prompt := strings.Repeat("overflow ", 540_000)
	for _, test := range []struct {
		name, provider, path, body, admitted string
		models                               []string
		send                                 func(*proxy.Service, context.Context, []byte, http.ResponseWriter, *http.Request) error
	}{
		{"messages", providers.ProviderAnthropic, "/v1/messages",
			`{"model":"claude-opus-4-8","max_tokens":1024,"messages":[{"role":"user","content":"` + prompt + `"}]}`,
			"claude-opus-4-8", []string{"claude-opus-4-8", "claude-haiku-4-5"}, (*proxy.Service).ProxyMessages},
		{"chat", providers.ProviderAnthropic, "/v1/chat/completions",
			`{"model":"claude-opus-4-8","messages":[{"role":"user","content":"` + prompt + `"}]}`,
			"claude-opus-4-8", []string{"claude-opus-4-8", "claude-haiku-4-5"}, (*proxy.Service).ProxyOpenAIChatCompletion},
		{"responses", providers.ProviderAnthropic, "/v1/responses",
			`{"model":"claude-opus-4-8","input":"` + prompt + `"}`,
			"claude-opus-4-8", []string{"claude-opus-4-8", "claude-haiku-4-5"}, (*proxy.Service).ProxyOpenAIResponses},
		{"gemini", providers.ProviderGoogle, "/v1beta/models/gemini-2.5-pro:generateContent",
			`{"contents":[{"role":"user","parts":[{"text":"` + prompt + `"}]}]}`,
			"gemini-2.5-pro", []string{"gemini-2.5-pro"}, (*proxy.Service).ProxyGeminiGenerateContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			upstream := overflowingProvider(`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 1100000 tokens > 1000000 maximum"}}`)
			svc := hmmOverflowService(test.provider, upstream, test.models...)
			ctx := router.WithStrategy(authedCtx(overflowInstallationID), router.StrategyHMM)

			err := test.send(svc, ctx, []byte(test.body), httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, test.path, nil))

			require.Error(t, err)
			cls, ok := proxy.ClassifyDispatchError(err)
			require.True(t, ok)
			assert.Equal(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind, "got %v", err)
			require.Len(t, upstream.proxyBodies, 1, "the widest model is dispatched so the provider decides")
		})
	}
}

// A wider-window model the request cannot reach (its provider is not enabled)
// must not mask a total overflow of every servable model: the widest servable
// one is still dispatched so the provider decides.
func TestTotalOverflowIgnoresWiderUnservableModel(t *testing.T) {
	// ~900k-token estimate plus a 128k output reserve: past a 1M window, inside
	// Gemini's 1,048,576 one.
	prompt := strings.Repeat("overflow ", 450_000)
	body := `{"model":"claude-opus-4-8","max_tokens":128000,"messages":[{"role":"user","content":"` + prompt + `"}]}`
	upstream := overflowingProvider(`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 1100000 tokens > 1000000 maximum"}}`)
	svc := hmmOverflowService(providers.ProviderAnthropic, upstream, "claude-opus-4-8", "gemini-3.5-flash")
	ctx := router.WithStrategy(authedCtx(overflowInstallationID), router.StrategyHMM)

	err := svc.ProxyMessages(ctx, []byte(body), httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil))

	require.Error(t, err)
	cls, ok := proxy.ClassifyDispatchError(err)
	require.True(t, ok)
	assert.Equal(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind, "got %v", err)
	require.Len(t, upstream.proxyBodies, 1, "the widest servable model is dispatched so the provider decides")
}

// When a policy reason, not size, empties the pool, the org still hears it is
// its model selection to widen.
func TestHMMPolicyEmptiedPoolStaysNoRoutableModels(t *testing.T) {
	upstream := &fakeProvider{}
	svc := hmmOverflowService(providers.ProviderAnthropic, upstream, "claude-opus-4-8", "claude-haiku-4-5")
	ctx := context.WithValue(router.WithStrategy(authedCtx(overflowInstallationID), router.StrategyHMM),
		requestcontext.InstallationExcludedModelsContextKey{}, []string{"claude-opus-4-8", "claude-haiku-4-5"})
	body := []byte(`{"model":"claude-opus-4-8","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`)

	err := svc.ProxyMessages(ctx, body, httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil))

	require.Error(t, err)
	cls, ok := proxy.ClassifyDispatchError(err)
	require.True(t, ok)
	assert.Equal(t, ingress.DispatchErrorNoRoutableModels, cls.Kind, "got %v", err)
	assert.Empty(t, upstream.proxyBodies)
}

// overflowDetailService serves one forced model through upstream, which always
// answers with a counted prompt-too-long refusal.
func overflowDetailService(t *testing.T, provider, model, reply string) (*proxy.Service, *fakeProvider) {
	t.Helper()
	upstream := overflowingProvider(reply)
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: provider, Model: model, Reason: "cluster"}},
		dispatch.NewClients(map[string]providers.Client{provider: upstream}),
		nil, newFakePinStore(), false, provider, model, nil), hmm.ServingPorts())
	return svc, upstream
}

const countedOverflow = `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 1050000 tokens > 1000000 maximum"}}`

type overflowSend func(s *proxy.Service, ctx context.Context, body []byte, w http.ResponseWriter, r *http.Request) error

func directSend(send overflowSend) func(*proxy.Service) overflowSend {
	return func(*proxy.Service) overflowSend { return send }
}

// handlerSend serves through the production handler, which renders the
// classified 400 for a non-streaming request.
func handlerSend[P any](route string, handler func(P, *auth.Service, ingress.ErrorVocabulary) gin.HandlerFunc) func(*proxy.Service) overflowSend {
	return func(svc *proxy.Service) overflowSend {
		return func(s *proxy.Service, ctx context.Context, body []byte, w http.ResponseWriter, _ *http.Request) error {
			port, _ := any(s).(P)
			engine := gin.New()
			engine.POST(route, handler(port, nil, ingress.ErrorVocabulary{Classify: proxy.ClassifyDispatchError, TerminalMessage: proxy.TerminalErrorMessage}))
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body))
			engine.ServeHTTP(w, req)
			return nil
		}
	}
}

// The 400 for a context overflow keeps its human message and adds the served
// model, its window, the router's estimate, the requested max_tokens and the
// upstream's own counts, so a client can decide to compact, retry or switch.
func TestContextOverflowDetailReachesEveryIngress(t *testing.T) {
	type surface struct {
		name     string
		provider string
		model    string
		body     string
		prefix   string
		send     func(*proxy.Service) overflowSend
	}
	messagesBody := func(stream bool) string {
		return fmt.Sprintf(`{"model":"claude-haiku-4-5","max_tokens":777,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream)
	}
	chatBody := func(stream bool) string {
		return fmt.Sprintf(`{"model":"gpt-5-mini","max_tokens":777,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream)
	}
	responsesBody := func(stream bool) string {
		// The Responses API names its output cap max_output_tokens.
		return fmt.Sprintf(`{"model":"gpt-5-mini","max_output_tokens":777,"input":"hi","stream":%t}`, stream)
	}
	surfaces := []surface{
		{"messages", providers.ProviderAnthropic, "claude-haiku-4-5", messagesBody(false), `"type":"error"`,
			handlerSend("/v1/messages", anthropicapi.MessagesHandler)},
		{"messages_stream", providers.ProviderAnthropic, "claude-haiku-4-5", messagesBody(true), `"type":"error"`,
			handlerSend("/v1/messages", anthropicapi.MessagesHandler)},
		{"chat", providers.ProviderOpenAI, "gpt-5-mini", chatBody(false), `"context_length_exceeded"`,
			handlerSend("/v1/chat/completions", openaiapi.ChatCompletionHandler)},
		{"chat_stream", providers.ProviderOpenAI, "gpt-5-mini", chatBody(true), `"context_length_exceeded"`,
			handlerSend("/v1/chat/completions", openaiapi.ChatCompletionHandler)},
		{"responses", providers.ProviderOpenAI, "gpt-5-mini", responsesBody(false), `"context_length_exceeded"`,
			directSend((*proxy.Service).ProxyOpenAIResponses)},
		{"responses_stream", providers.ProviderOpenAI, "gpt-5-mini", responsesBody(true), "event: response.failed",
			directSend((*proxy.Service).ProxyOpenAIResponses)},
	}
	for _, tc := range surfaces {
		t.Run(tc.name, func(t *testing.T) {
			svc, upstream := overflowDetailService(t, tc.provider, tc.model, countedOverflow)
			rec := httptest.NewRecorder()
			err := tc.send(svc)(svc, authedCtx(overflowInstallationID), []byte(tc.body), rec,
				httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil))
			require.Len(t, upstream.proxyBodies, 1, "an overflow is not retried against the same window")

			out := rec.Body.String()
			assert.Contains(t, out, tc.prefix)
			assert.Contains(t, out, `"context_overflow"`)
			assert.Contains(t, out, `"model":"`+tc.model+`"`)
			assert.Contains(t, out, `"provider":"`+tc.provider+`"`)
			assert.Contains(t, out, `"context_window":`+strconv.Itoa(catalog.ContextWindowFor(tc.model)))
			assert.Contains(t, out, `"max_tokens":777`)
			assert.Contains(t, out, `"estimate_tokens":`)
			assert.Contains(t, out, `"upstream_tokens":1050000`)
			assert.Contains(t, out, `"upstream_limit":1000000`)
			assert.Contains(t, out, "prompt is too long", "the human message is unchanged")
			assert.NotContains(t, out, "1050000 tokens > 1000000 maximum", "the upstream's own body never leaks")

			// The handler-rendered surfaces return no error; the direct ones do,
			// and it classifies with the same detail the body carries.
			if err == nil {
				return
			}
			cls, ok := proxy.ClassifyDispatchError(err)
			require.True(t, ok)
			assert.Equal(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind)
			require.NotNil(t, cls.ContextOverflow)
			assert.Equal(t, tc.model, cls.ContextOverflow.Model)
			assert.Equal(t, catalog.ContextWindowFor(tc.model), cls.ContextOverflow.ContextWindow)
			assert.Equal(t, 777, cls.ContextOverflow.MaxTokens)
			assert.Positive(t, cls.ContextOverflow.EstimateTokens)
			assert.Equal(t, 1050000, cls.ContextOverflow.UpstreamTokens)
			assert.Equal(t, 1000000, cls.ContextOverflow.UpstreamLimit)
			assert.True(t, strings.HasPrefix(cls.Message, "prompt is too long"), "the human message is unchanged")
		})
	}
}

// A non-overflow upstream 400 carries no overflow detail.
func TestContextOverflowDetailStaysAbsentForOtherErrors(t *testing.T) {
	svc, _ := overflowDetailService(t, providers.ProviderAnthropic, "claude-haiku-4-5", `{"error":{"message":"tools.0.name: invalid"}}`)
	err := svc.ProxyMessages(authedCtx(overflowInstallationID),
		[]byte(`{"model":"claude-haiku-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`),
		httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil))
	require.Error(t, err)
	cls, ok := proxy.ClassifyDispatchError(err)
	require.True(t, ok)
	assert.NotEqual(t, ingress.DispatchErrorContextWindowExceeded, cls.Kind)
	assert.Nil(t, cls.ContextOverflow)
}
