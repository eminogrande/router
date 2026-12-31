package proxy_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/timing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const reasoningProgressModel = string(catalog.ModelIDGPT55)

func completedReasoningFrame(index int) string {
	return fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":{"type":"reasoning","id":"rs_%d","encrypted_content":"opaque_%d","summary":[]}}`, index, index, index)
}

func flushResponsesFrame(w http.ResponseWriter, frame string) bool {
	_, err := io.WriteString(w, "data: "+frame+"\n\n")
	flusher, ok := w.(http.Flusher)
	if !ok {
		return false
	}
	flusher.Flush()
	return err == nil
}

func TestResponsesReasoningProgress_LongReasoningCompletes(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		chat, gateway, throughput bool
	}{
		{name: "direct to anthropic"},
		{name: "direct to chat", chat: true},
		{name: "gateway to anthropic", gateway: true},
		{name: "gateway reasoning does not count as slow output", gateway: true, throughput: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logBuf := captureCompletionLog(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			ctx, stamps := timing.WithTiming(ctx)
			reasoningFinished := make(chan struct{})
			releaseAnswer := make(chan struct{})
			var attempts atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				assert.Equal(t, "/v1/responses", r.URL.Path)
				w.Header().Set("Content-Type", "text/event-stream")
				// 960ms is well beyond the 300ms stall budget + 100ms poll.
				for i := range 12 {
					frame := completedReasoningFrame(i)
					if tc.chat {
						frame = `{"type":"response.reasoning_text.delta","output_index":0,"delta":"working "}`
					}
					if !flushResponsesFrame(w, frame) {
						return
					}
					select {
					case <-r.Context().Done():
						return
					case <-time.After(80 * time.Millisecond):
					}
				}
				close(reasoningFinished)
				select {
				case <-r.Context().Done():
					return
				case <-releaseAnswer:
				}
				for _, frame := range []string{
					`{"type":"response.output_text.delta","output_index":12,"delta":"answer"}`,
					`{"type":"response.output_item.done","output_index":12,"item":{"type":"message","content":[{"type":"output_text","text":"answer"}]}}`,
					`{"type":"response.output_item.added","output_index":13,"item":{"type":"function_call","call_id":"call_read","name":"read_file"}}`,
					`{"type":"response.function_call_arguments.delta","output_index":13,"delta":"{\"path\":\"main.go\"}"}`,
					`{"type":"response.output_item.done","output_index":13,"item":{"type":"function_call","call_id":"call_read","name":"read_file","arguments":"{\"path\":\"main.go\"}"}}`,
					`{"type":"response.completed","response":{"id":"resp_ok","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":8}}}`,
				} {
					if !flushResponsesFrame(w, frame) {
						return
					}
				}
			}))
			defer upstream.Close()
			defer cancel()

			provider := providers.ProviderOpenAI
			var client providers.Client = openai.NewClientWithStallTimeouts("test-key", upstream.URL, time.Second, 2*time.Second, 300*time.Millisecond)
			if tc.gateway {
				provider = providers.ProviderOpenAIGateway
				client = openaicompat.NewClientWithStallTimeouts("test-key", upstream.URL+"/v1", 2*time.Second, 300*time.Millisecond)
				if tc.throughput {
					// If reasoning enters the throughput counter, two sparse
					// productive 150ms windows fail this stream before the answer.
					client = openaicompat.NewClientWithThroughputGuard("test-key", upstream.URL+"/v1", 150*time.Millisecond, 100*time.Millisecond, 100)
				}
			}
			svc := makeProxyService(router.Decision{Provider: provider, Model: reasoningProgressModel}, map[string]providers.Client{provider: client}).
				WithDeploymentKeyedProviders(map[string]struct{}{provider: {}})
			rec := httptest.NewRecorder()
			finished := make(chan error, 1)
			joined := make(chan struct{})
			go func() {
				defer close(joined)
				if tc.chat {
					req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(chatToolTurnBody))
					finished <- svc.ProxyOpenAIChatCompletion(ctx, []byte(chatToolTurnBody), rec, req)
				} else {
					req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(gatewayToolTurn))
					finished <- svc.ProxyMessages(ctx, []byte(gatewayToolTurn), rec, req)
				}
			}()
			defer func() { cancel(); <-joined }()
			select {
			case err := <-finished:
				t.Fatalf("stream ended during advancing reasoning: %v", err)
			case <-ctx.Done():
				t.Fatal("reasoning phase did not finish")
			case <-reasoningFinished:
			}
			assert.Positive(t, stamps.UpstreamFirstByteNanos.Load())
			assert.Zero(t, stamps.UpstreamFirstOutputNanos.Load(), "reasoning must not stamp first output")
			close(releaseAnswer)
			select {
			case err := <-finished:
				require.NoError(t, err)
			case <-ctx.Done():
				t.Fatal("stream did not complete")
			}
			assert.EqualValues(t, 1, attempts.Load())
			assert.Positive(t, stamps.UpstreamFirstOutputNanos.Load())
			body := rec.Body.String()
			assert.Contains(t, body, "answer")
			assert.Contains(t, body, `"name":"read_file"`)
			assert.Contains(t, body, `\"path\":\"main.go\"`)
			assert.NotContains(t, body, `"type":"error"`)
			assert.NotContains(t, logBuf.String(), "stall_kind=")
			if tc.chat {
				assert.Contains(t, body, `"reasoning_content":"working "`)
				assert.Contains(t, body, `"finish_reason":"tool_calls"`)
				assert.Contains(t, body, "data: [DONE]")
			} else {
				signatures := 0
				for _, line := range strings.Split(body, "\n") {
					payload := strings.TrimPrefix(line, "data: ")
					if gjson.Get(payload, "delta.type").String() != "signature_delta" {
						continue
					}
					envelope, err := base64.StdEncoding.DecodeString(gjson.Get(payload, "delta.signature").String())
					require.NoError(t, err)
					assert.Equal(t, fmt.Sprintf("rs_%d", signatures), gjson.GetBytes(envelope, "id").String())
					assert.Equal(t, fmt.Sprintf("opaque_%d", signatures), gjson.GetBytes(envelope, "enc").String())
					signatures++
				}
				assert.Equal(t, 12, signatures, "every opaque reasoning item must survive in order")
				assert.Less(t, strings.LastIndex(body, "signature_delta"), strings.Index(body, `"text":"answer"`))
				assert.Contains(t, body, "event: message_stop")
			}
		})
	}
}

type reasoningStallCase struct {
	name, frame, failureClass, stallKind                         string
	initialReasoning, continuousReasoning, silence, cancelCaller bool
	deadline                                                     time.Duration
}

func (tc reasoningStallCase) budget() time.Duration {
	if tc.deadline > 0 {
		return tc.deadline
	}
	return 5 * time.Second
}

func (tc reasoningStallCase) timeouts() (idle, stall time.Duration) {
	switch {
	case tc.silence:
		return 250 * time.Millisecond, 2 * time.Second
	case tc.continuousReasoning:
		return 2 * time.Second, time.Second
	default:
		return 2 * time.Second, 300 * time.Millisecond
	}
}

const reasoningStallCancelAfter = 1700 * time.Millisecond

type reasoningStallUpstream struct {
	t                    *testing.T
	tc                   reasoningStallCase
	cancel               func()
	attempts             atomic.Int32
	lastReasoningAtNanos atomic.Int64
}

func (u *reasoningStallUpstream) serve(w http.ResponseWriter, r *http.Request) {
	u.attempts.Add(1)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	assertAs[http.Flusher](u.t, w).Flush()
	if u.tc.initialReasoning && !u.sendInitialReasoning(w, r) {
		return
	}
	if u.tc.cancelCaller {
		timer := time.AfterFunc(reasoningStallCancelAfter, u.cancel)
		defer timer.Stop()
	}
	if u.tc.silence {
		<-r.Context().Done()
		return
	}
	u.streamFrames(w, r)
}

func (u *reasoningStallUpstream) sendInitialReasoning(w http.ResponseWriter, r *http.Request) bool {
	// Progress after 200ms proves that the stall clock resets,
	// rather than measuring only time since response headers.
	for i := range 3 {
		u.lastReasoningAtNanos.Store(time.Now().UnixNano())
		if !flushResponsesFrame(w, completedReasoningFrame(i)) {
			return false
		}
		select {
		case <-r.Context().Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
}

func (u *reasoningStallUpstream) streamFrames(w http.ResponseWriter, r *http.Request) {
	for index := 3; ; index++ {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
		frame := u.tc.frame
		if u.tc.continuousReasoning {
			frame = completedReasoningFrame(index)
		}
		if !flushResponsesFrame(w, frame) {
			return
		}
		if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
			return
		}
		assertAs[http.Flusher](u.t, w).Flush()
	}
}

type reasoningStallRun struct {
	elapsed              time.Duration
	stall                time.Duration
	attempts             int32
	lastReasoningAtNanos int64
	body                 string
	logs                 string
}

func (tc reasoningStallCase) assertOutcome(t *testing.T, run reasoningStallRun) {
	t.Helper()
	if tc.initialReasoning {
		assert.EqualValues(t, 1, run.attempts, "thinking-only commitment prohibits replay")
		assert.Contains(t, run.body, "signature_delta")
		assert.Contains(t, run.body, "event: error")
		assert.NotContains(t, run.body, "event: message_stop")
		assert.Contains(t, run.logs, "stream_failure_class="+tc.failureClass)
		if tc.stallKind == "output_idle" {
			assert.GreaterOrEqual(t, time.Since(time.Unix(0, run.lastReasoningAtNanos)), run.stall)
		}
	}
	if tc.stallKind != "" {
		assert.Contains(t, run.logs, "stall_kind="+tc.stallKind)
	}
	if tc.continuousReasoning {
		assert.GreaterOrEqual(t, run.elapsed, 700*time.Millisecond)
		assert.GreaterOrEqual(t, run.elapsed, run.stall, "advancing reasoning must outlive the output stall budget")
		if tc.deadline > 0 {
			assert.GreaterOrEqual(t, run.elapsed, tc.deadline, "stream must run until the caller deadline")
		}
		assert.NotContains(t, run.logs, "stall_kind=")
	}
	assert.NotContains(t, run.logs, "aborting for retry")
}

func runReasoningStallCase(t *testing.T, tc reasoningStallCase) {
	t.Helper()
	logBuf := captureCompletionLog(t)
	budget := tc.budget()
	idle, stall := tc.timeouts()
	var cancel context.CancelFunc
	upstream := &reasoningStallUpstream{t: t, tc: tc, cancel: func() {
		if cancel != nil {
			cancel()
		}
	}}
	server := httptest.NewServer(http.HandlerFunc(upstream.serve))
	defer server.Close()
	client := openai.NewClientWithStallTimeouts("test-key", server.URL, time.Second, idle, stall)
	svc := makeProxyService(router.Decision{Provider: providers.ProviderOpenAI, Model: reasoningProgressModel}, map[string]providers.Client{providers.ProviderOpenAI: client})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(gatewayToolTurn))
	started := time.Now()
	ctx, stop := context.WithTimeout(t.Context(), budget)
	defer stop()
	cancel = stop
	err := svc.ProxyMessages(ctx, []byte(gatewayToolTurn), rec, req)
	elapsed := time.Since(started)
	require.Error(t, err)
	assert.Less(t, elapsed, budget+2*time.Second, "must terminate promptly around the caller deadline")
	tc.assertOutcome(t, reasoningStallRun{
		elapsed:              elapsed,
		stall:                stall,
		attempts:             upstream.attempts.Load(),
		lastReasoningAtNanos: upstream.lastReasoningAtNanos.Load(),
		body:                 rec.Body.String(),
		logs:                 logBuf.String(),
	})
}

func TestResponsesReasoningProgress_StallAndCancellation(t *testing.T) {
	for _, tc := range []reasoningStallCase{
		{name: "status and ping only", frame: `{"type":"response.in_progress"}`, stallKind: "output_idle"},
		{name: "empty deltas", frame: `{"type":"response.reasoning_text.delta","delta":""}`, stallKind: "output_idle"},
		{name: "empty items", frame: `{"type":"response.output_item.done","item":{"type":"reasoning","summary":[]}}`, stallKind: "output_idle"},
		{name: "reasoning then keepalives cannot replay", initialReasoning: true, frame: `{"type":"response.in_progress"}`, failureClass: "output_stall_watchdog", stallKind: "output_idle"},
		{name: "byte silence", initialReasoning: true, silence: true, failureClass: "idle_watchdog", stallKind: "byte_idle"},
		{name: "parent deadline", initialReasoning: true, continuousReasoning: true, deadline: 2 * time.Second, failureClass: "deadline"},
		{name: "caller cancellation", initialReasoning: true, continuousReasoning: true, cancelCaller: true, failureClass: "client_canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runReasoningStallCase(t, tc)
		})
	}
}
