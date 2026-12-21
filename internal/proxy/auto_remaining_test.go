package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	"weave-os/router/internal/router/policy"
)

type shortRanking struct {
	choices   []router.Decision
	messages  bool
	allRanked bool
}

func (s shortRanking) Route(_ context.Context, req router.Request) (router.Decision, error) {
	md := &router.RoutingMetadata{CandidateProviders: map[string]string{}}
	var selected router.Decision
	for _, d := range s.choices {
		if _, enabled := req.EnabledProviders[d.Provider]; !enabled {
			continue
		}
		if _, excluded := req.Candidates.HardFilterViolation(d.Model); excluded || req.Candidates.AutomaticallyExcludes(d.Model) {
			continue
		}
		if selected.Model == "" {
			selected = d
		}
		md.CandidateModels = append(md.CandidateModels, d.Model)
		md.CandidateProviders[d.Model] = d.Provider
		if len(md.CandidateModels) == 2 && !s.allRanked {
			break
		}
	}
	if selected.Model == "" {
		return router.Decision{}, policy.ErrNoEligibleArm
	}
	selected.Metadata = md
	return selected, nil
}

func (s shortRanking) turn(ctx context.Context, stubs []*fakeProvider, model string) (*httptest.ResponseRecorder, []billing.DebitParams, error) {
	const strategy router.Strategy = "test-auto"
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	for i, d := range s.choices {
		clients[d.Provider] = stubs[i]
		keyed[d.Provider] = struct{}{}
	}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(makeProxyService(router.Decision{}, clients), proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Telemetry:                proxy.TelemetryDeps{Billing: billing.NewService(repo)},
	}).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: s})
	ctx = router.WithStrategy(ctx, strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	rec := httptest.NewRecorder()
	if s.messages {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
		body := []byte(`{"model":"` + model + `","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`)
		err := svc.ProxyMessages(ctx, body, rec, req)
		return rec, repo.recordedDebits(), err
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(`{"model":"` + model + `","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
	return rec, repo.recordedDebits(), err
}

func TestAutoChatShortRanking(t *testing.T) {
	testAutoShortRanking(t, false, "data: [DONE]")
}

func TestAutoMessagesShortRanking(t *testing.T) {
	testAutoShortRanking(t, true, "event: message_stop")
}

func testAutoShortRanking(t *testing.T, messages bool, terminal string) {
	t.Helper()
	choices := newBackupScorer(t).choices
	for _, mode := range []string{"third serves", "upstream then forbidden", "package required", "html gateway", "model access", "key rejected", "access code", "model policy", "caller permission", "caller code", "plain policy", "html policy", "html caller", "plain caller", "saved", "excluded", "all down", "cancelled", "committed", "policy denied", "content policy", "unconfirmed rejection"} {
		t.Run(mode, func(t *testing.T) {
			s := shortRanking{choices: choices, messages: messages, allRanked: mode == "content policy"}
			id := uuid.NewString()
			ctx, cancel := context.WithTimeout(authedCtx(id), 5*time.Second)
			defer cancel()
			busy := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
			a := &fakeProvider{proxyErr: busy}
			b := &fakeProvider{proxyErr: busy}
			c := scriptedStream([]string{openAIChatSSE(s.choices[2].Model)})
			switch mode {
			case "upstream then forbidden":
				a.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"upstream request failed"}}`)}
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{}`)}
			case "package required":
				a.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"type":"error","error":{"type":"permission_error","message":"An active package is required for this address."}}`)}
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","message":"An active subscription is required."}}`)}
			case "html gateway":
				a.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`<!doctype html><html><title>Access denied</title></html>`)}
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`<HTML><body>Permission denied</body></HTML>`)}
			case "model access":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","message":"This API key does not have access to this model"}}`)}
			case "key rejected":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","code":"invalid_api_key"}}`)}
			case "access code":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","code":"MODEL_ACCESS_DENIED"}}`)}
			case "model policy":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","code":"model_access_denied","message":"content policy violation"}}`)}
			case "caller code":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"code":"caller_access_denied","message":"The caller does not have access to the account that owns this model."}}`)}
			case "html policy":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`<html>Access denied by policy</html>`)}
			case "html caller":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`<html>Permission denied for caller</html>`)}
			case "plain policy":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte("Access denied by policy")}
			case "plain caller":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte("Permission denied for caller")}
			case "caller permission":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(`{"error":{"type":"permission_error","message":"Permission denied"}}`)}
			case "saved":
				var keys []*auth.ExternalAPIKey
				for _, d := range s.choices {
					keys = append(keys, &auth.ExternalAPIKey{ID: uuid.NewString(), InstallationID: id, Provider: d.Provider, Plaintext: []byte("synthetic")})
				}
				ctx = credentials.WithExternalKeys(ctx, keys, nil)
			case "excluded":
				ctx = context.WithValue(ctx, requestcontext.RequestAllowedModelsContextKey{}, proxy.RequestAllowedModels{Effective: []string{s.choices[0].Model, s.choices[1].Model}})
			case "all down":
				c = &fakeProvider{proxyErr: busy}
			case "cancelled":
				b.proxyResponse = func(http.ResponseWriter) { cancel() }
			case "committed":
				b.proxyResponse = func(w http.ResponseWriter) { writeOpenAISuccess(w, s.choices[1].Model) }
			case "policy denied":
				b.proxyErr = dispatch.ErrAuthorizationDenied
			case "content policy":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusBadRequest, Body: []byte(`{"error":{"message":"content policy violation"}}`)}
			case "unconfirmed rejection":
				b.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusUnauthorized}
			}
			rec, debits, err := s.turn(ctx, []*fakeProvider{a, b, c}, router.ModelAutomaticAlias)
			require.Len(t, a.proxyBodies, 1)
			switch mode {
			case "third serves", "upstream then forbidden", "package required", "html gateway", "model access", "key rejected", "access code", "saved", "content policy", "model policy", "caller permission", "caller code", "plain policy", "html policy", "html caller", "plain caller", "unconfirmed rejection", "excluded":
				require.NoError(t, err)
				require.Len(t, b.proxyBodies, 1)
				require.Len(t, c.proxyBodies, 1)
				if mode == "saved" {
					require.NotNil(t, c.proxyCreds[0])
					require.Equal(t, requestcontext.SourceBYOK, c.proxyCreds[0].Source)
				}
				if messages {
					require.Contains(t, string(c.proxyBodies[0]), "lookup")
				}
				require.Equal(t, 1, strings.Count(rec.Body.String(), terminal))
				require.Len(t, debits, 1)
				require.Equal(t, s.choices[2].Model, debits[0].RouterModel)
			case "all down":
				require.Error(t, err)
				require.NotEmpty(t, c.proxyBodies)
				require.LessOrEqual(t, len(c.proxyBodies), 1+dispatch.MaxSameBindingRetries)
				require.Empty(t, debits)
			default:
				require.Empty(t, c.proxyBodies)
			}
		})
	}
}

func TestAutoChatProviderKeyFailure(t *testing.T) {
	testAutoProviderKeyFailure(t, false, "data: [DONE]")
}

func TestAutoMessagesProviderKeyFailure(t *testing.T) {
	testAutoProviderKeyFailure(t, true, "event: message_stop")
}

func testAutoProviderKeyFailure(t *testing.T, messages bool, terminal string) {
	t.Helper()
	s := shortRanking{choices: newBackupScorer(t).choices[:2], messages: messages}
	for _, mode := range []string{"saved", "deployment", "unconfirmed", "message only", "policy", "shared key", "mixed funding", "explicit", "caller", "oauth", "committed"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.NewString()
			ctx := authedCtx(id)
			model := router.ModelAutomaticAlias
			keyError := &providers.UpstreamErrorResponse{Status: http.StatusUnauthorized, Body: []byte(`{"error":{"type":"invalid_request_error","code":"invalid_api_key"}}`)}
			a := &fakeProvider{proxyErr: keyError}
			b := scriptedStream([]string{openAIChatSSE(s.choices[1].Model)})
			keys := []*auth.ExternalAPIKey{
				{ID: "a", InstallationID: id, Provider: s.choices[0].Provider, Plaintext: []byte("synthetic-first")},
				{ID: "b", InstallationID: id, Provider: s.choices[1].Provider, Plaintext: []byte("synthetic-second")},
			}
			switch mode {
			case "deployment":
				keys = nil
			case "unconfirmed":
				keyError.Body = nil
			case "message only":
				keyError.Body = []byte(`{"error":{"message":"invalid_api_key"}}`)
			case "policy":
				keyError.Body = []byte(`{"error":{"code":"policy_denied"}}`)
			case "shared key":
				keys[1].ID = keys[0].ID
			case "mixed funding":
				keys = keys[:1]
			case "explicit":
				model = s.choices[0].Model
			case "committed":
				a.proxyResponse = func(w http.ResponseWriter) { writeOpenAISuccess(w, s.choices[0].Model) }
			case "caller", "oauth":
				keys = nil
				ctx = requestcontext.WithCredentials(ctx, &requestcontext.Credentials{Source: requestcontext.SourceClient, OAuth: mode == "oauth", APIKey: []byte("synthetic-caller")})
			}
			if len(keys) > 0 {
				ctx = credentials.WithExternalKeys(ctx, keys, nil)
			}
			rec, debits, err := s.turn(ctx, []*fakeProvider{a, b}, model)
			if mode != "saved" && mode != "deployment" && mode != "mixed funding" && mode != "unconfirmed" && mode != "message only" && mode != "policy" && mode != "explicit" && mode != "shared key" {
				require.Empty(t, b.proxyBodies)
				return
			}
			require.NoError(t, err)
			require.Len(t, a.proxyBodies, 1)
			require.Len(t, b.proxyBodies, 1, "a key refused on one provider no longer hides the route sharing it")
			require.Len(t, b.proxyCreds, 1)
			switch mode {
			case "saved", "shared key":
				require.NotNil(t, b.proxyCreds[0])
				require.Equal(t, keys[1].ID, b.proxyCreds[0].ExternalKeyID)
			case "mixed funding":
				require.Nil(t, b.proxyCreds[0], "the route after a refused caller key must run on the router's own credentials")
			}
			require.Equal(t, 1, strings.Count(rec.Body.String(), terminal))
			require.NotContains(t, rec.Body.String(), "invalid_api_key")
			require.Len(t, debits, 1)
			require.Equal(t, s.choices[1].Model, debits[0].RouterModel)
		})
	}
}
