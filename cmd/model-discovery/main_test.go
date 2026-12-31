package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/githubissues"
	"weave-os/router/internal/modeldiscovery"
	"weave-os/router/internal/providers"
)

func envLookup(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func listedProvider(name string, models ...providers.ModelListEntry) admin.ModelDiscoveryProvider {
	return admin.ModelDiscoveryProvider{Provider: name, Status: admin.ModelDiscoveryStatusListed, Models: models}
}

func routerStub(t *testing.T, response admin.ModelDiscoveryResponse, gotToken *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotToken != nil {
			*gotToken = r.Header.Get("X-Weave-Internal-Token")
		}
		if r.URL.Path != modelDiscoveryAPI {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestProviderResultsComparesAdvertisedListWithCatalog(t *testing.T) {
	bindings := modeldiscovery.CatalogBindings(providers.ProviderOpenAI)
	require.GreaterOrEqual(t, len(bindings), 2)
	known, dropped := bindings[0], bindings[len(bindings)-1]

	response := admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		listedProvider(providers.ProviderOpenAI,
			providers.ModelListEntry{ID: known.UpstreamID},
			providers.ModelListEntry{ID: "vendor/new-model", InputUSDPer1M: 0.3, OutputUSDPer1M: 1.2, Priced: true},
		),
	}}

	results, err := providerResults(response, nil)

	require.NoError(t, err)
	require.Len(t, results, 1)
	result := results[0]
	require.Equal(t, outcomeListed, result.outcome)
	assert.Equal(t, 2, result.findings.Advertised)
	require.Len(t, result.findings.Known, 1)
	assert.Equal(t, known.ModelID, result.findings.Known[0].ModelID)
	require.Len(t, result.findings.Unbound, 1)
	assert.Equal(t, "vendor/new-model", result.findings.Unbound[0].Offered.ID)
	assert.True(t, result.findings.Unbound[0].Offered.Priced)
	assert.InDelta(t, 0.3, result.findings.Unbound[0].Offered.InputUSDPer1M, 1e-9)
	assert.Contains(t, modelIDs(result.findings.Dropped), dropped.ModelID)
}

func TestProviderResultsMapsUnsupportedAndFailed(t *testing.T) {
	response := admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		{Provider: "google", Status: admin.ModelDiscoveryStatusUnsupported, ErrorClass: "unsupported"},
		{Provider: "minimax", Status: admin.ModelDiscoveryStatusFailed, ErrorClass: "upstream_status", StatusCode: 401},
	}}

	results, err := providerResults(response, nil)

	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.Equal(t, "google", results[0].name)
	assert.Equal(t, outcomeUnsupported, results[0].outcome)
	assert.Equal(t, "unsupported", results[0].detail)
	assert.Equal(t, "minimax", results[1].name)
	assert.Equal(t, outcomeFailed, results[1].outcome)
	assert.Equal(t, "upstream_status, status 401", results[1].detail)
}

func TestProviderResultsNarrowsToRequestedProviders(t *testing.T) {
	response := admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		listedProvider("minimax"),
		listedProvider("openrouter"),
	}}

	results, err := providerResults(response, []string{"openrouter"})
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "openrouter", results[0].name)

	_, err = providerResults(response, []string{"fireworks"})
	require.EqualError(t, err, "fireworks is not configured on the router")
}

func modelIDs(bindings []modeldiscovery.Binding) []string {
	ids := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		ids = append(ids, binding.ModelID)
	}
	return ids
}

func TestRenderReportShowsTheThreeSets(t *testing.T) {
	results := []providerResult{{
		name:    "minimax",
		outcome: outcomeListed,
		findings: modeldiscovery.Findings{
			Provider:   "minimax",
			Advertised: 3,
			Known:      []modeldiscovery.Binding{{ModelID: "minimax/m2", UpstreamID: "minimax/m2"}},
			Unbound: []modeldiscovery.Unbound{{
				Offered:        modeldiscovery.Offered{ID: "minimax/m4", Priced: true, InputUSDPer1M: 0.8, OutputUSDPer1M: 3.1},
				NearestModelID: "minimax/m2",
			}},
			Dropped: []modeldiscovery.Binding{{ModelID: "minimax/m3", UpstreamID: "minimax/m3", Tier: "mid"}},
		},
	}}

	report := renderReport(time.Date(2026, 12, 22, 4, 40, 0, 0, time.UTC), results)

	for _, want := range []string{
		"# Model discovery — 2026-12-22T04:40:00Z",
		"## minimax",
		"Advertised: 3",
		"### Offered without a binding",
		"`minimax/m4`",
		"`minimax/m2`",
		"0.8000",
		"### Bound but no longer offered",
		"### Known and offered",
	} {
		assert.Contains(t, report, want)
	}
}

func TestRenderReportNamesUnsupportedAndFailed(t *testing.T) {
	results := []providerResult{
		{name: "google", outcome: outcomeUnsupported, detail: "unsupported"},
		{name: "minimax", outcome: outcomeFailed, detail: "transport"},
	}

	report := renderReport(time.Now(), results)

	assert.Contains(t, report, "the provider does not publish a model list (unsupported)")
	assert.Contains(t, report, "Listing failed: transport")
}

func TestRenderUnboundIssueCarriesTheWorkerFacts(t *testing.T) {
	results := []providerResult{{
		name:    "minimax",
		outcome: outcomeListed,
		findings: modeldiscovery.Findings{
			Unbound: []modeldiscovery.Unbound{{
				Offered:        modeldiscovery.Offered{ID: "minimax/m4", Priced: true, InputUSDPer1M: 0.8, OutputUSDPer1M: 3.1},
				NearestModelID: "minimax/m2",
			}},
		},
	}}

	body := renderUnboundIssue(results)

	for _, want := range []string{
		"minimax",
		"`minimax/m4`",
		"`minimax/m2`",
		"0.8000",
		"3.1000",
		"Refs #276, #80, #278",
	} {
		assert.Contains(t, body, want)
	}
}

func TestRenderDroppedIssueListsTheDecisionFacts(t *testing.T) {
	results := []providerResult{{
		name:    "minimax",
		outcome: outcomeListed,
		findings: modeldiscovery.Findings{
			Dropped: []modeldiscovery.Binding{{ModelID: "minimax/m3", UpstreamID: "minimax/m3-old", Tier: "mid", OtherProviders: []string{"openrouter"}}},
		},
	}}

	body := renderDroppedIssue(results)

	for _, want := range []string{"minimax", "`minimax/m3`", "`minimax/m3-old`", "mid", "`openrouter`"} {
		assert.Contains(t, body, want)
	}
}

func TestEmptyFindingsRenderNoIssues(t *testing.T) {
	results := []providerResult{{name: "minimax", outcome: outcomeListed}}

	assert.Empty(t, renderUnboundIssue(results))
	assert.Empty(t, renderDroppedIssue(results))
}

func TestSyncFindingsUpdatesInsteadOfFilingTwice(t *testing.T) {
	store := newFakeIssueStore()
	results := []providerResult{{
		name:    "minimax",
		outcome: outcomeListed,
		findings: modeldiscovery.Findings{
			Unbound: []modeldiscovery.Unbound{{Offered: modeldiscovery.Offered{ID: "minimax/m4"}}},
		},
	}}

	first, err := syncFindings(context.Background(), store, results)
	require.NoError(t, err)
	assert.Equal(t, syncSummary{created: 1}, first)
	assert.Len(t, store.issues, 1)

	second, err := syncFindings(context.Background(), store, results)
	require.NoError(t, err)
	assert.Equal(t, syncSummary{}, second)
	assert.Len(t, store.issues, 1)

	results[0].findings.Unbound = append(results[0].findings.Unbound, modeldiscovery.Unbound{Offered: modeldiscovery.Offered{ID: "minimax/m5"}})
	third, err := syncFindings(context.Background(), store, results)
	require.NoError(t, err)
	assert.Equal(t, syncSummary{updated: 1}, third)
	assert.Len(t, store.issues, 1)
}

func TestSyncFindingsClosesAnEmptySetAndRefilesOnlyOnChange(t *testing.T) {
	store := newFakeIssueStore()
	unbound := []providerResult{{
		name:    "minimax",
		outcome: outcomeListed,
		findings: modeldiscovery.Findings{
			Unbound: []modeldiscovery.Unbound{{Offered: modeldiscovery.Offered{ID: "minimax/m4"}}},
		},
	}}
	_, err := syncFindings(context.Background(), store, unbound)
	require.NoError(t, err)

	empty := []providerResult{{name: "minimax", outcome: outcomeListed}}
	closed, err := syncFindings(context.Background(), store, empty)
	require.NoError(t, err)
	assert.Equal(t, syncSummary{closed: 1}, closed)
	require.Len(t, store.issues, 1)
	assert.Equal(t, "closed", store.issues[0].State)
	assert.Contains(t, store.issues[0].Body, autoClosedMarker)

	unchanged, err := syncFindings(context.Background(), store, empty)
	require.NoError(t, err)
	assert.Equal(t, syncSummary{}, unchanged)

	refiled, err := syncFindings(context.Background(), store, unbound)
	require.NoError(t, err)
	assert.Equal(t, syncSummary{created: 1}, refiled)
	assert.Len(t, store.issues, 2)
}

func TestDiscoverFilesIssuesOnceAndRerunsQuietly(t *testing.T) {
	var gotToken string
	router := routerStub(t, admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		listedProvider(providers.ProviderOpenAI,
			providers.ModelListEntry{ID: "vendor/brand-new", InputUSDPer1M: 0.3, OutputUSDPer1M: 1.2, Priced: true},
		),
	}}, &gotToken)
	github := newGitHubStub(t)

	opts := options{
		out:       "-",
		routerURL: router.URL,
		repo:      github.repo,
		apiBase:   github.server.URL,
		token:     "test-token",
		now:       time.Date(2026, 12, 22, 4, 40, 0, 0, time.UTC),
		getenv:    envLookup(map[string]string{internalTokenEnv: "router-token"}),
	}

	var stdout, stderr bytes.Buffer
	require.NoError(t, discover(context.Background(), opts, &stdout, &stderr))
	assert.Equal(t, "router-token", gotToken)
	assert.Contains(t, stdout.String(), "vendor/brand-new")
	assert.Contains(t, stderr.String(), "issues: created=2 updated=0 closed=0")
	assert.Len(t, github.issues, 2)

	stdout.Reset()
	stderr.Reset()
	require.NoError(t, discover(context.Background(), opts, &stdout, &stderr))
	assert.Contains(t, stderr.String(), "issues: created=0 updated=0 closed=0")
	assert.Len(t, github.issues, 2)
}

func TestDiscoverFailsWhenAProviderListingFails(t *testing.T) {
	router := routerStub(t, admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		{Provider: "minimax", Status: admin.ModelDiscoveryStatusFailed, ErrorClass: "transport"},
	}}, nil)

	opts := options{out: "-", routerURL: router.URL, getenv: envLookup(map[string]string{internalTokenEnv: "router-token"})}

	err := discover(context.Background(), opts, &bytes.Buffer{}, &bytes.Buffer{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "provider listing failed")
	assert.Contains(t, err.Error(), "minimax")
}

func TestDiscoverRequiresTheRouterToken(t *testing.T) {
	opts := options{out: "-", routerURL: "http://127.0.0.1:1", getenv: envLookup(nil)}

	err := discover(context.Background(), opts, &bytes.Buffer{}, &bytes.Buffer{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), internalTokenEnv)
}

type fakeIssueStore struct {
	issues []githubissues.Issue
	next   int
}

func newFakeIssueStore() *fakeIssueStore {
	return &fakeIssueStore{next: 1}
}

func (store *fakeIssueStore) SearchByTitle(_ context.Context, _ string) ([]githubissues.Issue, error) {
	return append([]githubissues.Issue(nil), store.issues...), nil
}

func (store *fakeIssueStore) Create(_ context.Context, title, body string, labels ...string) error {
	store.issues = append(store.issues, githubissues.Issue{Number: store.next, Title: title, State: "open", Body: body})
	store.next++
	return nil
}

func (store *fakeIssueStore) UpdateBody(_ context.Context, number int, body string) error {
	for index := range store.issues {
		if store.issues[index].Number == number {
			store.issues[index].Body = body
		}
	}
	return nil
}

func (store *fakeIssueStore) Close(_ context.Context, number int, body string) error {
	for index := range store.issues {
		if store.issues[index].Number == number {
			store.issues[index].State = "closed"
			store.issues[index].Body = body
		}
	}
	return nil
}

type githubStub struct {
	server *httptest.Server
	repo   string
	issues []githubissues.Issue
	labels []any
}

func newGitHubStub(t *testing.T) *githubStub {
	t.Helper()
	stub := &githubStub{repo: "owner/repo"}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/search/issues":
			items := make([]map[string]any, 0, len(stub.issues))
			for _, issue := range stub.issues {
				items = append(items, map[string]any{"number": issue.Number, "title": issue.Title, "state": issue.State, "body": issue.Body})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+stub.repo+"/issues":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			title, _ := payload["title"].(string)
			body, _ := payload["body"].(string)
			stub.issues = append(stub.issues, githubissues.Issue{
				Number: len(stub.issues) + 1, Title: title, State: "open", Body: body,
			})
			stub.labels = append(stub.labels, payload["labels"])
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/"+stub.repo+"/issues/"):
			var payload map[string]string
			_ = json.NewDecoder(r.Body).Decode(&payload)
			number := 0
			_, _ = fmt.Sscanf(r.URL.Path, "/repos/"+stub.repo+"/issues/%d", &number)
			for index := range stub.issues {
				if stub.issues[index].Number != number {
					continue
				}
				if body, ok := payload["body"]; ok {
					stub.issues[index].Body = body
				}
				if state, ok := payload["state"]; ok {
					stub.issues[index].State = state
				}
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

var _ issueStore = (*fakeIssueStore)(nil)

func TestSafeRouterEndpointRefusesClearTextToARemoteHost(t *testing.T) {
	loopback, err := safeRouterEndpoint("http://127.0.0.1:8080")
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:8080/internal/v1/model-discovery", loopback)

	remote, err := safeRouterEndpoint("https://router.example.test")
	require.NoError(t, err)
	assert.Equal(t, "https://router.example.test/internal/v1/model-discovery", remote)

	_, err = safeRouterEndpoint("http://router.example.test")
	require.EqualError(t, err, "the router URL must be loopback over http or any host over https, so the internal token is never sent in clear text")
}

func TestDiscoverWritesTheFindingsJSON(t *testing.T) {
	router := routerStub(t, admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		listedProvider(providers.ProviderOpenAI,
			providers.ModelListEntry{ID: "vendor/brand-new", InputUSDPer1M: 0.3, OutputUSDPer1M: 1.2, Priced: true},
		),
		{Provider: "google", Status: admin.ModelDiscoveryStatusUnsupported, ErrorClass: "unsupported"},
	}}, nil)
	path := filepath.Join(t.TempDir(), "findings.json")
	opts := options{
		out:       "-",
		jsonPath:  path,
		routerURL: router.URL,
		now:       time.Date(2026, 12, 22, 4, 40, 0, 0, time.UTC),
		getenv:    envLookup(map[string]string{internalTokenEnv: "router-token"}),
	}

	require.NoError(t, discover(context.Background(), opts, &bytes.Buffer{}, &bytes.Buffer{}))

	payload, err := os.ReadFile(path)
	require.NoError(t, err)
	var document findingsDocument
	require.NoError(t, json.Unmarshal(payload, &document))
	assert.Equal(t, findingsSchema, document.SchemaVersion)
	assert.Equal(t, "2026-12-22T04:40:00Z", document.GeneratedAt)
	require.Len(t, document.Providers, 2)
	assert.Equal(t, "unsupported", document.Providers[0].Status)
	assert.Equal(t, "listed", document.Providers[1].Status)
	require.Len(t, document.Providers[1].Unbound, 1)
	assert.Equal(t, "vendor/brand-new", document.Providers[1].Unbound[0].ID)
	assert.True(t, document.Providers[1].Unbound[0].Priced)
	assert.InDelta(t, 0.3, document.Providers[1].Unbound[0].InputUSDPer1M, 1e-9)
}

func TestCatalogJSONWritesTheCatalogWithoutARouter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")

	require.NoError(t, run([]string{"--catalog-json", path}, envLookup(nil), &bytes.Buffer{}, &bytes.Buffer{}))

	payload, err := os.ReadFile(path)
	require.NoError(t, err)
	var document catalogDocument
	require.NoError(t, json.Unmarshal(payload, &document))
	assert.Equal(t, catalogSchema, document.SchemaVersion)
	require.NotEmpty(t, document.Models)
	bound := 0
	for _, model := range document.Models {
		assert.NotEmpty(t, model.ID)
		for _, binding := range model.Bindings {
			assert.NotEmpty(t, binding.Provider)
			assert.NotEmpty(t, binding.UpstreamID)
			bound++
		}
	}
	assert.Positive(t, bound)
}

func TestDiscoverWritesNoFindingsFileWithoutTheFlag(t *testing.T) {
	router := routerStub(t, admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		listedProvider(providers.ProviderOpenAI),
	}}, nil)
	opts := options{
		out:       "-",
		routerURL: router.URL,
		now:       time.Now(),
		getenv:    envLookup(map[string]string{internalTokenEnv: "router-token"}),
	}

	require.NoError(t, discover(context.Background(), opts, &bytes.Buffer{}, &bytes.Buffer{}))
}

func TestFiledIssuesCarryTheModelDiscoveryLabel(t *testing.T) {
	router := routerStub(t, admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		listedProvider(providers.ProviderOpenAI,
			providers.ModelListEntry{ID: "vendor/brand-new"},
		),
	}}, nil)
	github := newGitHubStub(t)
	opts := options{
		out:       "-",
		routerURL: router.URL,
		repo:      github.repo,
		apiBase:   github.server.URL,
		token:     "test-token",
		now:       time.Now(),
		getenv:    envLookup(map[string]string{internalTokenEnv: "router-token"}),
	}

	require.NoError(t, discover(context.Background(), opts, &bytes.Buffer{}, &bytes.Buffer{}))

	require.NotEmpty(t, github.labels)
	for _, labels := range github.labels {
		assert.Equal(t, []any{"model-discovery"}, labels)
	}
}

// Issue #571: a 403 on a pinned per-API listing reaches the findings file and
// the report with its allowlisted machine code only, so an operator can tell an
// entitlement refusal from a listing method the surface does not serve.
func TestFailedListingCarriesAllowlistedUpstreamCodeIntoFindingsAndReport(t *testing.T) {
	router := routerStub(t, admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		{Provider: providers.ProviderCodeFastPAYGOpenAI, Status: admin.ModelDiscoveryStatusFailed, ErrorClass: "upstream_status", StatusCode: http.StatusForbidden, UpstreamCode: "no_active_package"},
		{Provider: providers.ProviderCodeFastPAYGAnthropic, Status: admin.ModelDiscoveryStatusFailed, ErrorClass: "upstream_status", StatusCode: http.StatusForbidden, UpstreamCode: "forbidden"},
	}}, nil)
	path := filepath.Join(t.TempDir(), "findings.json")
	var report bytes.Buffer

	// A failed listing is still reported as a failure exit; the message carries
	// the allowlisted code and nothing else from the upstream body.
	err := discover(context.Background(), options{
		out:       "-",
		jsonPath:  path,
		routerURL: router.URL,
		repo:      "",
		getenv:    envLookup(map[string]string{internalTokenEnv: "router-token"}),
	}, &report, &bytes.Buffer{})
	require.EqualError(t, err, "provider listing failed: codefast_payg_anthropic: upstream_status, status 403, upstream code forbidden; codefast_payg_openai: upstream_status, status 403, upstream code no_active_package")

	payload, err := os.ReadFile(path)
	require.NoError(t, err)
	var document findingsDocument
	require.NoError(t, json.Unmarshal(payload, &document))
	require.Len(t, document.Providers, 2)
	assert.Equal(t, "failed", document.Providers[0].Status)
	assert.Equal(t, "upstream_status", document.Providers[0].ErrorClass)
	// Findings keep the router's sorted provider order: anthropic, then openai.
	assert.Equal(t, http.StatusForbidden, document.Providers[0].StatusCode)
	assert.Equal(t, "forbidden", document.Providers[0].UpstreamCode)
	assert.Equal(t, http.StatusForbidden, document.Providers[1].StatusCode)
	assert.Equal(t, "no_active_package", document.Providers[1].UpstreamCode)
	assert.Contains(t, report.String(), "Listing failed: upstream_status, status 403, upstream code no_active_package")
	assert.Contains(t, report.String(), "Listing failed: upstream_status, status 403, upstream code forbidden")
	assert.NotContains(t, report.String(), "upstream code \n")
}

func TestFailedListingWithoutACodeOmitsTheField(t *testing.T) {
	results, err := providerResults(admin.ModelDiscoveryResponse{Providers: []admin.ModelDiscoveryProvider{
		{Provider: "minimax", Status: admin.ModelDiscoveryStatusFailed, ErrorClass: "upstream_status", StatusCode: http.StatusUnauthorized},
	}}, nil)
	require.NoError(t, err)
	assert.Equal(t, "upstream_status, status 401", results[0].detail)
}
