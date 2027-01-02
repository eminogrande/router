package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The Chat/Responses required-tool hold withholds a tool-less reply so the
// sibling walk can re-serve it on a higher-tier candidate. When that walk
// cannot run, withholding turns a servable reply into an error. The hold must
// arm only under the same gates the sibling walk uses (and the gates Messages
// applies to its early-stop redo target): sibling failover enabled and the
// target admissible. With sibling failover off, the tool-less reply is
// delivered exactly as /v1/messages delivers it in the same configuration.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_SiblingFailoverOffDeliversToollessReply(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	f.svc = f.svc.WithSiblingFailover(false)

	rec := httptest.NewRecorder()
	require.NoError(t, f.serveChat(t, requiredToolChatBody, rec))
	assert.Zero(t, f.siblingCalls(), "sibling failover is off, so no sibling is called")
	assert.Contains(t, rec.Body.String(), requiredToolChatText, "the tool-less reply is delivered when no rescue can run")
	assert.Contains(t, rec.Body.String(), `"finish_reason":"stop"`)
	assert.Len(t, f.repo.recordedDebits(), 1, "the served turn settles once")

	messages := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, f.svc.ProxyMessages(requiredToolChatCtx(), []byte(requiredToolBody), messages, req))
	assert.Zero(t, f.siblingCalls())
	assert.Contains(t, messages.Body.String(), requiredToolChatText, "Messages delivers the same reply in the same configuration")
}

// Control: with the sibling walk viable the hold still arms, the tool-less
// reply is withheld and the sibling serves the tool call.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_SiblingFailoverOnStillRescues(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	f.svc = f.svc.WithSiblingFailover(true).WithEarlyStopRedo(flags.EarlyStopRedoOn)

	rec := httptest.NewRecorder()
	require.NoError(t, f.serveChat(t, requiredToolChatBody, rec))
	assert.Equal(t, 1, f.siblingCalls(), "the withheld reply is re-served on the sibling")
	assert.NotContains(t, rec.Body.String(), requiredToolChatText)
	assert.Contains(t, rec.Body.String(), "toolu_chat")
}

// The native Responses hold arms through the same predicate: with sibling
// failover off the tool-less native stream passes to the client untouched and
// the sibling model is never called.
func TestProxyOpenAIResponses_RequiredToolChoice_SiblingFailoverOffDeliversToollessReply(t *testing.T) {
	const luna = "gpt-5.6-luna"
	const terra = "gpt-5.6-terra"
	var lunaHits, terraHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if model == terra {
			terraHits.Add(1)
			for _, frame := range nativeRequiredResponsesToolFrames(terra) {
				_, _ = io.WriteString(w, frame)
			}
			return
		}
		lunaHits.Add(1)
		for _, frame := range nativeRequiredResponsesToollessHead(luna) {
			_, _ = io.WriteString(w, frame)
		}
		_, _ = io.WriteString(w, nativeRequiredResponsesToollessTail(luna))
	}))
	t.Cleanup(upstream.Close)

	decision := router.Decision{
		Provider: providers.ProviderOpenAI,
		Model:    luna,
		Metadata: &router.RoutingMetadata{
			PolicyGroup:        "cluster-native",
			CandidateModels:    []string{luna, terra},
			CandidateProviders: map[string]string{luna: providers.ProviderOpenAI, terra: providers.ProviderOpenAI},
		},
	}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: decision},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenAI: openai.NewClient("test-openai-key", upstream.URL)}),
		nil, newFakePinStore(), false, providers.ProviderOpenAI, luna, newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(repo)}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderOpenAI: {}}).
		WithRetrySleep(noRetrySleep).
		WithEarlyStopRedo(flags.EarlyStopRedoOn).
		WithSiblingFailover(false)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(""))
	req.Header.Set("X-App", "pi")
	require.NoError(t, svc.ProxyOpenAIResponses(requiredToolChatCtx(), []byte(requiredNativeResponsesBody), rec, req))

	assert.Equal(t, int32(1), lunaHits.Load())
	assert.Zero(t, terraHits.Load(), "sibling failover is off, so the sibling is never called")
	assert.Contains(t, rec.Body.String(), requiredToolChatText, "the tool-less native reply is delivered when no rescue can run")
	assert.Contains(t, rec.Body.String(), `"type":"response.completed"`)
	assert.Len(t, repo.recordedDebits(), 1, "the served turn settles exactly once")
}

// requiredToolOAuthCtx carries a Claude subscription OAuth token, as the auth
// middleware stashes it. OAuth makes subscriptionSiblingAllowed true, so the
// sibling walk sets SubscriptionOnlySibling and only re-serves once the
// subscription pool is marked unavailable. A required-tool omission never marks
// the pool unavailable, so the walk cannot run for it and the hold must not
// withhold the servable tool-less reply.
func requiredToolOAuthCtx() context.Context {
	return requestcontext.WithCredentials(requiredToolChatCtx(), &requestcontext.Credentials{
		Source: requestcontext.SourceSubscription,
		OAuth:  true,
		APIKey: []byte("sk-ant-oat01-required-tool-oauth"),
	})
}

// #578: with Claude OAuth credentials the sibling walk is subscription-only and
// cannot run for a required-tool omission. The hold must stay disarmed so the
// tool-less reply is delivered instead of becoming a 503 no rescue can replace.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_OAuthSubscriptionOnlyDeliversToollessReply(t *testing.T) {
	f := newRequiredToolChatFixture(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	require.NoError(t, f.svc.ProxyOpenAIChatCompletion(requiredToolOAuthCtx(), []byte(requiredToolChatBody), rec, req))

	assert.Zero(t, f.siblingCalls(), "the subscription-only sibling walk cannot run for a tool omission")
	assert.Contains(t, rec.Body.String(), requiredToolChatText, "the servable tool-less reply is delivered, not withheld")
	assert.Contains(t, rec.Body.String(), `"finish_reason":"stop"`)
	assert.Len(t, f.repo.recordedDebits(), 1, "the served turn settles once")
}
