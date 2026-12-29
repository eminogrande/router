package proxy_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/policyclient"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

const (
	newModelAutoStrategy       router.Strategy = "nuri"
	newModelAutoIncumbent      string          = "minimax/minimax-m4"
	newModelAutoCandidate      string          = "vendor/new-model-1017"
	newModelAutoOtherBuild     string          = "vendor/new-model-1214"
	newModelAutoProviderA      string          = "custom_oai_00000000000000000001"
	newModelAutoProviderB      string          = "custom_oai_00000000000000000002"
	newModelAutoSecretA        string          = "synthetic-new-model-key-a"
	newModelAutoSecretB        string          = "synthetic-new-model-key-b"
	newModelAutoInstallationID string          = "00000000-0000-4000-8000-000000000377"
)

var newModelAutoCredentialLabels = map[string]string{
	newModelAutoSecretA: "new_model_binding_a",
	newModelAutoSecretB: "new_model_binding_b",
}

type newModelAutoAttempt struct {
	Provider      string
	Model         string
	WireModel     string
	ExternalKeyID string
	Credential    string
	Outcome       string
	Body          any
}

type newModelAutoClient struct {
	mu       sync.Mutex
	rec      *goldenRecorder
	failures map[string]error
	attempts []newModelAutoAttempt
}

func (*newModelAutoClient) SupportsSubscriptions() bool { return true }

func (c *newModelAutoClient) Proxy(ctx context.Context, decision router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	creds := proxy.CredentialsFromContext(ctx)
	body := requestcontext.ApplyModelAlias(ctx, prep.Body, decision.Model)
	attempt := newModelAutoAttempt{
		Provider:  decision.Provider,
		Model:     decision.Model,
		WireModel: gjson.GetBytes(body, "model").String(),
		Body:      goldenJSON(body),
	}
	if creds != nil {
		attempt.ExternalKeyID = creds.ExternalKeyID
	}
	if credential := c.rec.credential(ctx); credential != nil {
		attempt.Credential = credential.Label
	}
	if creds != nil && creds.CredentialError != nil {
		attempt.Outcome = goldenOutcome(creds.CredentialError)
		c.record(attempt)
		return creds.CredentialError
	}
	if err := c.failures[decision.Provider]; err != nil {
		attempt.Outcome = goldenOutcome(err)
		c.record(attempt)
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-up","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`, attempt.WireModel)
	attempt.Outcome = "ok"
	c.record(attempt)
	return nil
}

func (*newModelAutoClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return providers.ErrNotImplemented
}

func (c *newModelAutoClient) record(attempt newModelAutoAttempt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attempts = append(c.attempts, attempt)
}

func (c *newModelAutoClient) since(index int) []newModelAutoAttempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]newModelAutoAttempt(nil), c.attempts[index:]...)
}

func (c *newModelAutoClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.attempts)
}

type newModelAutoRoute struct {
	Model    string
	Provider string
	Err      string
}

type newModelAutoRouter struct {
	inner  router.Router
	mu     sync.Mutex
	routes []newModelAutoRoute
}

func (r *newModelAutoRouter) Route(ctx context.Context, req router.Request) (router.Decision, error) {
	decision, err := r.inner.Route(ctx, req)
	route := newModelAutoRoute{Model: decision.Model, Provider: decision.Provider}
	if err != nil {
		route.Err = err.Error()
	}
	r.mu.Lock()
	r.routes = append(r.routes, route)
	r.mu.Unlock()
	return decision, err
}

func (r *newModelAutoRouter) since(index int) []newModelAutoRoute {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]newModelAutoRoute(nil), r.routes[index:]...)
}

func (r *newModelAutoRouter) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.routes)
}

type newModelAutoBridgeCandidate struct {
	RosterID     string `json:"roster_id"`
	CatalogID    string `json:"catalog_id"`
	Provider     string `json:"provider"`
	UpstreamID   string `json:"upstream_id"`
	Capabilities struct {
		Tier string `json:"tier"`
	} `json:"capabilities"`
}

type newModelAutoBridgeRequest struct {
	RequestedModel  string                        `json:"requested_model"`
	PreferredModels []string                      `json:"preferred_models"`
	Candidates      []newModelAutoBridgeCandidate `json:"candidates"`
}

type newModelAutoBridgeResponse struct {
	Model            string             `json:"model"`
	SelectedProvider string             `json:"selected_provider"`
	CandidateScores  map[string]float64 `json:"candidate_scores"`
	Timings          struct {
		RouteMS  float64 `json:"route_ms"`
		SelectMS float64 `json:"select_ms"`
		EmbedMS  float64 `json:"embed_ms"`
	} `json:"timings"`
	Debug struct {
		Difficulty float64 `json:"difficulty"`
		Domain     string  `json:"domain"`
		Quality    float64 `json:"quality_score"`
	} `json:"debug"`
}

type newModelAutoExchange struct {
	Request  newModelAutoBridgeRequest  `json:"request"`
	Response newModelAutoBridgeResponse `json:"response"`
}

type newModelAutoResult struct {
	Err       error
	Response  *httptest.ResponseRecorder
	Routes    []newModelAutoRoute
	Attempts  []newModelAutoAttempt
	Exchanges []newModelAutoExchange
	Debits    []any
	Telemetry []any
}

type newModelAutoHarness struct {
	svc        *proxy.Service
	rec        *goldenRecorder
	telemetry  *goldenTelemetry
	client     *newModelAutoClient
	router     *newModelAutoRouter
	serverURL  string
	exchangeAt int
}

type newModelAutoOptions struct {
	table        string
	models       []string
	customClient bool
	failures     map[string]error
	// dropIncumbentClient removes the only catalog client, so every route lacks one.
	dropIncumbentClient bool
}

func startNewModelAutoHarness(t *testing.T, opts newModelAutoOptions) *newModelAutoHarness {
	t.Helper()
	models := opts.models
	if len(models) == 0 {
		models = []string{newModelAutoIncumbent, newModelAutoCandidate}
	}
	serverURL := startNewModelAutoBridge(t, opts.table)
	clock := &goldenClock{now: goldenEpoch}
	rec := &goldenRecorder{calls: map[string]int{}, credentialLabels: newModelAutoCredentialLabels}
	telemetry := &goldenTelemetry{rec: rec, rows: make(chan struct{}, 64)}
	upstream := &newModelAutoClient{rec: rec, failures: opts.failures}
	clients := map[string]providers.Client{providers.ProviderMiniMax: upstream}
	if opts.dropIncumbentClient {
		delete(clients, providers.ProviderMiniMax)
	}
	if opts.customClient {
		clients[providers.CustomOpenAIAdapter] = upstream
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(clients), nil, nil, false, "", "", telemetry), hmm.ServingPorts())
	svc = proxy.WithDeps(svc, proxy.Deps{
		Telemetry:                proxy.TelemetryDeps{Clock: clock.Now, Billing: billing.NewService(&goldenBilling{rec: rec})},
		DeploymentKeyedProviders: map[string]struct{}{providers.ProviderMiniMax: {}},
	}).WithRetrySleep(clock.Sleep)

	deployed := make(map[string]struct{}, len(models))
	for _, model := range models {
		deployed[model] = struct{}{}
	}
	available := map[string]struct{}{
		providers.ProviderMiniMax: {},
		newModelAutoProviderA:     {},
		newModelAutoProviderB:     {},
	}
	resolver := policy.NewResolver(deployed, available, func(model catalog.Model) string { return model.ID }, policy.ProviderPolicy{})
	sidecarClient := policyclient.New(serverURL, &http.Client{Timeout: 5 * time.Second}, 5*time.Second)
	capabilities, err := sidecarClient.Capabilities(context.Background())
	require.NoError(t, err)
	sidecar := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: newModelAutoStrategy}, sidecarClient, resolver).WithCapabilities(capabilities)
	recording := &newModelAutoRouter{inner: sidecar}
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: newModelAutoStrategy, Router: recording, Capabilities: capabilities})
	return &newModelAutoHarness{svc: svc, rec: rec, telemetry: telemetry, client: upstream, router: recording, serverURL: serverURL}
}

func startNewModelAutoBridge(t *testing.T, table string) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	require.NoError(t, err, "the cross-layer Auto test needs the repository's Python 3 runtime")
	root, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	// ponytail: stderr feeds only the failure message, so it is a mutex-guarded buffer
	// (os/exec writes it from a goroutine) read after the process exits or fails to start.
	var stderr syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, python, filepath.Join(root, "internal", "proxy", "testdata", "new_model_auto", "scorer_bridge.py"), "--table", filepath.Join(root, "internal", "proxy", "testdata", "new_model_auto", table))
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			ready <- scanner.Text()
			return
		}
		ready <- ""
	}()
	select {
	case line := <-ready:
		fields := strings.Fields(line)
		require.Len(t, fields, 2, "scorer bridge did not start: %s", stderr.String())
		require.Equal(t, "listening", fields[0])
		return fields[1]
	case <-time.After(10 * time.Second):
		t.Fatal("scorer bridge did not start within 10s")
		return ""
	}
}

// syncBuffer is a mutex-guarded bytes.Buffer shared with os/exec's writer goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newModelAutoKeys(aliasA, aliasB string, credentialErrorA error) []*auth.ExternalAPIKey {
	return []*auth.ExternalAPIKey{
		{ID: "new-model-key-a", InstallationID: newModelAutoInstallationID, Provider: newModelAutoProviderA, Plaintext: []byte(newModelAutoSecretA),
			BaseURL: "https://binding-a.invalid/v1", ModelAliases: map[string]string{newModelAutoCandidate: aliasA}, CredentialError: credentialErrorA},
		{ID: "new-model-key-b", InstallationID: newModelAutoInstallationID, Provider: newModelAutoProviderB, Plaintext: []byte(newModelAutoSecretB),
			BaseURL: "https://binding-b.invalid/v1", ModelAliases: map[string]string{newModelAutoCandidate: aliasB}},
	}
}

func (h *newModelAutoHarness) serve(t *testing.T, prompt string, keys []*auth.ExternalAPIKey, decorators ...func(context.Context) context.Context) newModelAutoResult {
	t.Helper()
	return h.serveSurface(t, "auto", prompt, keys, false, false, decorators)
}

func (h *newModelAutoHarness) serveMessages(t *testing.T, prompt string, keys []*auth.ExternalAPIKey, decorators ...func(context.Context) context.Context) newModelAutoResult {
	t.Helper()
	return h.serveSurface(t, "auto", prompt, keys, true, false, decorators)
}

// serveResponses serves the Chat surface through a Responses writer, the Codex ingress shape.
func (h *newModelAutoHarness) serveResponses(t *testing.T, prompt string, keys []*auth.ExternalAPIKey) newModelAutoResult {
	t.Helper()
	return h.serveSurface(t, "auto", prompt, keys, false, true, nil)
}

// newModelAutoForced pins the turn to model through the force-model header.
func newModelAutoForced(model string) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context {
		return context.WithValue(ctx, newModelAutoForceHeader{}, model)
	}
}

type newModelAutoForceHeader struct{}

// serveModel requests an explicit model instead of Auto.
func (h *newModelAutoHarness) serveModel(t *testing.T, model, prompt string, keys []*auth.ExternalAPIKey, decorators ...func(context.Context) context.Context) newModelAutoResult {
	t.Helper()
	return h.serveSurface(t, model, prompt, keys, false, false, decorators)
}

func (h *newModelAutoHarness) serveSurface(t *testing.T, model, prompt string, keys []*auth.ExternalAPIKey, anthropic, responsesWriter bool, decorators []func(context.Context) context.Context) newModelAutoResult {
	t.Helper()
	requestBody := map[string]any{
		"model": model, "stream": false,
		"messages": []map[string]string{{"role": "user", "content": prompt}},
	}
	path := "/v1/chat/completions"
	if anthropic {
		requestBody["max_tokens"] = 64
		path = "/v1/messages"
	}
	body, err := json.Marshal(requestBody)
	require.NoError(t, err)
	ctx := context.WithValue(context.Background(), requestcontext.APIKeyIDContextKey{}, "new-model-auto-key")
	ctx = context.WithValue(ctx, requestcontext.InstallationIDContextKey{}, newModelAutoInstallationID)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, "new-model-auto-org")
	ctx = router.WithStrategy(ctx, newModelAutoStrategy)
	ctx = context.WithValue(ctx, credentials.ExternalAPIKeysContextKey{}, keys)
	ctx = h.rec.exposed.withLogger(ctx)
	for _, decorate := range decorators {
		ctx = decorate(ctx)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if forced, ok := ctx.Value(newModelAutoForceHeader{}).(string); ok {
		request.Header.Set(requestcontext.ForceModelHeader, forced)
	}
	response := httptest.NewRecorder()
	writer := http.ResponseWriter(response)
	if responsesWriter {
		writer = translate.NewResponsesWriter(response, "synthetic")
	}

	attemptAt, routeAt := h.client.count(), h.router.count()
	h.rec.mu.Lock()
	debitAt, telemetryAt := len(h.rec.debits), len(h.rec.telemetry)
	h.rec.mu.Unlock()

	var serveErr error
	if anthropic {
		serveErr = h.svc.ProxyMessages(ctx, body, writer, request)
	} else {
		serveErr = h.svc.ProxyOpenAIChatCompletion(ctx, body, writer, request)
	}
	if serveErr == nil {
		h.awaitTelemetry(t, telemetryAt)
	}
	h.rec.exposed.record(response, serveErr)
	exchanges := h.exchanges(t)

	h.rec.mu.Lock()
	debits := append([]any(nil), h.rec.debits[debitAt:]...)
	telemetry := append([]any(nil), h.rec.telemetry[telemetryAt:]...)
	h.rec.mu.Unlock()
	return newModelAutoResult{
		Err: serveErr, Response: response, Routes: h.router.since(routeAt), Attempts: h.client.since(attemptAt),
		Exchanges: exchanges, Debits: debits, Telemetry: telemetry,
	}
}

func (h *newModelAutoHarness) awaitTelemetry(t *testing.T, before int) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		h.rec.mu.Lock()
		have := len(h.rec.telemetry)
		h.rec.mu.Unlock()
		if have > before {
			return
		}
		select {
		case <-h.telemetry.rows:
		case <-timeout:
			t.Fatal("no telemetry row within 5s")
		}
	}
}

func (h *newModelAutoHarness) exchanges(t *testing.T) []newModelAutoExchange {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, h.serverURL+"/requests", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	var payload struct {
		Exchanges []newModelAutoExchange `json:"exchanges"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&payload))
	exchanges := append([]newModelAutoExchange(nil), payload.Exchanges[h.exchangeAt:]...)
	h.exchangeAt = len(payload.Exchanges)
	return exchanges
}

func (h *newModelAutoHarness) requireNoSecrets(t *testing.T, result newModelAutoResult) {
	t.Helper()
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	exposure := &h.rec.exposed
	exposure.mu.Lock()
	defer exposure.mu.Unlock()
	surfaces := map[string][]byte{
		"result": raw, "client": exposure.client.Bytes(), "logs": exposure.logs.Bytes(), "records": exposure.records.Bytes(),
	}
	for secret, label := range newModelAutoCredentialLabels {
		for surface, payload := range surfaces {
			require.NotContains(t, string(payload), secret, "credential %s leaked into %s", label, surface)
		}
	}
	require.False(t, exposure.unlabeled, "an attempt carried a credential the fixture never supplied")
}

func newModelAutoCandidateIDs(exchange newModelAutoExchange) []string {
	ids := make([]string, 0, len(exchange.Request.Candidates))
	for _, candidate := range exchange.Request.Candidates {
		ids = append(ids, candidate.CatalogID)
	}
	sort.Strings(ids)
	return ids
}

func newModelAutoAttemptProviders(attempts []newModelAutoAttempt) []string {
	providers := make([]string, 0, len(attempts))
	for _, attempt := range attempts {
		providers = append(providers, attempt.Provider)
	}
	return providers
}

func newModelAutoRecordField(t *testing.T, record any, field string) any {
	t.Helper()
	values, ok := record.(map[string]any)
	require.True(t, ok, "record is %T, want a projected map", record)
	value, ok := values[field]
	require.True(t, ok, "record has no %s field: %#v", field, values)
	return value
}

func newModelAutoServiceUnavailable() error {
	body := []byte(`{"error":{"message":"synthetic upstream failure"}}`)
	return &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable, Headers: http.Header{"Content-Type": {"application/json"}}, Body: body, BodyBytes: int64(len(body))}
}

func newModelAutoFixture(t *testing.T, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "new_model_auto", name))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, target))
}

func newModelAutoExcluded(models ...string) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context {
		return context.WithValue(ctx, requestcontext.InstallationExcludedModelsContextKey{}, models)
	}
}
