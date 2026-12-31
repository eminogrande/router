package proxy_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

func withEntitlementWarnLogger(logs *bytes.Buffer) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context {
		return observability.WithLogger(ctx, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	}
}

func TestEntitlementCooldownAvoidsRepeated403AcrossSessionsAndRecoversAfterTTL(t *testing.T) {
	choices := backupPool(t, 3).choices
	var healthy atomic.Bool
	var logs bytes.Buffer
	first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
		if healthy.Load() {
			return compatOK(true, "reactivated")
		}
		return issue379UpstreamError(http.StatusForbidden,
			`{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","message":"API access denied","details":{"allowed":false,"remaining":0,"error_code":"NO_ACTIVE_PACKAGE","payg_excluded":true}}}`, "")
	}}
	second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "alternate") }}
	h := newIssue379Harness(t, &issue379Ranking{choices: choices, ranked: 2}, map[string]*issue379Provider{
		choices[0].Provider: first,
		choices[1].Provider: second,
	})

	warn := withEntitlementWarnLogger(&logs)

	// Turn 1: primary refuses with NO_ACTIVE_PACKAGE -> rescues to alternate and cools binding.
	t1 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-1", decorate: warn})
	require.Nil(t, t1.DispatchError)
	require.Equal(t, []string{
		choices[0].Provider + "/" + choices[0].Model + "/upstream_status_403",
		choices[1].Provider + "/" + choices[1].Model + "/ok",
	}, issue379Attempts(t1))
	require.Contains(t, logs.String(), "entering entitlement cooldown")
	require.Contains(t, logs.String(), "credential_source=deployment")
	require.NotContains(t, logs.String(), issue379OrganizationA)

	// Turns 2 & 3 across distinct sessions stay off the cooling binding.
	for i, sess := range []string{"sess-2", "sess-3"} {
		trace := issue379Serve(t, h, issue379Turn{
			installationID: issue379InstallationA,
			organizationID: issue379OrganizationA,
			sessionID:      sess,
			advance:        15 * time.Second,
			decorate:       warn,
		})
		require.Nil(t, trace.DispatchError, "turn %d", i+2)
		require.Equal(t, []string{choices[1].Provider + "/" + choices[1].Model + "/ok"}, issue379Attempts(trace), "turn %d", i+2)
	}
	require.Len(t, first.snapshotCalls(), 1, "cooling binding must not be retried while healthy alternate exists")

	// TTL expires and primary answers OK -> cooldown clears and primary wins again.
	healthy.Store(true)
	t4 := issue379Serve(t, h, issue379Turn{
		installationID: issue379InstallationA,
		organizationID: issue379OrganizationA,
		sessionID:      "sess-4",
		advance:        dispatch.DefaultEntitlementCooldown,
		decorate:       warn,
	})
	require.Nil(t, t4.DispatchError)
	require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, issue379Attempts(t4))
	require.Contains(t, logs.String(), "clearing entitlement cooldown")

	t5 := issue379Serve(t, h, issue379Turn{
		installationID: issue379InstallationA,
		organizationID: issue379OrganizationA,
		sessionID:      "sess-5",
		advance:        time.Second,
		decorate:       warn,
	})
	require.Nil(t, t5.DispatchError)
	require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, issue379Attempts(t5))
	require.Len(t, first.snapshotCalls(), 3)
}

func TestEntitlementCooldownClearsEarlyOnHealthyResponse(t *testing.T) {
	choices := backupPool(t, 3).choices
	var healthy atomic.Bool
	var logs bytes.Buffer
	first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
		if healthy.Load() {
			return compatOK(true, "recovered early")
		}
		return issue379UpstreamError(http.StatusForbidden,
			`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`, "")
	}}
	second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "alternate") }}
	h := newIssue379Harness(t, &issue379Ranking{choices: choices, ranked: 2}, map[string]*issue379Provider{
		choices[0].Provider: first,
		choices[1].Provider: second,
	})
	warn := withEntitlementWarnLogger(&logs)

	// Enter cooldown on Turn 1.
	t1 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-1", decorate: warn})
	require.Nil(t, t1.DispatchError)
	require.Len(t, first.snapshotCalls(), 1)

	// Before TTL expires, a subset allowlist restricted to choices[0]'s model still reaches choices[0];
	// once choices[0] succeeds, cooldown clears early (healthy_response).
	healthy.Store(true)
	t2 := issue379Serve(t, h, issue379Turn{
		installationID: issue379InstallationA,
		organizationID: issue379OrganizationA,
		sessionID:      "sess-forced",
		advance:        10 * time.Second,
		decorate: func(ctx context.Context) context.Context {
			ctx = warn(ctx)
			return context.WithValue(ctx, requestcontext.InstallationAllowedModelsContextKey{}, []string{choices[0].Model})
		},
	})
	require.Nil(t, t2.DispatchError)
	require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, issue379Attempts(t2))
	require.Contains(t, logs.String(), "clearing entitlement cooldown")
	require.Contains(t, logs.String(), "reason=healthy_response")

	// Next unconstrained Auto turn (+1s, still < 5m TTL) picks primary immediately.
	t3 := issue379Serve(t, h, issue379Turn{
		installationID: issue379InstallationA,
		organizationID: issue379OrganizationA,
		sessionID:      "sess-after-clear",
		advance:        time.Second,
		decorate:       warn,
	})
	require.Nil(t, t3.DispatchError)
	require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, issue379Attempts(t3))
	require.Len(t, first.snapshotCalls(), 3)
}

func TestEntitlementCooldownIsolatesCodeFastSecondKeyBinding(t *testing.T) {
	primaryOpenAI := newSecondKeyUpstreamWithBody(t, http.StatusForbidden,
		`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`)
	secondOpenAI := newSecondKeyUpstream(t, providers.FamilyOpenAICompat, 0)
	clients := map[string]providers.Client{
		providers.ProviderCodeFastUnlimitedOpenAI:  secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI, primaryOpenAI, "sk-cf-secret-primary"),
		providers.ProviderCodeFastUnlimitedOpenAI2: secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI2, secondOpenAI, "sk-cf-secret-secondary"),
	}
	keyed := map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:  {},
		providers.ProviderCodeFastUnlimitedOpenAI2: {},
	}
	svc, ctx, repo, _ := newSecondKeyService(t, clients, keyed)
	var logs bytes.Buffer
	ctx = withEntitlementWarnLogger(&logs)(ctx)

	rec1 := secondKeyRequest(t, svc, ctx)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, rec1.Header().Get(requestcontext.HeaderRouterProvider))
	require.EqualValues(t, 1, primaryOpenAI.hits.Load())
	require.EqualValues(t, 1, secondOpenAI.hits.Load())

	// Second turn skips cooling primary key and goes straight to CODEFAST_API_KEY_2.
	rec2 := secondKeyRequest(t, svc, ctx)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, rec2.Header().Get(requestcontext.HeaderRouterProvider))
	require.EqualValues(t, 1, primaryOpenAI.hits.Load(), "primary CODEFAST_API_KEY binding must cool down across turns")
	require.EqualValues(t, 2, secondOpenAI.hits.Load(), "sibling CODEFAST_API_KEY_2 must remain uncooled and serve directly")

	repo.mu.Lock()
	require.Len(t, repo.debits, 2)
	repo.mu.Unlock()
	require.Contains(t, logs.String(), "entering entitlement cooldown")
	require.NotContains(t, logs.String(), "sk-cf-secret-primary")
	require.NotContains(t, logs.String(), "sk-cf-secret-secondary")
}

func TestEntitlementCooldownIsolatesCustomerBYOKAndDeploymentBindings(t *testing.T) {
	const model = goldenCompatModel
	var mu sync.Mutex
	var fireworksAuths []string
	var openrouterAuths []string

	fwServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		authHeader := r.Header.Get("Authorization")
		mu.Lock()
		fireworksAuths = append(fireworksAuths, authHeader)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if authHeader == "Bearer sk-deploy-fw" || authHeader == "Bearer sk-byok-tenant-b" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`)
			return
		}
		writeOpenAISuccess(w, model)
	}))
	t.Cleanup(fwServer.Close)

	orServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		openrouterAuths = append(openrouterAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		writeOpenAISuccess(w, model)
	}))
	t.Cleanup(orServer.Close)

	const strategy router.Strategy = "entitlement-isolation-test"
	primary := router.Decision{Provider: providers.ProviderFireworks, Model: model, Reason: "auto"}
	alternate := router.Decision{Provider: providers.ProviderOpenRouter, Model: model, Reason: "auto"}

	clients := map[string]providers.Client{
		providers.ProviderFireworks:  openaicompat.NewClient("sk-deploy-fw", fwServer.URL),
		providers.ProviderOpenRouter: openaicompat.NewClient("sk-deploy-or", orServer.URL),
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(clients), nil, newFakePinStore(), false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
	svc = proxy.WithDeps(svc, proxy.Deps{
		DeploymentKeyedProviders: map[string]struct{}{
			providers.ProviderFireworks:  {},
			providers.ProviderOpenRouter: {},
		},
		Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(&capturingBillingRepo{})},
	}).WithRetrySleep(noRetrySleep).WithPolicyStrategy(policy.StrategySpec{
		Strategy: strategy,
		Router:   &channelPicker{first: primary, second: alternate},
	})

	var logs bytes.Buffer
	call := func(instID, orgID string, keys []*auth.ExternalAPIKey) *httptest.ResponseRecorder {
		ctx := router.WithStrategy(authedCtx(instID), strategy)
		ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, orgID)
		ctx = withEntitlementWarnLogger(&logs)(ctx)
		if len(keys) > 0 {
			ctx = credentials.WithExternalKeys(ctx, keys, nil)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(`{"model":"auto","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Say ok."}]}`)
		require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec
	}

	const instDeploy = "11111111-1111-1111-1111-111111111111"
	const instA = "22222222-2222-2222-2222-222222222222"
	const instB = "33333333-3333-3333-3333-333333333333"
	keysA := []*auth.ExternalAPIKey{
		{ID: "ext-key-a-fw", InstallationID: instA, Provider: providers.ProviderFireworks, Plaintext: []byte("sk-byok-tenant-a")},
		{ID: "ext-key-a-or", InstallationID: instA, Provider: providers.ProviderOpenRouter, Plaintext: []byte("sk-byok-tenant-a-or")},
	}
	keysB := []*auth.ExternalAPIKey{
		{ID: "ext-key-b-fw", InstallationID: instB, Provider: providers.ProviderFireworks, Plaintext: []byte("sk-byok-tenant-b")},
		{ID: "ext-key-b-or", InstallationID: instB, Provider: providers.ProviderOpenRouter, Plaintext: []byte("sk-byok-tenant-b-or")},
	}

	// 1. Deployment hits 403 -> cooled for subsequent deployment turns.
	require.Equal(t, providers.ProviderOpenRouter, call(instDeploy, "org-deploy", nil).Header().Get(requestcontext.HeaderRouterProvider))
	require.Equal(t, providers.ProviderOpenRouter, call(instDeploy, "org-deploy", nil).Header().Get(requestcontext.HeaderRouterProvider))

	// 2. Customer A BYOK is NOT cooled by deployment's 403 and succeeds on Fireworks.
	require.Equal(t, providers.ProviderFireworks, call(instA, "org-a", keysA).Header().Get(requestcontext.HeaderRouterProvider))

	// 3. Customer B BYOK hits 403 -> cools Customer B only; next turn skips Fireworks.
	require.Equal(t, providers.ProviderOpenRouter, call(instB, "org-b", keysB).Header().Get(requestcontext.HeaderRouterProvider))
	require.Equal(t, providers.ProviderOpenRouter, call(instB, "org-b", keysB).Header().Get(requestcontext.HeaderRouterProvider))

	// 4. Customer A BYOK still uses Fireworks unaffected.
	require.Equal(t, providers.ProviderFireworks, call(instA, "org-a", keysA).Header().Get(requestcontext.HeaderRouterProvider))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{
		"Bearer sk-deploy-fw",
		"Bearer sk-byok-tenant-a",
		"Bearer sk-byok-tenant-b",
		"Bearer sk-byok-tenant-a",
	}, fireworksAuths)
	assert.Equal(t, []string{
		"Bearer sk-deploy-or",
		"Bearer sk-deploy-or",
		"Bearer sk-byok-tenant-b-or",
		"Bearer sk-byok-tenant-b-or",
	}, openrouterAuths)

	logText := logs.String()
	assert.Contains(t, logText, "credential_source=deployment")
	assert.Contains(t, logText, "credential_source=byok")
	for _, secret := range []string{"sk-deploy-fw", "sk-deploy-or", "sk-byok-tenant-a", "sk-byok-tenant-b", "ext-key-a-fw", "ext-key-b-fw", instDeploy, instA, instB, "org-deploy", "org-a", "org-b"} {
		assert.NotContains(t, logText, secret)
	}
}

func TestEntitlementCooldownReadmitsCoolingRouteWhenUncooledFails(t *testing.T) {
	choices := backupPool(t, 3).choices
	var primaryOK, secondDown atomic.Bool
	first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
		if primaryOK.Load() {
			return compatOK(true, "cooling route rescued turn")
		}
		return issue379UpstreamError(http.StatusForbidden,
			`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`, "")
	}}
	second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
		if secondDown.Load() {
			return issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"down"}}`, "")
		}
		return compatOK(true, "alternate")
	}}
	h := newIssue379Harness(t, &issue379Ranking{choices: choices[:2], ranked: 2}, map[string]*issue379Provider{
		choices[0].Provider: first,
		choices[1].Provider: second,
	})

	t1 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-1"})
	require.Nil(t, t1.DispatchError)
	require.Equal(t, choices[1].Provider, issue379Served(t, t1).Provider)

	// Turn 2: uncooled alternate fails 503; walk readmits cooling primary cleanly and rescues.
	secondDown.Store(true)
	primaryOK.Store(true)
	t2 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-2", advance: time.Second})
	require.Nil(t, t2.DispatchError)
	attempts := issue379Attempts(t2)
	require.Equal(t, choices[0].Provider+"/"+choices[0].Model+"/ok", attempts[len(attempts)-1])
	require.Equal(t, choices[1].Provider+"/"+choices[1].Model+"/upstream_status_503", attempts[0])
	require.Equal(t, choices[0].Provider, issue379Served(t, t2).Provider)
}

func TestEntitlementCooldownCallsSubsetRestrictedCoolingRoute(t *testing.T) {
	choices := backupPool(t, 3).choices
	var healthy atomic.Bool
	first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
		if healthy.Load() {
			return compatOK(true, "allowlist served")
		}
		return issue379UpstreamError(http.StatusForbidden,
			`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`, "")
	}}
	second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "alternate") }}
	h := newIssue379Harness(t, &issue379Ranking{choices: choices[:2], ranked: 2}, map[string]*issue379Provider{
		choices[0].Provider: first,
		choices[1].Provider: second,
	})

	t1 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-sub-1"})
	require.Nil(t, t1.DispatchError)
	require.Equal(t, choices[1].Provider, issue379Served(t, t1).Provider)

	healthy.Store(true)
	t2 := issue379Serve(t, h, issue379Turn{
		installationID: issue379InstallationA,
		organizationID: issue379OrganizationA,
		sessionID:      "sess-sub-2",
		advance:        time.Second,
		decorate: func(ctx context.Context) context.Context {
			return context.WithValue(ctx, requestcontext.InstallationAllowedModelsContextKey{}, []string{choices[0].Model})
		},
	})
	require.Nil(t, t2.DispatchError)
	require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, issue379Attempts(t2))
}

func TestEntitlementCooldownNeverDropsSoleRemainingProvider(t *testing.T) {
	choices := backupPool(t, 3).choices[:1]
	var healthy atomic.Bool
	sole := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
		if healthy.Load() {
			return compatOK(true, "sole healthy")
		}
		return issue379UpstreamError(http.StatusForbidden,
			`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`, "")
	}}
	h := newIssue379Harness(t, &issue379Ranking{choices: choices, ranked: 1}, map[string]*issue379Provider{
		choices[0].Provider: sole,
	})

	t1 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-sole-1"})
	require.NotNil(t, t1.DispatchError)

	healthy.Store(true)
	t2 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-sole-2", advance: time.Second})
	require.Nil(t, t2.DispatchError)
	require.Equal(t, []string{choices[0].Provider + "/" + choices[0].Model + "/ok"}, issue379Attempts(t2))
}

func TestEntitlementCooldownDemotesForceModelBindingBeforeRescue(t *testing.T) {
	var key2Down atomic.Bool
	primary := newSecondKeyUpstreamWithBody(t, http.StatusForbidden,
		`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`)
	secondary := newSecondKeyUpstreamWithHandler(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		if key2Down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"down"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chat_2","object":"chat.completion","model":"qwen4-max","choices":[{"index":0,"message":{"role":"assistant","content":"ok-2"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	})
	clients := map[string]providers.Client{
		providers.ProviderCodeFastUnlimitedOpenAI:  secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI, primary, "sk-k1"),
		providers.ProviderCodeFastUnlimitedOpenAI2: secondKeyClient(providers.ProviderCodeFastUnlimitedOpenAI2, secondary, "sk-k2"),
	}
	keyed := map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:  {},
		providers.ProviderCodeFastUnlimitedOpenAI2: {},
	}
	svc, ctx, _, _ := newSecondKeyService(t, clients, keyed)

	sendForced := func() (*httptest.ResponseRecorder, error) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(`{"model":"qwen/qwen4-max","max_tokens":64,"messages":[{"role":"user","content":"Hi."}]}`)
		err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
		return rec, err
	}

	// Turn 1: primary returns 403 -> failover to OpenAI2 -> primary cools.
	rec1, err := sendForced()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, rec1.Header().Get(requestcontext.HeaderRouterProvider))
	require.EqualValues(t, 1, primary.hits.Load())
	require.EqualValues(t, 1, secondary.hits.Load())

	// Turn 2: OpenAI2 is ordered BEFORE cooling primary, so primary is NOT called again.
	rec2, err := sendForced()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, rec2.Header().Get(requestcontext.HeaderRouterProvider))
	require.EqualValues(t, 1, primary.hits.Load())
	require.EqualValues(t, 2, secondary.hits.Load())

	// Turn 3: OpenAI2 fails 503 -> cooling primary is STILL attempted as last-resort fallback.
	key2Down.Store(true)
	_, _ = sendForced()
	require.EqualValues(t, 2, primary.hits.Load(), "never-stop rescue walk must still reach cooling binding when uncooled binding fails")
}

func TestEntitlementCooldownIgnoresNonEntitlementFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "402 insufficient credits", status: http.StatusPaymentRequired, body: `{"error":{"code":"insufficient_credits","message":"insufficient credits"}}`},
		{name: "401 invalid api key", status: http.StatusUnauthorized, body: `{"error":{"code":"invalid_api_key","message":"bad key"}}`},
		{name: "429 quota", status: http.StatusTooManyRequests, body: `{"error":{"type":"insufficient_quota","message":"quota"}}`},
		{name: "503 unavailable", status: http.StatusServiceUnavailable, body: `{"error":{"message":"unavailable"}}`},
		{name: "403 MODEL_NOT_INCLUDED", status: http.StatusForbidden, body: `{"type":"error","error":{"type":"permission_error","code":"MODEL_NOT_INCLUDED","message":"The model is not included in this package."}}`},
		{name: "403 API_KEY_NOT_FOUND", status: http.StatusForbidden, body: `{"success":false,"error":{"code":"API_KEY_NOT_FOUND","message":"API key not found"}}`},
		{name: "403 invalid_api_key", status: http.StatusForbidden, body: `{"error":{"type":"permission_error","code":"invalid_api_key","message":"invalid"}}`},
		{name: "403 generic permission denied", status: http.StatusForbidden, body: `{"success":false,"error":{"message":"Permission denied"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			choices := backupPool(t, 3).choices
			var logs bytes.Buffer
			warn := withEntitlementWarnLogger(&logs)
			first := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep {
				return issue379UpstreamError(tc.status, tc.body, "")
			}}
			second := &issue379Provider{respond: func(context.Context, router.Decision) goldenStep { return compatOK(true, "alternate") }}
			h := newIssue379Harness(t, &issue379Ranking{choices: choices, ranked: 2}, map[string]*issue379Provider{
				choices[0].Provider: first,
				choices[1].Provider: second,
			})

			t1 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-1", decorate: warn})
			require.Nil(t, t1.DispatchError)
			require.Equal(t, choices[1].Provider, issue379Served(t, t1).Provider)

			t2 := issue379Serve(t, h, issue379Turn{installationID: issue379InstallationA, organizationID: issue379OrganizationA, sessionID: "sess-2", advance: time.Second, decorate: warn})
			require.Nil(t, t2.DispatchError)
			require.Len(t, first.snapshotCalls(), 2, "non-entitlement failure %s must not enter entitlement cooldown", tc.name)
			assert.NotContains(t, logs.String(), "entering entitlement cooldown")
		})
	}
}

func newSecondKeyUpstreamWithBody(t *testing.T, status int, body string) *secondKeyUpstream {
	t.Helper()
	return newSecondKeyUpstreamWithHandler(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

func newSecondKeyUpstreamWithHandler(t *testing.T, respond func(http.ResponseWriter)) *secondKeyUpstream {
	t.Helper()
	u := &secondKeyUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		u.hits.Add(1)
		u.mu.Lock()
		u.auths = append(u.auths, r.Header.Get("Authorization"))
		u.keys = append(u.keys, r.Header.Get("X-Api-Key"))
		u.mu.Unlock()
		respond(w)
	}))
	t.Cleanup(u.server.Close)
	return u
}
