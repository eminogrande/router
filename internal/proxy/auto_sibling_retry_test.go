package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func independentChatRoutes(t *testing.T) (router.Decision, router.Decision) {
	t.Helper()
	var first router.Decision
	for _, m := range catalog.Models {
		if m.Source != catalog.SourceOpenSource || m.Tier == catalog.TierUnknown || m.ForceModelOnly {
			continue
		}
		for _, b := range catalog.RoutableBindings(m) {
			if b.DirectFailover || !b.AllowsAutoRecovery(m.Source) || !providers.IsOpenAICompat(b.Provider) || providers.IsGateway(b.Provider) {
				continue
			}
			d := router.Decision{Provider: b.Provider, Model: m.ID}
			if first.Model == "" {
				first = d
				continue
			}
			if _, shared := catalog.BindingFor(first.Model, d.Provider); !shared {
				return first, d
			}
		}
	}
	t.Fatal("need two distinct deployment routes")
	return first, router.Decision{}
}

func TestAutoChatRetriesOnlyWithoutReadySibling(t *testing.T) {
	first, next := independentChatRoutes(t)
	busy := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	for _, tc := range []struct {
		name      string
		failure   error
		lastFails bool
	}{
		{"rate limited", &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}, false},
		{"unavailable", busy, false},
		{"connection reset", syscall.ECONNRESET, false},
		{"last route retries", busy, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first.Metadata = &router.RoutingMetadata{
				CandidateModels:    []string{first.Model, next.Model},
				CandidateProviders: map[string]string{first.Model: first.Provider, next.Model: next.Provider},
			}
			primary := &fakeProvider{proxyErr: tc.failure}
			backup := scriptedStream([]string{openAIChatSSE(next.Model)})
			if tc.lastFails {
				backup = &fakeProvider{proxyErr: busy}
			}
			var sameBindingSleeps, walkSleeps int
			svc := makeProxyService(first, map[string]providers.Client{first.Provider: primary, next.Provider: backup}).
				WithDeploymentKeyedProviders(map[string]struct{}{first.Provider: {}, next.Provider: {}}).
				WithRetrySleep(func(ctx context.Context, d time.Duration) error {
					if d < time.Second {
						sameBindingSleeps++
					} else {
						walkSleeps++
					}
					return ctx.Err()
				})
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil)
			body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
			err := svc.ProxyOpenAIChatCompletion(authedCtx(uuid.NewString()), body, rec, req)
			require.Len(t, primary.proxyBodies, 1)
			if tc.lastFails {
				require.Error(t, err)
				require.Len(t, backup.proxyBodies, 1+dispatch.MaxSameBindingRetries)
				require.Equal(t, dispatch.MaxSameBindingRetries, sameBindingSleeps)
				require.Equal(t, 1, walkSleeps)
				return
			}
			require.NoError(t, err)
			require.Len(t, backup.proxyBodies, 1)
			require.Zero(t, sameBindingSleeps)
			require.Zero(t, walkSleeps)
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"content":"hi"`))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
		})
	}
}

func TestAutoChatSkipsBackoffOnlyForIndependentSavedKey(t *testing.T) {
	first, next := independentChatRoutes(t)
	first.Metadata = &router.RoutingMetadata{
		CandidateModels:    []string{first.Model, next.Model},
		CandidateProviders: map[string]string{first.Model: first.Provider, next.Model: next.Provider},
	}
	for _, mode := range []string{"independent", "shared", "foreign", "deployment only"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.NewString()
			keys := []*auth.ExternalAPIKey{
				{ID: "first", InstallationID: id, Provider: first.Provider, Plaintext: []byte("synthetic-first")},
				{ID: "second", InstallationID: id, Provider: next.Provider, Plaintext: []byte("synthetic-second")},
			}
			switch mode {
			case "shared":
				keys[1].ID = keys[0].ID
			case "foreign":
				keys[1].InstallationID = uuid.NewString()
			case "deployment only":
				keys = keys[:1]
			}
			ctx := credentials.WithExternalKeys(authedCtx(id), keys, nil)
			primary := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}}
			backup := scriptedStream([]string{openAIChatSSE(next.Model)})
			svc := makeProxyService(first, map[string]providers.Client{first.Provider: primary, next.Provider: backup}).
				WithDeploymentKeyedProviders(map[string]struct{}{first.Provider: {}, next.Provider: {}})
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
			err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			if mode != "independent" {
				require.Len(t, primary.proxyBodies, 1+dispatch.MaxSameBindingRetries)
				return
			}
			require.NoError(t, err)
			require.Len(t, primary.proxyBodies, 1)
			require.Len(t, backup.proxyCreds, 1)
			require.NotNil(t, backup.proxyCreds[0])
			require.Equal(t, keys[1].ID, backup.proxyCreds[0].ExternalKeyID)
		})
	}
}
