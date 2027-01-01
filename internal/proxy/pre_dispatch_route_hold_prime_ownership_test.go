package proxy_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
)

// lateWriteRecorder is a ResponseWriter that records every byte and every
// WriteHeader that arrives after the handler has returned. A stream prime that
// outlives its handler writes keepalives into a finished response, which
// net/http does not permit on a keep-alive connection.
type lateWriteRecorder struct {
	mu          sync.Mutex
	hdr         http.Header
	code        int
	body        bytes.Buffer
	wroteHeader bool
	returned    bool
	lateBytes   int
	lateHeaders int
}

func newLateWriteRecorder() *lateWriteRecorder {
	return &lateWriteRecorder{hdr: http.Header{}}
}

func (w *lateWriteRecorder) Header() http.Header {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hdr
}

func (w *lateWriteRecorder) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.returned {
		w.lateHeaders++
	}
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.code = code
}

func (w *lateWriteRecorder) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.returned {
		w.lateBytes += len(b)
	}
	return w.body.Write(b)
}

func (w *lateWriteRecorder) Flush() {}

func (w *lateWriteRecorder) markReturned() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.returned = true
}

func (w *lateWriteRecorder) late() (bytesAfterReturn, headersAfterReturn int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lateBytes, w.lateHeaders
}

// primeLoopGoroutines counts the running stream-prime loops. An entrypoint owns
// the prime routeTurn handed it, so no loop may outlive the handler.
func primeLoopGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Count(string(buf[:n]), "internal/sse.(*PrimeWriter).loop")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// callHoldSurfaceWithWriter mirrors callAuthoritativeSurface (a main-loop turn
// with tools and more than three messages) but writes into the caller's
// ResponseWriter so the test can observe writes after the handler returned.
func callHoldSurfaceWithWriter(ctx context.Context, svc *proxy.Service, surface string, w http.ResponseWriter) error {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/"+surface, nil)
	var body []byte
	switch surface {
	case "chat":
		body = []byte(`{"model":"auto","stream":true,"max_tokens":1024,"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object","properties":{}}}}],` +
			`"messages":[{"role":"user","content":"Explain a tree."},{"role":"assistant","content":"A tree."},{"role":"user","content":"Explain a leaf."},{"role":"user","content":"Explain a root."}]}`)
		return svc.ProxyOpenAIChatCompletion(ctx, body, w, req)
	case "messages":
		body = []byte(`{"model":"auto","stream":true,"max_tokens":1024,"tools":[{"name":"read","input_schema":{"type":"object","properties":{}}}],` +
			`"messages":[{"role":"user","content":"Explain a tree."},{"role":"assistant","content":"A tree."},{"role":"user","content":"Explain a leaf."},{"role":"user","content":"Explain a root."}]}`)
		return svc.ProxyMessages(ctx, body, w, req)
	default:
		panic("unknown surface: " + surface)
	}
}

// TestProxy_StreamingAutoClosesHoldPrimeAfterPostRouteError is the ownership
// regression: routeTurn may start the stream prime for a held turn, and an
// entrypoint that fails after routeTurn returns must still close that prime.
// Otherwise keepalive bytes reach the caller after the handler returned and the
// prime goroutine leaks.
func TestProxy_StreamingAutoClosesHoldPrimeAfterPostRouteError(t *testing.T) {
	pool := newBackupScorer(t).choices[:2]

	for _, surface := range []string{"chat", "messages"} {
		t.Run(surface, func(t *testing.T) {
			scorer := &blipRouteScorer{
				inner:    fixedRosterScorer{choices: pool},
				refusals: 1,
				err:      sidecarDeadlineErr(),
			}
			// The routed provider has no client, so the entrypoint refuses
			// after routeTurn handed back a started prime.
			upstream := &scriptedAutoProvider{last: succeedChatSSE(pool[1].Model)}
			clients := map[string]providers.Client{pool[1].Provider: upstream}
			keyed := map[string]struct{}{pool[0].Provider: {}, pool[1].Provider: {}}
			formats := ingress.New(50 * time.Millisecond)
			formats.PrimeDelay = 300 * time.Millisecond
			h := newAuthoritativeHoldHarness(t, scorer, clients, keyed, formats)

			baseline := primeLoopGoroutines()
			rec := newLateWriteRecorder()
			err := callHoldSurfaceWithWriter(h.ctx, h.svc, surface, rec)
			rec.markReturned()

			require.Error(t, err)
			require.ErrorIs(t, err, dispatch.ErrProviderNotConfigured,
				"the turn must fail after routeTurn returned, not inside it")
			require.Equal(t, 2, scorer.routeCalls(),
				"the hold must have re-run route selection, so routeTurn started a prime")
			assert.Equal(t, baseline, primeLoopGoroutines(),
				"the prime routeTurn started must not outlive the handler")

			time.Sleep(formats.PrimeDelay + 10*formats.Keepalive)
			lateBytes, lateHeaders := rec.late()
			assert.Zero(t, lateBytes, "no keepalive byte may reach the caller after the handler returned")
			assert.Zero(t, lateHeaders, "no header may be written after the handler returned")
			assert.Equal(t, baseline, primeLoopGoroutines(), "no prime goroutine may leak")
			assert.Zero(t, upstream.callCount(), "a turn that never reached dispatch calls no upstream")
			assert.Empty(t, h.repo.recordedDebits())
		})
	}
}
