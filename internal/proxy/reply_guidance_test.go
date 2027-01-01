package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

const (
	guidanceMessagesBody  = `{"model":"auto","stream":true,"system":"You are Claude Code.","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"Read","description":"r","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto"},"max_tokens":256}`
	guidanceChatBody      = `{"model":"auto","stream":true,"messages":[{"role":"system","content":"You are Codex."},{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`
	guidanceResponsesBody = `{"model":"auto","stream":true,"instructions":"You are Codex.","input":[{"type":"message","role":"user","content":"hi"}]}`
	// The inbound Gemini surface carries its system text in systemInstruction.parts.
	guidanceGeminiBody = `{"model":"auto","stream":false,"systemInstruction":{"parts":[{"text":"You are a coding agent."}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"read","description":"r","parameters":{"type":"object"}}]}]}`
)

func guidanceBools(keys ...flags.Key) map[flags.Key]bool {
	bools := map[flags.Key]bool{
		flags.KeyReplyGuidanceActionFirst:    false,
		flags.KeyReplyGuidanceTerse:          false,
		flags.KeyReplyGuidanceMinimalChanges: false,
	}
	for _, key := range keys {
		bools[key] = true
	}
	return bools
}

func guidanceCtx(keys ...flags.Key) context.Context {
	return flags.WithOverrides(context.Background(), flags.Overrides{Bools: guidanceBools(keys...)})
}

type guidanceSurface struct {
	name string
	run  func(t *testing.T, ctx context.Context, body []byte) ([]byte, *fakeRouter)
}

func guidanceSurfaces() []guidanceSurface {
	return []guidanceSurface{
		{"anthropic messages", func(t *testing.T, ctx context.Context, body []byte) ([]byte, *fakeRouter) {
			t.Helper()
			provider := scriptedStream(anthropicCompleteFrames)
			routerStub := &fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-opus-4-8", Reason: "test"}}
			svc := proxy.WithStrategyPorts(proxy.NewService(routerStub, dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: provider}), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).WithRetrySleep(noRetrySleep)
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
			require.NoError(t, svc.ProxyMessages(ctx, body, rec, req))
			require.Len(t, provider.proxyBodies, 1)
			return provider.proxyBodies[0], routerStub
		}},
		{"openai chat", func(t *testing.T, ctx context.Context, body []byte) ([]byte, *fakeRouter) {
			t.Helper()
			provider := scriptedStream(chatCompleteFrames)
			routerStub := &fakeRouter{decision: router.Decision{Provider: providers.ProviderOpenRouter, Model: "deepseek/deepseek-v4-flash", Reason: "test"}}
			svc := proxy.WithStrategyPorts(proxy.NewService(routerStub, dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenRouter: provider}), nil, nil, false, providers.ProviderOpenAI, "gpt-5.6-luna", nil), hmm.ServingPorts()).WithRetrySleep(noRetrySleep)
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
			require.Len(t, provider.proxyBodies, 1)
			return provider.proxyBodies[0], routerStub
		}},
		{"openai responses", func(t *testing.T, ctx context.Context, body []byte) ([]byte, *fakeRouter) {
			t.Helper()
			provider := scriptedStream(responsesCompleteFrames)
			routerStub := &fakeRouter{decision: router.Decision{Provider: providers.ProviderOpenAI, Model: "gpt-5.6-luna", Reason: "test"}}
			svc := proxy.WithStrategyPorts(proxy.NewService(routerStub, dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenAI: provider}), nil, nil, false, providers.ProviderOpenAI, "gpt-5.6-luna", nil), hmm.ServingPorts()).WithRetrySleep(noRetrySleep)
			runCtx := context.WithValue(ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppCodex})
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(runCtx, http.MethodPost, "/v1/responses", nil)
			require.NoError(t, svc.ProxyOpenAIResponses(runCtx, body, rec, req))
			require.Len(t, provider.proxyBodies, 1)
			return provider.proxyBodies[0], routerStub
		}},
		{"gemini generate content", func(t *testing.T, ctx context.Context, body []byte) ([]byte, *fakeRouter) {
			t.Helper()
			provider := &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
				_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`))
			}}
			routerStub := &fakeRouter{decision: router.Decision{Provider: providers.ProviderGoogle, Model: "gemini-2.5-pro", Reason: "test"}}
			svc := proxy.WithStrategyPorts(proxy.NewService(routerStub, dispatch.NewClients(map[string]providers.Client{providers.ProviderGoogle: provider}), nil, nil, false, providers.ProviderGoogle, "gemini-2.5-flash", nil), hmm.ServingPorts()).WithRetrySleep(noRetrySleep)
			ctx = context.WithValue(ctx, credentials.ManagedSubscriptionEnrollmentUnavailableContextKey{}, true)
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1beta/models/auto:generateContent", nil)
			require.NoError(t, svc.ProxyGeminiGenerateContent(ctx, body, rec, req))
			require.Len(t, provider.proxyBodies, 1)
			return provider.proxyBodies[0], routerStub
		}},
	}
}

func guidanceSurfaceBody(name string) string {
	switch name {
	case "openai chat":
		return guidanceChatBody
	case "openai responses":
		return guidanceResponsesBody
	case "gemini generate content":
		return guidanceGeminiBody
	default:
		return guidanceMessagesBody
	}
}

func guidanceFragments() []string {
	return []string{
		translate.ReplyGuidanceActionFirst,
		translate.ReplyGuidanceTerse,
		translate.ReplyGuidanceMinimalChanges,
	}
}

func TestReplyGuidance_OffLeavesEverySurfaceUnchanged(t *testing.T) {
	for _, surface := range guidanceSurfaces() {
		for _, tc := range []struct {
			name string
			ctx  context.Context
		}{
			{"no override", context.Background()},
			{"explicit off", guidanceCtx()},
		} {
			t.Run(surface.name+"/"+tc.name, func(t *testing.T) {
				body := []byte(guidanceSurfaceBody(surface.name))
				out, _ := surface.run(t, tc.ctx, body)
				for _, fragment := range guidanceFragments() {
					assert.NotContains(t, string(out), fragment)
				}
				baseline, _ := surface.run(t, context.Background(), []byte(guidanceSurfaceBody(surface.name)))
				assert.Equal(t, string(baseline), string(out), "off must be byte-identical to today")
			})
		}
	}
}

func TestReplyGuidance_EachFragmentTogglesIndependentlyOnEverySurface(t *testing.T) {
	fragments := guidanceFragments()
	keys := []flags.Key{flags.KeyReplyGuidanceActionFirst, flags.KeyReplyGuidanceTerse, flags.KeyReplyGuidanceMinimalChanges}
	for _, surface := range guidanceSurfaces() {
		for index, key := range keys {
			t.Run(surface.name+"/"+string(key), func(t *testing.T) {
				out, _ := surface.run(t, guidanceCtx(key), []byte(guidanceSurfaceBody(surface.name)))
				for other, fragment := range fragments {
					if other == index {
						assert.Contains(t, string(out), fragment)
						continue
					}
					assert.NotContains(t, string(out), fragment)
				}
			})
		}
		t.Run(surface.name+"/combined", func(t *testing.T) {
			out, _ := surface.run(t, guidanceCtx(keys...), []byte(guidanceSurfaceBody(surface.name)))
			for _, fragment := range fragments {
				assert.Equal(t, 1, strings.Count(string(out), fragment), "each fragment is appended once")
			}
		})
	}
}

func TestReplyGuidance_NonAutoModelIsUntouched(t *testing.T) {
	cases := map[string]struct {
		body  string
		count int
	}{
		"anthropic messages":      {strings.Replace(guidanceMessagesBody, `"model":"auto"`, `"model":"claude-opus-4-8"`, 1), 1},
		"openai chat":             {strings.Replace(guidanceChatBody, `"model":"auto"`, `"model":"deepseek/deepseek-v4-flash"`, 1), 1},
		"openai responses":        {strings.Replace(guidanceResponsesBody, `"model":"auto"`, `"model":"gpt-5.6-luna"`, 1), 1},
		"gemini generate content": {strings.Replace(guidanceGeminiBody, `"model":"auto"`, `"model":"gemini-2.5-pro"`, 1), 1},
	}
	for _, surface := range guidanceSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := []byte(cases[surface.name].body)
			off, _ := surface.run(t, guidanceCtx(), body)
			on, _ := surface.run(t, guidanceCtx(flags.KeyReplyGuidanceActionFirst, flags.KeyReplyGuidanceTerse, flags.KeyReplyGuidanceMinimalChanges), body)
			for _, fragment := range guidanceFragments() {
				assert.NotContains(t, string(on), fragment)
			}
			assert.Equal(t, string(off), string(on), "a non-Auto request is byte-identical with the flags on")
		})
	}
}

func TestReplyGuidance_StrictOutputFormatIsNotGuided(t *testing.T) {
	cases := map[string]string{
		"openai chat":             `{"model":"auto","stream":true,"response_format":{"type":"json_schema","json_schema":{"name":"out","strict":true,"schema":{"type":"object"}}},"messages":[{"role":"user","content":"hi"}]}`,
		"openai responses":        `{"model":"auto","stream":true,"text":{"format":{"type":"json_schema","name":"out","strict":true,"schema":{"type":"object"}}},"input":"hi"}`,
		"gemini generate content": `{"model":"auto","stream":false,"generationConfig":{"responseMimeType":"application/json","responseSchema":{"type":"object"}},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
	}
	for _, surface := range guidanceSurfaces() {
		strict, ok := cases[surface.name]
		if !ok {
			continue
		}
		t.Run(surface.name, func(t *testing.T) {
			out, _ := surface.run(t, guidanceCtx(flags.KeyReplyGuidanceActionFirst, flags.KeyReplyGuidanceTerse, flags.KeyReplyGuidanceMinimalChanges), []byte(strict))
			for _, fragment := range guidanceFragments() {
				assert.NotContains(t, string(out), fragment)
			}
			off, _ := surface.run(t, guidanceCtx(), []byte(strict))
			assert.Equal(t, string(off), string(out))
		})
	}
}

func guidanceSurfaceByName(name string) guidanceSurface {
	for _, surface := range guidanceSurfaces() {
		if surface.name == name {
			return surface
		}
	}
	panic("unknown surface " + name)
}

// A native Responses request can carry a strict structured output that the chat
// conversion drops, so the envelope no longer reports it. The guidance must not
// leak into the native instructions in that case.
func TestReplyGuidance_NativeCodexStructuredOutputIsNotGuided(t *testing.T) {
	surface := guidanceSurfaceByName("openai responses")
	keys := []flags.Key{flags.KeyReplyGuidanceActionFirst, flags.KeyReplyGuidanceTerse, flags.KeyReplyGuidanceMinimalChanges}
	cases := map[string]string{
		"json schema with a boolean schema": `{"model":"auto","stream":true,"text":{"format":{"type":"json_schema","name":"out","strict":true,"schema":true}},"input":"hi"}`,
		"json lines":                        `{"model":"auto","stream":true,"text":{"format":{"type":"json_lines"}},"input":"hi"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			out, _ := surface.run(t, guidanceCtx(keys...), []byte(body))
			for _, fragment := range guidanceFragments() {
				assert.NotContains(t, string(out), fragment)
			}
		})
	}
	t.Run("plain text is still guided", func(t *testing.T) {
		out, _ := surface.run(t, guidanceCtx(keys...), []byte(guidanceResponsesBody))
		assert.Contains(t, string(out), translate.ReplyGuidanceActionFirst)
	})
}

func TestReplyGuidance_PreservesToolsRoutingInputAndRequestBytes(t *testing.T) {
	for _, surface := range guidanceSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := []byte(guidanceSurfaceBody(surface.name))
			original := string(body)
			out, routerStub := surface.run(t, guidanceCtx(flags.KeyReplyGuidanceActionFirst, flags.KeyReplyGuidanceTerse, flags.KeyReplyGuidanceMinimalChanges), body)
			assert.Equal(t, original, string(body), "the caller's request bytes are not mutated")
			require.NotNil(t, routerStub.capturedReq)
			assert.Equal(t, "auto", routerStub.capturedReq.RequestedModel)
			for _, fragment := range guidanceFragments() {
				assert.NotContains(t, routerStub.capturedReq.PromptText, fragment, "guidance never enters the scoring input")
			}
			switch surface.name {
			case "anthropic messages":
				assert.Equal(t, "Read", gjson.GetBytes(out, "tools.0.name").String())
				assert.Equal(t, "auto", gjson.GetBytes(out, "tool_choice.type").String())
				assert.Equal(t, "256", gjson.GetBytes(out, "max_tokens").Raw)
			case "openai chat":
				assert.JSONEq(t, string(gjson.GetBytes(body, "tools").Raw), gjson.GetBytes(out, "tools").Raw)
			case "gemini generate content":
				assert.JSONEq(t, string(gjson.GetBytes(body, "tools").Raw), gjson.GetBytes(out, "tools").Raw, "tool declarations survive guidance")
				assert.JSONEq(t, string(gjson.GetBytes(body, "contents").Raw), gjson.GetBytes(out, "contents").Raw, "the conversation turns survive guidance")
			}
		})
	}
}

func TestReplyGuidance_SurvivesRetryAndModelSwitch(t *testing.T) {
	pool := backupPool(t, 3).choices
	a, b, c := pool[0], pool[1], pool[2]
	const strategy router.Strategy = "test-guidance-auto"
	ranking := &rankingProbe{
		choices: []router.Decision{a, b, c},
		scores:  map[string]float32{a.Model: 1.0, b.Model: 0.9, c.Model: 0.1},
		order:   []string{a.Model, b.Model, c.Model},
	}
	first := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}}
	second := scriptedStream(chatCompleteFrames)
	clients := map[string]providers.Client{a.Provider: first, b.Provider: second}
	keyed := map[string]struct{}{a.Provider: {}, b.Provider: {}}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: ranking})
	ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
	ctx = flags.WithOverrides(ctx, flags.Overrides{Bools: guidanceBools(flags.KeyReplyGuidanceActionFirst, flags.KeyReplyGuidanceMinimalChanges)})
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(guidanceChatBody)
	original := string(body)
	require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
	require.Len(t, first.proxyBodies, 1, "the primary attempt ran")
	require.Len(t, second.proxyBodies, 1, "the backup attempt served the switch")
	assert.Equal(t, original, string(body))
	guidance := translate.ReplyGuidanceActionFirst + "\n\n" + translate.ReplyGuidanceMinimalChanges
	for _, attempt := range [][]byte{first.proxyBodies[0], second.proxyBodies[0]} {
		system := gjson.GetBytes(attempt, "messages.0.content").String()
		assert.Contains(t, system, guidance, "guidance is rebuilt identically on every attempt")
		assert.NotContains(t, system, translate.ReplyGuidanceTerse)
	}
	assert.Equal(t, a.Model, gjson.GetBytes(first.proxyBodies[0], "model").String())
	assert.Equal(t, b.Model, gjson.GetBytes(second.proxyBodies[0], "model").String(), "the retry switched to a different model")
	// Guidance edits only the prepared upstream body, so the served turn is
	// accounted exactly once, against the attempt that actually answered. The
	// refused primary is never debited and the guidance text never reaches the
	// billing record.
	debits := repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn, one debit")
	assert.Equal(t, b.Model, debits[0].RouterModel, "the debit follows the attempt that served, not the refused primary")
	assert.NotEmpty(t, debits[0].IdempotencyKey, "the debit is retry-safe")
	for _, fragment := range guidanceFragments() {
		assert.NotContains(t, debits[0].RouterRequestID, fragment)
		assert.NotContains(t, debits[0].IdempotencyKey, fragment)
	}
}
