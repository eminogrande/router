package proxy_test

import (
	"context"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/breaker"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/sessionpin"
)

const (
	issue379Strategy      router.Strategy = "issue379-auto"
	issue379InstallationA                 = "00000000-0000-4000-8000-000000000379"
	issue379InstallationB                 = "00000000-0000-4000-8000-000000000380"
	issue379OrganizationA                 = "issue379-org-a"
	issue379OrganizationB                 = "issue379-org-b"
	issue379SessionA                      = "issue379-session-a"
	issue379SessionB                      = "issue379-session-b"
	issue379Body                          = `{"model":"auto","stream":true,"messages":[{"role":"user","content":"Say hi"}]}`
)

type issue379Call struct {
	Provider         string
	Model            string
	InstallationID   string
	OrganizationID   string
	SessionID        string
	CredentialSource string
	ExternalKeyID    string
	StartedAt        time.Time
	Outcome          string
}

type issue379Provider struct {
	name       string
	rec        *goldenRecorder
	clock      *goldenClock
	respond    func(context.Context, router.Decision) goldenStep
	listingErr error
	models     []string

	mu       sync.Mutex
	calls    []issue379Call
	listings int
}

func (p *issue379Provider) SupportsSubscriptions() bool { return true }

func (p *issue379Provider) Proxy(ctx context.Context, decision router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	step := p.respond(ctx, decision)
	if step.rejectBody != nil {
		if err := step.rejectBody(prep.Body); err != nil {
			step = goldenStep{err: err}
		}
	}
	if step.status != 0 || len(step.frames) > 0 {
		for k, v := range step.headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(max(step.status, http.StatusOK))
		for i, frame := range step.frames {
			_, _ = w.Write([]byte(frame))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if i == len(step.frames)-2 && step.pause > 0 {
				time.Sleep(step.pause)
			}
		}
	}
	err := step.err
	if step.cancel {
		p.rec.cancelClient()
		err = ctx.Err()
	}
	creds := credentials.CredentialsFromContext(ctx)
	call := issue379Call{
		Provider: p.name, Model: decision.Model, StartedAt: p.clock.Now(), Outcome: goldenOutcome(err),
		InstallationID: contextString(ctx, requestcontext.InstallationIDContextKey{}),
		OrganizationID: contextString(ctx, requestcontext.ExternalIDContextKey{}),
		SessionID:      requestcontext.ClientIdentityFrom(ctx).SessionID,
	}
	if creds != nil {
		call.CredentialSource, call.ExternalKeyID = creds.Source, creds.ExternalKeyID
	}
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
	p.rec.recordAttempt(goldenAttempt{
		Provider: p.name, Model: decision.Model, Endpoint: goldenEndpoint(prep.Endpoint),
		Body: goldenJSON(prep.Body), Outcome: goldenOutcome(err),
	})
	return err
}

func (p *issue379Provider) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return providers.ErrNotImplemented
}

func (p *issue379Provider) ListModels(context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.listings++
	if p.listingErr != nil {
		return nil, p.listingErr
	}
	return append([]string(nil), p.models...), nil
}

func (p *issue379Provider) snapshot() ([]issue379Call, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]issue379Call(nil), p.calls...), p.listings
}

func contextString(ctx context.Context, key any) string {
	value, _ := ctx.Value(key).(string)
	return value
}

// issue379Ranking returns every eligible route in preference order but puts
// only ranked routes in RoutingMetadata. Rescue must therefore ask the policy
// again to reach a callable route beyond the short ranking.
type issue379Ranking struct {
	choices []router.Decision
	ranked  int

	mu        sync.Mutex
	requests  []router.Request
	decisions []router.Decision
}

func (r *issue379Ranking) Route(_ context.Context, req router.Request) (router.Decision, error) {
	md := &router.RoutingMetadata{CandidateProviders: map[string]string{}, CandidateScores: map[string]float32{}}
	var selected router.Decision
	for _, d := range r.choices {
		if _, enabled := req.EnabledProviders[d.Provider]; req.EnabledProviders != nil && !enabled {
			continue
		}
		if _, excluded := req.Candidates.HardFilterViolation(d.Model); excluded || req.Candidates.AutomaticallyExcludes(d.Model) {
			continue
		}
		if selected.Model == "" {
			selected = d
		}
		if len(md.CandidateModels) < r.ranked {
			md.CandidateModels = append(md.CandidateModels, d.Model)
			md.CandidateProviders[d.Model] = d.Provider
			md.CandidateScores[d.Model] = float32(len(md.CandidateModels))
		}
	}
	r.mu.Lock()
	r.requests = append(r.requests, req)
	defer r.mu.Unlock()
	if selected.Model == "" {
		return router.Decision{}, policy.ErrNoEligibleArm
	}
	selected.Metadata = md
	r.decisions = append(r.decisions, selected)
	return selected, nil
}

func (r *issue379Ranking) snapshot() ([]router.Request, []router.Decision) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]router.Request(nil), r.requests...), append([]router.Decision(nil), r.decisions...)
}

func newIssue379Harness(t *testing.T, ranking *issue379Ranking, upstreams map[string]*issue379Provider) *goldenHarness {
	t.Helper()
	h := &goldenHarness{clock: &goldenClock{now: goldenEpoch}, rec: &goldenRecorder{calls: map[string]int{}}}
	h.telemetry = &goldenTelemetry{rec: h.rec, rows: make(chan struct{}, 64)}
	h.pins = &goldenPinStore{clock: h.clock, rec: h.rec, pins: map[string]sessionpin.Pin{}}
	clients := make(map[string]providers.Client, len(upstreams))
	available := make(map[string]struct{}, len(upstreams))
	for name, upstream := range upstreams {
		upstream.name, upstream.rec, upstream.clock = name, h.rec, h.clock
		clients[name] = upstream
		available[name] = struct{}{}
	}
	executor, err := dispatch.NewExecutor(dispatch.NewClients(clients),
		dispatch.WithAttemptSink(proxy.NewAttemptSink(h.telemetry, nil)),
		dispatch.WithClock(h.clock.Now),
		dispatch.WithSleep(h.clock.Sleep),
	)
	require.NoError(t, err)
	auxiliary := policy.DefaultRegistry().FixedCatalogTargetSet(available)
	for id := range catalog.RoutingTargetSet(available) {
		auxiliary[id] = struct{}{}
	}
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		auxiliary, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)
	rt := &goldenRouter{decisions: ranking.choices, rec: h.rec}
	h.svc = proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(rt, dispatch.NewClients(clients), nil, h.pins, false,
		providers.ProviderAnthropic, "claude-haiku-4-5", h.telemetry), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Clock: h.clock.Now, Billing: billing.NewService(&goldenBilling{rec: h.rec})}}).
		WithDeploymentKeyedProviders(available).
		WithProviderOverloaded(false, breaker.New(breaker.Defaults(), h.clock.Now)).
		WithRetrySleep(h.clock.Sleep).
		WithInferenceExecutor(executor).
		WithInferencePlans(plans).
		WithInferenceDeployment(policy.DeploymentPolicyConfig{AvailableProviders: available}).
		WithPolicyStrategy(policy.StrategySpec{Strategy: issue379Strategy, Router: ranking})
	return h
}

type issue379Turn struct {
	installationID string
	organizationID string
	sessionID      string
	advance        time.Duration
	decorate       func(context.Context) context.Context
	noTelemetry    bool
}

func issue379Serve(t *testing.T, h *goldenHarness, turn issue379Turn) goldenRequestTrace {
	t.Helper()
	return h.serve(t, ingressOpenAI, goldenRequest{body: issue379Body, advance: turn.advance, noTelemetry: turn.noTelemetry, decorateContext: func(ctx context.Context) context.Context {
		ctx = context.WithValue(ctx, requestcontext.APIKeyIDContextKey{}, turn.installationID+"-key")
		ctx = context.WithValue(ctx, requestcontext.InstallationIDContextKey{}, turn.installationID)
		ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, turn.organizationID)
		ctx = router.WithStrategy(ctx, issue379Strategy)
		ctx = requestcontext.WithClientIdentity(ctx, requestcontext.ClientIdentity{SessionID: turn.sessionID})
		if turn.decorate != nil {
			ctx = turn.decorate(ctx)
		}
		return ctx
	}})
}

func issue379Attempts(trace goldenRequestTrace) []string {
	out := make([]string, 0, len(trace.Attempts))
	for _, attempt := range trace.Attempts {
		out = append(out, attempt.Provider+"/"+attempt.Model+"/"+attempt.Outcome)
	}
	return out
}

func issue379Served(t *testing.T, trace goldenRequestTrace) goldenAttempt {
	t.Helper()
	require.NotEmpty(t, trace.Attempts)
	served := trace.Attempts[len(trace.Attempts)-1]
	require.Equal(t, "ok", served.Outcome, "attempts: %v", issue379Attempts(trace))
	return served
}

func issue379DebitModels(t *testing.T, trace goldenRequestTrace) []string {
	t.Helper()
	out := make([]string, 0, len(trace.Billing))
	for _, raw := range trace.Billing {
		debit, ok := raw.(map[string]any)
		require.True(t, ok, "billing record: %T", raw)
		model, _ := debit["RouterModel"].(string)
		out = append(out, model)
	}
	return out
}

func issue379UpstreamError(status int, body, retryAfter string) goldenStep {
	headers := http.Header{"Content-Type": {"application/json"}}
	if retryAfter != "" {
		headers.Set("Retry-After", retryAfter)
	}
	return goldenStep{err: &providers.UpstreamErrorResponse{Status: status, Headers: headers, Body: []byte(body), BodyBytes: int64(len(body))}}
}

func issue379Timeout() goldenStep {
	return goldenStep{err: &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}}
}

func issue379RoutePool(t *testing.T) []router.Decision {
	t.Helper()
	choices := []router.Decision{
		{Model: goldenCompatModel, Provider: providers.ProviderFireworks, Reason: "auto"},
		{Model: "deepseek/deepseek-v4.1-flash-1214", Provider: providers.ProviderFireworks, Reason: "auto"},
	}
	for _, d := range backupPool(t, 8).choices {
		if d.Provider == providers.ProviderFireworks || d.Provider == providers.ProviderOpenRouter || d.Model == goldenCompatModel || d.Model == choices[1].Model {
			continue
		}
		choices = append(choices, d)
		if len(choices) == 6 {
			break
		}
	}
	require.Len(t, choices, 6, "need two failed-provider routes and four independent routes")
	return choices
}

func issue379LastRouteHarness(t *testing.T, last goldenStep) (*goldenHarness, *issue379Ranking, map[string]*issue379Provider) {
	t.Helper()
	choices := issue379RoutePool(t)
	ranking := &issue379Ranking{choices: choices, ranked: 2}
	var primaryMu sync.Mutex
	primaryCalls := 0
	upstreams := map[string]*issue379Provider{
		providers.ProviderFireworks: {respond: func(context.Context, router.Decision) goldenStep {
			return issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"provider endpoint down"}}`, "")
		}},
		providers.ProviderOpenRouter: {respond: func(_ context.Context, d router.Decision) goldenStep {
			if d.Model != goldenCompatModel {
				return issue379UpstreamError(http.StatusTooManyRequests, `{"error":{"message":"alternate binding quota exhausted"}}`, "30")
			}
			primaryMu.Lock()
			defer primaryMu.Unlock()
			primaryCalls++
			if primaryCalls == 1 {
				return issue379UpstreamError(http.StatusTooManyRequests, `{"error":{"message":"retry after four seconds"}}`, "4")
			}
			return issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"still unavailable"}}`, "")
		}},
		choices[2].Provider: {respond: func(context.Context, router.Decision) goldenStep { return issue379Timeout() }},
		choices[3].Provider: {respond: func(context.Context, router.Decision) goldenStep {
			return issue379UpstreamError(http.StatusServiceUnavailable, `{"error":{"message":"five hundred"}}`, "")
		}},
		choices[4].Provider: {respond: func(context.Context, router.Decision) goldenStep {
			return issue379UpstreamError(http.StatusForbidden, `{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`, "")
		}},
		choices[5].Provider: {respond: func(context.Context, router.Decision) goldenStep { return last }},
	}
	return newIssue379Harness(t, ranking, upstreams), ranking, upstreams
}

func (p *issue379Provider) snapshotCalls() []issue379Call {
	calls, _ := p.snapshot()
	return calls
}
