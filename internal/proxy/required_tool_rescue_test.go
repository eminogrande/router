package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The served model only supports an automatic tool choice, so the router
// downgrades the client's forced tool choice on the wire. The sibling honors
// it. The client requirement survives the downgrade.
const (
	requiredToolServedModel  = "claude-sonnet-5-6"
	requiredToolSiblingModel = "claude-opus-4-7"
)

const requiredToolBody = `{"model":"claude-sonnet-5-6","stream":true,"max_tokens":4096,
"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object","properties":{"command":{"type":"string"}}}}],
"tool_choice":{"type":"any"},
"messages":[{"role":"user","content":"list the files in the repo"}]}`

const optionalToolBody = `{"model":"claude-sonnet-5-6","stream":true,"max_tokens":4096,
"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object","properties":{"command":{"type":"string"}}}}],
"tool_choice":{"type":"auto"},
"messages":[{"role":"user","content":"list the files in the repo"}]}`

type requiredToolFixture struct {
	svc      *proxy.Service
	store    *fakePinStore
	repo     *capturingBillingRepo
	mu       sync.Mutex
	calls    map[string]int
	bodies   map[string][]byte
	served   func(w http.ResponseWriter)
	sibling  func(w http.ResponseWriter)
	upstream *httptest.Server
}

func requiredToolDecision() router.Decision {
	return router.Decision{
		Provider: providers.ProviderAnthropic,
		Model:    requiredToolServedModel,
		Metadata: &router.RoutingMetadata{
			PolicyGroup:     "cluster-3",
			CandidateModels: []string{requiredToolServedModel, requiredToolSiblingModel},
			CandidateProviders: map[string]string{
				requiredToolServedModel:  providers.ProviderAnthropic,
				requiredToolSiblingModel: providers.ProviderAnthropic,
			},
		},
	}
}

func newRequiredToolFixture(t *testing.T) *requiredToolFixture {
	t.Helper()
	f := &requiredToolFixture{calls: map[string]int{}, bodies: map[string][]byte{}}
	f.served = func(w http.ResponseWriter) {
		writeSSE(w, anthropicSSE(requiredToolServedModel, []string{textBlock("The repo has three files.")}, "end_turn"))
	}
	f.sibling = func(w http.ResponseWriter) {
		writeSSE(w, anthropicSSE(requiredToolSiblingModel, []string{textBlock("Listing them."), toolUseBlock("1", "toolu_1")}, "tool_use"))
	}
	f.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		f.mu.Lock()
		f.calls[model]++
		f.bodies[model] = body
		f.mu.Unlock()
		if model == requiredToolSiblingModel {
			f.sibling(w)
			return
		}
		f.served(w)
	}))
	t.Cleanup(f.upstream.Close)
	decision := requiredToolDecision()
	f.store = newFakePinStore()
	f.repo = &capturingBillingRepo{}
	f.svc = proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: decision},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: anthropic.NewClient("test-anthropic-key", f.upstream.URL)}),
		nil, f.store, false, providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(f.repo)}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}}).
		WithRetrySleep(noRetrySleep).
		WithEarlyStopRedo(flags.EarlyStopRedoOn)
	return f
}

func (f *requiredToolFixture) serve(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := requestcontext.WithClientIdentity(authedCtx("11111111-1111-1111-1111-111111111111"), requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppPi})
	ctx = billing.WithOrganizationPrepaid(ctx)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, "org-required-tool")
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, f.svc.ProxyMessages(ctx, []byte(body), rec, req))
	return rec
}

func (f *requiredToolFixture) callsTo(model string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[model]
}

func (f *requiredToolFixture) bodyTo(model string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[model]
}

// A client that demands a tool call gets one: the tool-less reply of the
// served candidate is re-served on the sibling before the client sees it.
func TestProxyMessages_RequiredToolChoice_RescuesToollessReplyOnSibling(t *testing.T) {
	f := newRequiredToolFixture(t)

	rec := f.serve(t, requiredToolBody)

	assert.Equal(t, 1, f.callsTo(requiredToolServedModel))
	assert.Equal(t, 1, f.callsTo(requiredToolSiblingModel), "the tool-less reply is re-served once on the sibling")
	out := rec.Body.String()
	assert.NotContains(t, out, "The repo has three files", "the client never sees the tool-less reply")
	assert.Contains(t, out, `"type":"tool_use"`, "the client gets the sibling's tool call")
	assert.Equal(t, 1, strings.Count(out, "event: message_start"), "one assistant message reaches the client")
	assert.Equal(t, requiredToolSiblingModel, rec.Header().Get(requestcontext.HeaderRouterModel))

	debits := f.repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredToolSiblingModel, debits[0].RouterModel, "the settled turn is the one that served")

	servedBody := f.bodyTo(requiredToolServedModel)
	require.NotNil(t, servedBody)
	assert.Equal(t, "auto", gjson.GetBytes(servedBody, "tool_choice.type").String(),
		"the served candidate only supports an automatic tool choice")
	assert.Len(t, gjson.GetBytes(servedBody, "tools").Array(), 1, "the request scope is unchanged")

	siblingBody := f.bodyTo(requiredToolSiblingModel)
	require.NotNil(t, siblingBody)
	assert.Equal(t, "any", gjson.GetBytes(siblingBody, "tool_choice.type").String(),
		"the original client requirement reaches a candidate that can honor it")
	assert.Len(t, gjson.GetBytes(siblingBody, "tools").Array(), 1, "the request scope is unchanged")
}

// An optional tool turn may answer with text: the reply is served as it is.
func TestProxyMessages_RequiredToolChoice_OptionalToolTurnKeepsText(t *testing.T) {
	f := newRequiredToolFixture(t)

	rec := f.serve(t, optionalToolBody)

	assert.Equal(t, 1, f.callsTo(requiredToolServedModel))
	assert.Zero(t, f.callsTo(requiredToolSiblingModel), "an optional tool turn is never re-served")
	assert.Contains(t, rec.Body.String(), "The repo has three files")
}

// A reply that calls the tool is served as it is.
func TestProxyMessages_RequiredToolChoice_ValidToolCallPassesThrough(t *testing.T) {
	f := newRequiredToolFixture(t)
	f.served = func(w http.ResponseWriter) {
		writeSSE(w, anthropicSSE(requiredToolServedModel, []string{textBlock("Listing them."), toolUseBlock("1", "toolu_2")}, "tool_use"))
	}

	rec := f.serve(t, requiredToolBody)

	assert.Zero(t, f.callsTo(requiredToolSiblingModel), "a turn that calls the tool is served as is")
	out := rec.Body.String()
	assert.Contains(t, out, "toolu_2")
	assert.Contains(t, out, "event: message_stop")
	assert.Equal(t, requiredToolServedModel, rec.Header().Get(requestcontext.HeaderRouterModel))
}

// A client that leaves the tool choice out may answer with text as well.
func TestProxyMessages_RequiredToolChoice_AbsentToolChoiceKeepsText(t *testing.T) {
	f := newRequiredToolFixture(t)
	body := `{"model":"claude-sonnet-5-6","stream":true,"max_tokens":4096,
"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object","properties":{"command":{"type":"string"}}}}],
"messages":[{"role":"user","content":"list the files in the repo"}]}`

	rec := f.serve(t, body)

	assert.Zero(t, f.callsTo(requiredToolSiblingModel), "an absent tool choice is never re-served")
	assert.Contains(t, rec.Body.String(), "The repo has three files")
}

// A cancelled client ends the turn: the rescue does not run afterwards.
func TestProxyMessages_RequiredToolChoice_CancelledClientDoesNotRescue(t *testing.T) {
	f := newRequiredToolFixture(t)
	ctx, cancel := context.WithCancel(authedCtx("11111111-1111-1111-1111-111111111111"))
	defer cancel()
	ctx = requestcontext.WithClientIdentity(ctx, requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppPi})
	ctx = billing.WithOrganizationPrepaid(ctx)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, "org-required-tool")
	// The client leaves as the tool-less reply completes: the turn is served,
	// the gate withholds it, and the redo must not reach the sibling.
	upstream := &fakeProvider{
		proxyResponse: func(w http.ResponseWriter) {
			writeSSE(w, anthropicSSE(requiredToolServedModel, []string{textBlock("The repo has three files.")}, "end_turn"))
			cancel()
		},
	}
	svc := proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: requiredToolDecision()},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: upstream}),
		nil, newFakePinStore(), false, providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(f.repo)}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}}).
		WithRetrySleep(noRetrySleep).
		WithEarlyStopRedo(flags.EarlyStopRedoOn)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))

	_ = svc.ProxyMessages(ctx, []byte(requiredToolBody), rec, req)

	require.Len(t, upstream.proxyBodies, 1, "a cancelled turn is not re-served")
	assert.Equal(t, requiredToolServedModel, gjson.GetBytes(upstream.proxyBodies[0], "model").String())
	debits := f.repo.recordedDebits()
	require.Len(t, debits, 1, "a cancelled turn is billed once")
	assert.Equal(t, requiredToolServedModel, debits[0].RouterModel, "the served turn settles once, on the model that served")
}
