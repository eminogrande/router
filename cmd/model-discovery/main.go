package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/githubissues"
	"weave-os/router/internal/modeldiscovery"
)

const (
	defaultRepo       = "eminogrande/router"
	defaultAPIBase    = "https://api.github.com"
	defaultRouterURL  = "http://127.0.0.1:8080"
	runTimeout        = 12 * time.Minute
	internalTokenEnv  = "ROUTER_INTERNAL_SERVICE_TOKEN"
	modelDiscoveryAPI = "/internal/v1/model-discovery"
	findingsSchema    = "nuri-model-discovery-findings-v1"
)

type options struct {
	out         string
	jsonPath    string
	catalogJSON string
	imageCount  int
	routerURL   string
	providers   []string
	repo        string
	apiBase     string
	token       string
	now         time.Time
	getenv      func(string) string
}

type outcome int

const (
	outcomeListed outcome = iota
	outcomeUnsupported
	outcomeFailed
)

func (o outcome) String() string {
	switch o {
	case outcomeListed:
		return "listed"
	case outcomeUnsupported:
		return "unsupported"
	case outcomeFailed:
		return "failed"
	default:
		return "unknown"
	}
}

type providerResult struct {
	name         string
	outcome      outcome
	detail       string
	errorClass   string
	statusCode   int
	upstreamCode string
	findings     modeldiscovery.Findings
}

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "model-discovery:", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	opts, err := parseOptions(args, getenv)
	if err != nil {
		return err
	}
	if opts.catalogJSON != "" {
		return writeCatalogJSON(opts.catalogJSON, opts.imageCount)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	return discover(ctx, opts, stdout, stderr)
}

func parseOptions(args []string, getenv func(string) string) (options, error) {
	flags := flag.NewFlagSet("model-discovery", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	out := flags.String("out", "-", "report path, - for stdout")
	jsonPath := flags.String("json", "", "findings JSON path; empty writes no findings file")
	catalogJSON := flags.String("catalog-json", "", "write the checkout's catalog as JSON to this path and exit; no router call")
	var imageCount int
	flags.Func("check-images", "check a positive image count against offline catalog limits", func(raw string) error {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return errors.New("--check-images requires a positive image count")
		}
		imageCount = n
		return nil
	})
	routerURL := flags.String("router-url", defaultRouterURL, "base URL of the running router that owns the provider credentials")
	providersFlag := flags.String("providers", "", "comma-separated providers to check; empty checks every configured provider")
	repo := flags.String("github-repo", defaultRepo, "owner/name for issue filing; empty disables")
	apiBase := flags.String("github-api", defaultAPIBase, "GitHub API base URL")
	tokenStdin := flags.Bool("github-token-stdin", false, "read the GitHub token from stdin")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		return options{}, errors.New("unexpected positional arguments")
	}
	if imageCount > 0 && strings.TrimSpace(*catalogJSON) == "" {
		return options{}, errors.New("--check-images requires --catalog-json")
	}
	token := getenv("GITHUB_TOKEN")
	if *tokenStdin {
		payload, err := io.ReadAll(os.Stdin)
		if err != nil {
			return options{}, fmt.Errorf("read token from stdin: %w", err)
		}
		token = strings.TrimSpace(string(payload))
	}
	return options{
		out:         *out,
		jsonPath:    strings.TrimSpace(*jsonPath),
		catalogJSON: strings.TrimSpace(*catalogJSON),
		imageCount:  imageCount,
		routerURL:   strings.TrimRight(strings.TrimSpace(*routerURL), "/"),
		providers:   splitProviders(*providersFlag),
		repo:        strings.TrimSpace(*repo),
		apiBase:     *apiBase,
		token:       strings.TrimSpace(token),
		now:         time.Now().UTC(),
		getenv:      getenv,
	}, nil
}

func splitProviders(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func discover(ctx context.Context, opts options, stdout, stderr io.Writer) error {
	response, err := fetchModelDiscovery(ctx, opts)
	if err != nil {
		return err
	}
	results, err := providerResults(response, opts.providers)
	if err != nil {
		return err
	}
	reportErr := writeReport(opts.out, renderReport(opts.now, results), stdout)
	findingsErr := writeFindings(opts.jsonPath, opts.now, results)
	syncErr := syncIssues(ctx, opts, results, stderr)
	_, _ = fmt.Fprintln(stderr, summaryLine(results))
	return errors.Join(reportErr, findingsErr, syncErr, providerFailures(results))
}

func fetchModelDiscovery(ctx context.Context, opts options) (admin.ModelDiscoveryResponse, error) {
	token := strings.TrimSpace(opts.getenv(internalTokenEnv))
	if token == "" {
		return admin.ModelDiscoveryResponse{}, fmt.Errorf("%s is not set: the router owns the provider credentials and authenticates this check", internalTokenEnv)
	}
	endpoint, err := safeRouterEndpoint(opts.routerURL)
	if err != nil {
		return admin.ModelDiscoveryResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return admin.ModelDiscoveryResponse{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Weave-Internal-Token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return admin.ModelDiscoveryResponse{}, fmt.Errorf("ask the router for advertised models: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return admin.ModelDiscoveryResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return admin.ModelDiscoveryResponse{}, fmt.Errorf("ask the router for advertised models: status %d", resp.StatusCode)
	}
	var response admin.ModelDiscoveryResponse
	if err := json.Unmarshal(payload, &response); err != nil {
		return admin.ModelDiscoveryResponse{}, fmt.Errorf("decode model discovery response: %w", err)
	}
	return response, nil
}

func safeRouterEndpoint(routerURL string) (string, error) {
	parsed, err := url.Parse(routerURL + modelDiscoveryAPI)
	if err != nil {
		return "", fmt.Errorf("router URL is invalid: %w", err)
	}
	host := parsed.Hostname()
	loopback := host == "localhost" || host == "::1" || net.ParseIP(host).IsLoopback()
	if parsed.Scheme == "https" || (parsed.Scheme == "http" && loopback) {
		return parsed.String(), nil
	}
	return "", errors.New("the router URL must be loopback over http or any host over https, so the internal token is never sent in clear text")
}

func providerResults(response admin.ModelDiscoveryResponse, requested []string) ([]providerResult, error) {
	byName := make(map[string]admin.ModelDiscoveryProvider, len(response.Providers))
	for _, provider := range response.Providers {
		byName[provider.Provider] = provider
	}
	names := make([]string, 0, len(response.Providers))
	if len(requested) == 0 {
		for name := range byName {
			names = append(names, name)
		}
		sort.Strings(names)
	} else {
		for _, name := range requested {
			if _, ok := byName[name]; !ok {
				return nil, fmt.Errorf("%s is not configured on the router", name)
			}
			names = append(names, name)
		}
	}
	results := make([]providerResult, 0, len(names))
	for _, name := range names {
		results = append(results, newProviderResult(byName[name]))
	}
	return results, nil
}

func newProviderResult(provider admin.ModelDiscoveryProvider) providerResult {
	result := providerResult{name: provider.Provider, outcome: outcomeFailed, detail: describe(provider), errorClass: provider.ErrorClass, statusCode: provider.StatusCode, upstreamCode: provider.UpstreamCode}
	switch provider.Status {
	case admin.ModelDiscoveryStatusListed:
		result.outcome = outcomeListed
		result.detail = ""
		offered := make([]modeldiscovery.Offered, 0, len(provider.Models))
		for _, model := range provider.Models {
			offered = append(offered, modeldiscovery.Offered{
				ID:             model.ID,
				InputUSDPer1M:  model.InputUSDPer1M,
				OutputUSDPer1M: model.OutputUSDPer1M,
				Priced:         model.Priced,
			})
		}
		result.findings = modeldiscovery.Compare(provider.Provider, offered, modeldiscovery.CatalogBindings(provider.Provider))
	case admin.ModelDiscoveryStatusUnsupported:
		result.outcome = outcomeUnsupported
	}
	return result
}

func describe(provider admin.ModelDiscoveryProvider) string {
	parts := make([]string, 0, 2)
	if provider.ErrorClass != "" {
		parts = append(parts, provider.ErrorClass)
	}
	if provider.StatusCode != 0 {
		parts = append(parts, fmt.Sprintf("status %d", provider.StatusCode))
	}
	if provider.UpstreamCode != "" {
		parts = append(parts, "upstream code "+provider.UpstreamCode)
	}
	if len(parts) == 0 {
		return "no detail"
	}
	return strings.Join(parts, ", ")
}

func providerFailures(results []providerResult) error {
	var failures []string
	for _, result := range results {
		if result.outcome != outcomeFailed {
			continue
		}
		failures = append(failures, fmt.Sprintf("%s: %s", result.name, result.detail))
	}
	if len(failures) == 0 {
		return nil
	}
	return fmt.Errorf("provider listing failed: %s", strings.Join(failures, "; "))
}

func writeReport(path, report string, stdout io.Writer) error {
	if path == "" || path == "-" {
		_, err := io.WriteString(stdout, report)
		return err
	}
	return os.WriteFile(path, []byte(report), 0o600)
}

func syncIssues(ctx context.Context, opts options, results []providerResult, stderr io.Writer) error {
	switch {
	case opts.repo == "":
		_, _ = fmt.Fprintln(stderr, "issues: skipped (no GitHub repository configured)")
		return nil
	case opts.token == "":
		_, _ = fmt.Fprintln(stderr, "issues: skipped (no GitHub token)")
		return nil
	}
	store := githubissues.NewClient(opts.repo, opts.apiBase, opts.token)
	summary, err := syncFindings(ctx, store, results)
	_, _ = fmt.Fprintf(stderr, "issues: created=%d updated=%d closed=%d\n", summary.created, summary.updated, summary.closed)
	return err
}

func summaryLine(results []providerResult) string {
	var listed, unsupported, failed int
	var advertised, known, unbound, dropped int
	for _, result := range results {
		switch result.outcome {
		case outcomeListed:
			listed++
		case outcomeUnsupported:
			unsupported++
		case outcomeFailed:
			failed++
		}
		advertised += result.findings.Advertised
		known += len(result.findings.Known)
		unbound += len(result.findings.Unbound)
		dropped += len(result.findings.Dropped)
	}
	return fmt.Sprintf("providers: listed=%d unsupported=%d failed=%d; models: advertised=%d known=%d unbound=%d dropped=%d",
		listed, unsupported, failed, advertised, known, unbound, dropped)
}
