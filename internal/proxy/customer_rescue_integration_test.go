package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

type savedKeyScorer struct {
	choices []router.Decision
	offers  []map[string]struct{}
}

func (s *savedKeyScorer) Route(_ context.Context, req router.Request) (router.Decision, error) {
	s.offers = append(s.offers, req.EnabledProviders)
	for _, choice := range s.choices {
		if _, ok := req.EnabledProviders[choice.Provider]; ok {
			return choice, nil
		}
	}
	return router.Decision{}, policy.ErrNoEligibleArm
}

func TestSavedKeyRescuesSoftPin(t *testing.T) {
	choices := backupPool(t, 3).choices
	a, b, paid := choices[0], choices[1], choices[2]
	for _, mode := range []string{"byokOnly", "creditsDenied", "excluded", "foreign", "shared", "unsupported", "subset", "disabled", "overflow", "pinnedOverflow", "unrelated400"} {
		t.Run(mode, func(t *testing.T) {
			scorer := &savedKeyScorer{choices: choices}
			first := &fakeProvider{proxyResponse: func(w http.ResponseWriter) { writeOpenAISuccess(w, a.Model) }}
			second := &fakeProvider{proxyResponse: func(w http.ResponseWriter) { writeOpenAISuccess(w, b.Model) }}
			platform := &fakeProvider{}
			store := newProviderRescuePinStore()
			store.persistUpserts = true
			available := map[string]providers.Client{a.Provider: first, b.Provider: second, paid.Provider: platform}
			if mode == "unsupported" {
				delete(available, b.Provider)
			}
			clients := dispatch.NewClients(available)
			svc := proxy.WithStrategyPorts(proxy.NewService(nil, clients, nil, store, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
			const strategy router.Strategy = "test-auto"
			svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer})
			proxy.WithDeps(svc, proxy.Deps{
				BYOKOnly:                 mode != "creditsDenied",
				DeploymentKeyedProviders: map[string]struct{}{paid.Provider: {}},
				Dispatch:                 &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: mode != "disabled"}},
			})
			svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
			id := uuid.NewString()
			keys := []*auth.ExternalAPIKey{
				{ID: "first", InstallationID: id, Provider: a.Provider, Plaintext: []byte("synthetic-first")},
				{ID: "second", InstallationID: id, Provider: b.Provider, Plaintext: []byte("synthetic-second")},
			}
			ctx := router.WithStrategy(authedCtx(id), strategy)
			ctx = context.WithValue(ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{SessionID: rescuedSessionID})
			switch mode {
			case "creditsDenied":
				ctx = billing.WithWeaveCreditsDenied(ctx)
			case "excluded":
				svc.WithExcludedProvidersOverride([]string{b.Provider})
			case "shared":
				keys[1].ID = keys[0].ID
			case "foreign":
				keys[1].InstallationID = uuid.NewString()
			case "subset":
				ctx = context.WithValue(ctx, requestcontext.RequestAllowedModelsContextKey{}, proxy.RequestAllowedModels{Effective: []string{a.Model}})
			}
			ctx = credentials.WithExternalKeys(ctx, keys, nil)
			turn := func(history string) (*httptest.ResponseRecorder, error) {
				rec := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
				body := []byte(`{"model":"auto","stream":true,"messages":[` + history + `]}`)
				return rec, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			}
			history := `{"role":"user","content":"Name a tree."}`
			if mode != "overflow" && mode != "unrelated400" {
				_, err := turn(history)
				require.NoError(t, err)
				history += `,{"role":"assistant","content":"Oak."},{"role":"user","content":"And its leaves?"}`
			}
			first.proxyResponse = nil
			switch mode {
			case "overflow", "pinnedOverflow":
				first.proxyErr = overflowingProvider(`{"error":{"code":"context_length_exceeded"}}`).proxyErr
			case "unrelated400":
				first.proxyErr = overflowingProvider(`{"error":{"code":"invalid_request_error"}}`).proxyErr
			default:
				first.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
			}
			rec, err := turn(history)
			require.Empty(t, platform.proxyCreds)
			// The subset mode keeps the caller's allowlist out of the rescue
			// path (issue 3344): a route is tried when it has a client,
			// credentials and a binding, so the second key is used here.
			if mode != "byokOnly" && mode != "creditsDenied" && mode != "overflow" && mode != "unrelated400" && mode != "pinnedOverflow" && mode != "subset" {
				require.Error(t, err)
				require.Empty(t, second.proxyCreds)
				if mode == "unsupported" {
					require.Len(t, scorer.offers, 1)
				}
				return
			}
			require.NoError(t, err)
			require.Len(t, scorer.offers, 2)
			require.Equal(t, map[string]struct{}{b.Provider: {}}, scorer.offers[1])
			require.Equal(t, b.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Len(t, second.proxyCreds, 1)
			require.NotNil(t, second.proxyCreds[0])
			require.Equal(t, "second", second.proxyCreds[0].ExternalKeyID)
			require.Equal(t, keys[1].Plaintext, second.proxyCreds[0].APIKey)
		})
	}
}
