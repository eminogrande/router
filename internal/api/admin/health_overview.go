package admin

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/telemetry/turnrecord"
	"weave-os/router/internal/version"

	"github.com/gin-gonic/gin"
)

type HealthOverviewHandler struct {
	Auth         *auth.Service
	Policy       PolicyStatusSource
	Version      VersionDetails
	Readiness    HealthChecker
	Outcomes     turnrecord.ServingOutcomeReader
	EnvProviders []string
	Now          func() time.Time
}

const healthOutcomeWindow = 24 * time.Hour

type HealthRelease struct {
	Display           string         `json:"display"`
	CommitShort       string         `json:"commit_short"`
	BuildTime         string         `json:"build_time"`
	PolicyReleaseID   string         `json:"policy_release_id"`
	PolicySHA256      string         `json:"policy_sha256"`
	SchemaVersion     *int64         `json:"schema_version"`
	ServingSource     *ServingSource `json:"serving_source"`
	LastPolicyRefresh *string        `json:"last_policy_refresh"`
	PolicyPolling     bool           `json:"policy_polling"`
}

type HealthReadiness struct {
	Status    string `json:"status"`
	CheckedAt string `json:"checked_at"`
}

type HealthBinding struct {
	Provider   string `json:"provider"`
	UpstreamID string `json:"upstream_id"`
	Priced     bool   `json:"priced"`
	Alias      bool   `json:"alias"`
}

type HealthModel struct {
	Model       string          `json:"model"`
	Provider    string          `json:"provider"`
	Providers   []string        `json:"providers"`
	ImageInput  string          `json:"image_input"`
	ToolQuality string          `json:"tool_quality"`
	Bindings    []HealthBinding `json:"bindings"`
}

type HealthCatalog struct {
	ModelCount           int           `json:"model_count"`
	BindingCount         int           `json:"binding_count"`
	CatalogProviders     []string      `json:"catalog_providers"`
	ConnectedProviders   []string      `json:"connected_providers"`
	UnconnectedProviders []string      `json:"unconnected_providers"`
	Models               []HealthModel `json:"models"`
}

type HealthEndpoints struct {
	Configured  int            `json:"configured"`
	ByProvider  map[string]int `json:"by_provider"`
	AliasCount  int            `json:"alias_count"`
	CustomHosts int            `json:"custom_hosts"`
}

type HealthOutcomes struct {
	Status     string `json:"status"`
	From       string `json:"from"`
	To         string `json:"to"`
	Operations int64  `json:"operations"`
	Answered   int64  `json:"answered"`
	Rescued    int64  `json:"rescued"`
	Unanswered int64  `json:"unanswered"`
}

type HealthStep struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Status     string `json:"status"`
	Evidence   string `json:"evidence,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
	Command    string `json:"command,omitempty"`
	NextAction string `json:"next_action,omitempty"`
}

type HealthOverviewResponse struct {
	GeneratedAt string          `json:"generated_at"`
	Release     HealthRelease   `json:"release"`
	Readiness   HealthReadiness `json:"readiness"`
	Catalog     HealthCatalog   `json:"catalog"`
	Endpoints   HealthEndpoints `json:"endpoints"`
	Outcomes    HealthOutcomes  `json:"outcomes"`
	Steps       []HealthStep    `json:"steps"`
}

var healthRefreshSteps = []HealthStep{
	{ID: "discovery", Label: "Discovery: every connected provider's advertised models are listed", Command: "go run ./cmd/model-discovery --router-url <url> --out report.md --json findings.json", NextAction: "Run discovery against the running router and file unbound or dropped ids."},
	{ID: "normalization", Label: "Normalization: advertised ids fold into one canonical model per build", NextAction: "Review the discovery report for folds left for a person before changing the catalog."},
	{ID: "reconciliation", Label: "Reconciliation: catalog and pool match the discovery report", NextAction: "Compare the report with catalog bindings and config/nuri-models.yaml."},
	{ID: "provider-change", Label: "Provider change: new providers are typed data, not name branches", NextAction: "Follow the add-model-or-quirk skill for any provider change since the last release."},
	{ID: "pool", Label: "Pool: every served model has a config/nuri-models.yaml entry", NextAction: "Add or edit the pool entry; provider is a preference hint only."},
	{ID: "regenerate", Label: "Regenerate: prices, statusline, exports and goldens are current", Command: "go run ./cmd/genprices", NextAction: "Regenerate and commit the generated files."},
	{ID: "verify", Label: "Verify: build, tests, architecture ratchet and lifecycle tests pass", Command: "go build ./... && go test ./...", NextAction: "Run the checks on the release branch; record the result."},
	{ID: "ship", Label: "Ship: deployed release is ready and post-deploy discovery ran", NextAction: "Confirm /readyz and /v1/version after deploy, then run discovery once."},
}

func (h HealthOverviewHandler) Handle(c *gin.Context) {
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	generated := now()
	response := HealthOverviewResponse{
		GeneratedAt: generated.UTC().Format(time.RFC3339),
		Readiness:   HealthReadiness{Status: "unknown"},
		Outcomes:    HealthOutcomes{Status: "unknown"},
		Steps:       slices.Clone(healthRefreshSteps),
	}
	for i := range response.Steps {
		response.Steps[i].Status = "unknown"
	}

	response.Release = h.release(c)
	response.Readiness = h.readiness(c, generated)
	response.Catalog = catalogHealth(h.EnvProviders)
	response.Endpoints = h.endpoints(c)
	response.Outcomes = h.outcomes(c, generated)
	response.Steps[len(response.Steps)-1] = h.shipStep(response.Readiness, response.Release, generated)

	c.JSON(http.StatusOK, response)
}

func (h HealthOverviewHandler) release(c *gin.Context) HealthRelease {
	release := HealthRelease{
		Display:       version.Display(),
		CommitShort:   version.ShortCommit(),
		BuildTime:     version.BuildTime,
		ServingSource: h.Version.ServingSource,
	}
	if h.Policy != nil {
		status := h.Policy.Status()
		release.PolicyReleaseID = status.ActiveReleaseID
		release.PolicySHA256 = status.ActivePolicySHA256
		release.PolicyPolling = status.Polling
		release.LastPolicyRefresh = formatOptionalTime(&status.LastSuccessfulRefresh)
	}
	if h.Version.SchemaVersion != nil {
		if schemaVersion, err := h.Version.SchemaVersion(c.Request.Context()); err == nil {
			release.SchemaVersion = &schemaVersion
		}
	}
	return release
}

func (h HealthOverviewHandler) readiness(c *gin.Context, now time.Time) HealthReadiness {
	if h.Readiness == nil {
		return HealthReadiness{Status: "unknown"}
	}
	status := "ready"
	if err := h.Readiness.CheckHealth(c.Request.Context()); err != nil {
		observability.FromGin(c).Debug("Health overview readiness check failed", "err", err)
		status = "not_ready"
	}
	return HealthReadiness{Status: status, CheckedAt: now.UTC().Format(time.RFC3339)}
}

func imageInputLabel(value catalog.ImageInput) string {
	if value == catalog.ImageInputUnsupported {
		return "unsupported"
	}
	return "unknown"
}

func toolQualityLabel(value catalog.ToolUseQuality) string {
	if value == catalog.ToolUseLow {
		return "low"
	}
	return "unknown"
}

func catalogHealth(envProviders []string) HealthCatalog {
	connected := map[string]struct{}{}
	for _, name := range envProviders {
		connected[name] = struct{}{}
	}
	out := HealthCatalog{ConnectedProviders: slices.Clone(envProviders)}
	slices.Sort(out.ConnectedProviders)
	catalogProviders := map[string]struct{}{}
	for _, model := range catalog.Models {
		if model.ID == "" {
			continue
		}
		entry := HealthModel{
			Model: model.ID, Provider: model.PrimaryProvider(),
			ImageInput: imageInputLabel(model.ImageInput), ToolQuality: toolQualityLabel(model.ToolUseQuality),
		}
		seen := map[string]struct{}{}
		for _, binding := range model.Providers {
			catalogProviders[binding.Provider] = struct{}{}
			if _, dup := seen[binding.Provider]; dup {
				continue
			}
			seen[binding.Provider] = struct{}{}
			entry.Providers = append(entry.Providers, binding.Provider)
			entry.Bindings = append(entry.Bindings, HealthBinding{
				Provider:   binding.Provider,
				UpstreamID: binding.UpstreamID,
				Priced:     binding.Price.InputUSDPer1M > 0 || binding.Price.OutputUSDPer1M > 0,
				Alias:      binding.UpstreamID != "" && binding.UpstreamID != model.ID,
			})
		}
		out.ModelCount++
		out.BindingCount += len(entry.Bindings)
		out.Models = append(out.Models, entry)
	}
	for provider := range catalogProviders {
		out.CatalogProviders = append(out.CatalogProviders, provider)
		if _, ok := connected[provider]; !ok {
			out.UnconnectedProviders = append(out.UnconnectedProviders, provider)
		}
	}
	slices.Sort(out.CatalogProviders)
	slices.Sort(out.UnconnectedProviders)
	return out
}

func (h HealthOverviewHandler) endpoints(c *gin.Context) HealthEndpoints {
	out := HealthEndpoints{ByProvider: map[string]int{}}
	if h.Auth == nil {
		return out
	}
	installation, ok := resolveInstallation(c, h.Auth)
	if !ok {
		return out
	}
	keys, err := h.Auth.ListExternalAPIKeys(c.Request.Context(), installation.ID)
	if err != nil {
		observability.FromGin(c).Warn("Health overview could not list provider endpoints", "err", err)
		return out
	}
	for _, key := range keys {
		out.Configured++
		out.ByProvider[key.Provider]++
		out.AliasCount += len(key.ModelAliases)
		if strings.TrimSpace(key.BaseURL) != "" {
			out.CustomHosts++
		}
	}
	return out
}

func (h HealthOverviewHandler) outcomes(c *gin.Context, now time.Time) HealthOutcomes {
	to := now.UTC()
	from := to.Add(-healthOutcomeWindow)
	out := HealthOutcomes{Status: "unknown", From: from.Format(time.RFC3339), To: to.Format(time.RFC3339)}
	if h.Outcomes == nil {
		return out
	}
	out.Status = "unavailable"
	installationID := ""
	if all, id, ok := metricsScope(c); ok && !all {
		installationID = id
	} else if !ok {
		return out
	}
	result, err := h.Outcomes.ServingOutcomes(c.Request.Context(), installationID, from, to)
	if err != nil {
		observability.FromGin(c).Warn("Health overview could not read serving outcomes", "err", err)
		return out
	}
	out.Status = "ok"
	out.Operations, out.Answered, out.Rescued, out.Unanswered = result.Operations, result.Answered, result.Rescued, result.Unanswered
	return out
}

func (h HealthOverviewHandler) shipStep(readiness HealthReadiness, release HealthRelease, now time.Time) HealthStep {
	step := healthRefreshSteps[len(healthRefreshSteps)-1]
	step.Status = "unknown"
	switch {
	case readiness.Status == "unknown" || release.Display == "":
		return step
	case readiness.Status == "ready":
		step.Status = "observed"
		step.Evidence = "This process is ready and reports release " + release.Display
	default:
		step.Status = "failed"
		step.Evidence = "This process reports release " + release.Display + " but failed its readiness check"
	}
	step.ObservedAt = now.UTC().Format(time.RFC3339)
	return step
}
