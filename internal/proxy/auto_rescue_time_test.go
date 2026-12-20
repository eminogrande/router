package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type timedChat struct {
	*fakeProvider
	delay   time.Duration
	prelude string
	calls   int
	elapsed time.Duration
}

func (c *timedChat) Proxy(ctx context.Context, d router.Decision, _ providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	start := time.Now()
	defer func() { c.elapsed = time.Since(start) }()
	c.calls++
	if c.prelude != "" {
		if _, err := io.WriteString(w, c.prelude); err != nil {
			return err
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.delay):
		_, err := io.WriteString(w, openAIChatSSE(d.Model))
		return err
	}
}

func timedChatRoutes(t *testing.T, binding, solo bool) (router.Decision, router.Decision) {
	t.Helper()
	first, next := independentChatRoutes(t)
	if binding {
		first = slowSiblingDecision()
		next = router.Decision{Model: first.Model, Provider: first.Metadata.CandidateProviders[slowSiblingModel]}
		first.Metadata = nil
	}
	if !solo && !binding {
		first.Metadata = &router.RoutingMetadata{
			CandidateModels:    []string{first.Model, next.Model},
			CandidateProviders: map[string]string{first.Model: first.Provider, next.Model: next.Provider},
		}
	}
	return first, next
}

func TestAutoReservesTimeWhileSilent(t *testing.T) {
	const visible = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"first\"}}]}\n\n"
	for _, tc := range []struct {
		name, prelude                 string
		solo, cancel, rescue, binding bool
	}{
		{name: "silent", rescue: true},
		{name: "second binding", rescue: true, binding: true},
		{name: "keepalive", prelude: ": ping\n\n", rescue: true},
		{name: "active", prelude: visible},
		{name: "sole route", solo: true},
		{name: "client cancellation", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, next := timedChatRoutes(t, tc.binding, tc.solo)
			primary := &timedChat{fakeProvider: &fakeProvider{}, delay: 900 * time.Millisecond, prelude: tc.prelude}
			backup := &timedChat{fakeProvider: &fakeProvider{}, delay: 100 * time.Millisecond}
			clients := map[string]providers.Client{first.Provider: primary}
			if !tc.solo {
				clients[next.Provider] = backup
			}
			if tc.rescue {
				primary.delay = 2 * time.Second
			}
			svc := makeProxyService(first, clients).WithDeploymentKeyedProviders(map[string]struct{}{first.Provider: {}, next.Provider: {}})
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(authedCtx(uuid.NewString()), time.Second)
				defer cancel()
				if tc.cancel {
					time.AfterFunc(100*time.Millisecond, cancel)
				}
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
				rec := httptest.NewRecorder()
				err := svc.ProxyOpenAIChatCompletion(ctx, []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`), rec, req)
				require.Equal(t, 1, primary.calls)
				if tc.cancel {
					require.ErrorIs(t, err, context.Canceled)
					require.Zero(t, backup.calls)
					return
				}
				require.NoError(t, err)
				require.NoError(t, ctx.Err())
				if tc.rescue {
					require.Equal(t, 1, backup.calls)
					require.Equal(t, next.Provider, rec.Result().Header.Get(requestcontext.HeaderRouterProvider))
					require.Equal(t, time.Second-time.Second/3, primary.elapsed)
					require.Equal(t, backup.delay, backup.elapsed)
				} else {
					require.Zero(t, backup.calls)
					require.Equal(t, primary.delay, primary.elapsed)
				}
				require.Contains(t, rec.Body.String(), "[DONE]")
			})
		})
	}
}
