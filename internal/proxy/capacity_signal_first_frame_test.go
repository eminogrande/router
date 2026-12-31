package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

const anthropicPartialThenCut = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_live","type":"message","role":"assistant","model":"claude-live","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
	"event: content_block_start\n" +
	`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial answer"}}` + "\n\n"

const responsesPartialThenCut = "event: response.created\n" +
	`data: {"type":"response.created","response":{"id":"resp_live","status":"in_progress","output":[]},"sequence_number":0}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","output_index":0,"delta":"partial answer"}` + "\n\n"

const openAIPartialThenCut = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"claude-live","choices":[{"index":0,"delta":{"role":"assistant","content":"partial answer"},"finish_reason":null}]}` + "\n\n"

func streamPartialThenCut(t *testing.T, frames string, cleanClose ...bool) (*httptest.Server, *int) {
	t.Helper()
	clean := len(cleanClose) > 0 && cleanClose[0]
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(frames))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if clean {
			return
		}
		if hijacker, ok := w.(http.Hijacker); ok {
			conn, _, _ := hijacker.Hijack()
			_ = conn.Close()
		}
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

// A client that stops at the first error event must still read the classified
// outcome: on a committed stream that outcome is already decided when the
// attempt fails, so the first frame carries it. The committed output is never
// replayed and the stream is never cancelled by the router.
func TestCapacitySignalFirstErrorFrameCarriesTheOutcome(t *testing.T) {
	for _, tc := range []struct {
		name              string
		surface           string
		native            bool
		wantNamed         bool
		responsesUpstream bool
		cleanClose        bool
	}{
		{name: "messages native", surface: "messages", native: true, wantNamed: true},
		{name: "messages translated", surface: "messages", native: false, wantNamed: true},
		{name: "chat native", surface: "chat", native: true},
		{name: "chat translated", surface: "chat", native: false},
		{name: "messages from responses upstream", surface: "messages", native: true, wantNamed: true, responsesUpstream: true},
		{name: "chat from responses upstream", surface: "chat", native: true, responsesUpstream: true},
		{name: "messages from responses upstream, clean close", surface: "messages", native: true, wantNamed: true, responsesUpstream: true, cleanClose: true},
		{name: "chat from responses upstream, clean close", surface: "chat", native: true, responsesUpstream: true, cleanClose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames, providerName := openAIPartialThenCut, "fireworks"
			switch {
			case tc.responsesUpstream:
				frames, providerName = responsesPartialThenCut, providers.ProviderOpenAI
			case tc.native:
				frames, providerName = anthropicPartialThenCut, providers.ProviderAnthropic
			}
			upstream, requests := streamPartialThenCut(t, frames, tc.cleanClose)
			var client providers.Client
			switch {
			case tc.responsesUpstream:
				openAIClient := openai.NewClient("sk-local", upstream.URL)
				openAIClient.SetCodexBaseURL(upstream.URL)
				client = openAIClient
			case tc.native:
				client = anthropic.NewClient("sk-local", upstream.URL)
			default:
				client = openaicompat.NewClient("sk-local", upstream.URL)
			}
			svc := proxy.WithStrategyPorts(proxy.NewService(
				&fakeRouter{decision: router.Decision{Provider: providerName, Model: "claude-live", Reason: "live"}},
				dispatch.NewClients(map[string]providers.Client{providerName: client}),
				nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
				WithDeploymentKeyedProviders(map[string]struct{}{providerName: {}}).
				WithRetrySleep(noRetrySleep)

			rec := httptest.NewRecorder()
			var err error
			if tc.surface == "messages" {
				body := []byte(`{"model":"claude-live","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
				err = svc.ProxyMessages(context.Background(), body, rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil))
			} else {
				body := []byte(`{"model":"claude-live","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
				err = svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil))
			}
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)

			body := rec.Body.String()
			assert.Contains(t, body, "partial answer", "committed output must reach the caller")
			first, named := firstErrorFrame(t, body)
			assert.Equal(t, tc.wantNamed, named, "frame shape: %s", first)
			assert.Equal(t, ingress.CapacityOutcomeUnknownCode, gjson.Get(first, "error.code").String(),
				"the first error frame must carry the classified outcome: %s", first)
			assert.NotContains(t, first, "please retry", "an ambiguous outcome must not invite a retry")
			assert.Contains(t, first, "outcome is unknown")
			assert.Equal(t, 1, *requests, "a committed stream is never replayed")
		})
	}
}

func firstErrorFrame(t *testing.T, body string) (string, bool) {
	t.Helper()
	for _, block := range strings.Split(body, "\n\n") {
		switch {
		case strings.HasPrefix(block, "event: error\ndata: "):
			return strings.TrimSpace(strings.TrimPrefix(block, "event: error\ndata: ")), true
		case strings.HasPrefix(block, "data: ") && gjson.Get(strings.TrimPrefix(block, "data: "), "error").Exists():
			return strings.TrimSpace(strings.TrimPrefix(block, "data: ")), false
		}
	}
	t.Fatalf("no error frame in body: %s", body)
	return "", false
}
