package admin

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/server/middleware"
	"weave-os/router/internal/telemetry/turnrecord"
	"weave-os/router/internal/version"

	"github.com/gin-gonic/gin"
)

type HealthOverviewHandler struct {
	Auth                *auth.Service
	Policy              PolicyStatusSource
	Version             VersionDetails
	Readiness           HealthChecker
	Outcomes            turnrecord.ServingOutcomeReader
	Checklist           catalog.RefreshChecklistReader
	ConfiguredProviders []string
	Now                 func() time.Time
}

const (
	healthOutcomeWindow       = 24 * time.Hour
	HealthStepStatusUnknown   = "unknown"
	healthPoolRevisionUnknown = "unknown"
	healthStepRunbookURL      = "docs/NURI-REFRESH-CHECKLIST.md#steps-and-their-producers"
)

type HealthRelease struct {
	Display                string         `json:"display"`
	CommitShort            string         `json:"commit_short"`
	BuildTime              string         `json:"build_time"`
	ServingPolicyReleaseID string         `json:"serving_policy_release_id"`
	ServingPolicySHA256    string         `json:"serving_policy_sha256"`
	SchemaVersion          *int64         `json:"schema_version"`
	ServingSource          *ServingSource `json:"serving_source"`
	LastPolicyRefresh      *string        `json:"last_policy_refresh"`
	PolicyPolling          bool           `json:"policy_polling"`
	PoolRevision           string         `json:"pool_revision"`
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
	Configured bool   `json:"configured"`
	Plan       string `json:"plan"`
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
	ModelCount            int           `json:"model_count"`
	BindingCount          int           `json:"binding_count"`
	CatalogProviders      []string      `json:"catalog_providers"`
	ConfiguredProviders   []string      `json:"configured_providers"`
	UnconfiguredProviders []string      `json:"unconfigured_providers"`
	Models                []HealthModel `json:"models"`
}

type HealthEndpoints struct {
	Status      string         `json:"status"`
	Configured  int            `json:"configured"`
	ByProvider  map[string]int `json:"by_provider"`
	AliasCount  int            `json:"alias_count"`
	CustomHosts int            `json:"custom_hosts"`
}

type HealthOutcomeBreakdown struct {
	Recorded           int64 `json:"recorded"`
	Answered           int64 `json:"answered"`
	Rescued            int64 `json:"rescued"`
	ConfirmedExhausted int64 `json:"confirmed_exhausted"`
	Cancelled          int64 `json:"cancelled"`
	PredispatchFailed  int64 `json:"predispatch_failed"`
	Incomplete         int64 `json:"incomplete"`
}

type HealthServedProvider struct {
	Provider string `json:"provider"`
	Requests int64  `json:"requests"`
}

type HealthServedByProvider struct {
	SampleSize int64                  `json:"sample_size"`
	Providers  []HealthServedProvider `json:"providers"`
}

type HealthOutcomes struct {
	Status              string                  `json:"status"`
	From                string                  `json:"from"`
	To                  string                  `json:"to"`
	RecordedOperations  int64                   `json:"recorded_operations"`
	Answered            int64                   `json:"answered"`
	Rescued             int64                   `json:"rescued"`
	Unanswered          int64                   `json:"unanswered"`
	UserRequests        HealthOutcomeBreakdown  `json:"user_requests"`
	AncillaryOperations HealthOutcomeBreakdown  `json:"ancillary_operations"`
	ServedByProvider    *HealthServedByProvider `json:"served_by_provider,omitempty"`
}

type HealthStep struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Status     string   `json:"status"`
	State      string   `json:"state"`
	Reason     string   `json:"reason,omitempty"`
	AgeHours   *float64 `json:"age_hours"`
	NextAction string   `json:"next_action,omitempty"`
	RunbookURL string   `json:"runbook_url,omitempty"`
}

type HealthOverviewResponse struct {
	GeneratedAt      string                 `json:"generated_at"`
	SnapshotTime     string                 `json:"snapshot_time"`
	Release          HealthRelease          `json:"release"`
	Readiness        HealthReadiness        `json:"readiness"`
	Catalog          HealthCatalog          `json:"catalog"`
	Endpoints        HealthEndpoints        `json:"endpoints"`
	Outcomes         HealthOutcomes         `json:"outcomes"`
	RefreshChecklist HealthRefreshChecklist `json:"refresh_checklist"`
	Steps            []HealthStep           `json:"steps"`
}

var healthRefreshSteps = []HealthStep{
	{
		ID:         "discover",
		Label:      "Discovery: every configured provider's advertised models are listed",
		NextAction: "Discovery contacts the running router to list provider models. Pass findings.json to the checklist as --discover.",
	},
	{
		ID:         "normalize",
		Label:      "Normalize: advertised ids fold into one canonical model per build",
		NextAction: "Prepare deployment-endpoints.txt independently from deployment configuration, one endpoint key per line, no secrets. Run in the matching checkout and keep coverage.json local. Review needs_review, unpriced and unknown_listing offers.",
	},
	{
		ID:         "reconcile",
		Label:      "Reconcile: catalog and model pool match the discovery report",
		NextAction: "Run scripts/nuri_model_lifecycle.py only in a disposable checkout. It writes the catalog and pool. Use --findings findings.json --catalog catalog.json and redirect stdout to lifecycle.json. Resolve every left_for_a_person decision before passing lifecycle.json as --reconcile.",
	},
	{
		ID:         "probe",
		Label:      "Probe: every deployment binding answered as the requested wire id",
		NextAction: "Collect per-binding samples with the separate collector (#382), run nuri_binding_probe.py with --samples, and pass its JSON as --probe; a dry-run plan never proves coverage.",
	},
	{
		ID:         "benchmark",
		Label:      "Benchmark: measured quality with promotion proof",
		NextAction: "Operator-triggered weekly evaluation; pass its JSON report as --benchmark. A dry run never passes.",
	},
	{
		ID:         "simulate",
		Label:      "Simulate: router replay of the frozen holdout",
		NextAction: "Replay the frozen holdout against the router and pass the JSON report as --simulate.",
	},
	{
		ID:         "compare",
		Label:      "Compare: candidate beats current and baseline inside the latency budget",
		NextAction: "Pass a metrics JSON with current, baseline and candidate to --compare; the promotion gate fails closed.",
	},
	{
		ID:         "publish",
		Label:      "Publish: a dated, non-dry-run release record exists",
		NextAction: "After a release, pass its release record as --publish; a dry run or plan never passes.",
	},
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
	}
	checklist, checklistEvidence := h.refreshChecklist(c)
	response.RefreshChecklist = checklist
	response.SnapshotTime = healthSnapshotTime(checklist)
	response.Steps = healthStepViews(checklistEvidence)
	response.Release = h.release(c)
	response.Readiness = h.readiness(c, generated)
	response.Endpoints = h.endpoints(c)
	configured := append([]string{}, h.ConfiguredProviders...)
	if response.Endpoints.Status == "ok" {
		for provider := range response.Endpoints.ByProvider {
			configured = append(configured, provider)
		}
	}
	response.Catalog = catalogHealth(configured)
	response.Outcomes = h.outcomes(c, generated)
	c.JSON(http.StatusOK, response)
}

func (h HealthOverviewHandler) release(c *gin.Context) HealthRelease {
	release := HealthRelease{
		Display:       version.Display(),
		CommitShort:   version.ShortCommit(),
		BuildTime:     version.BuildTime,
		ServingSource: h.Version.ServingSource,
		PoolRevision:  healthPoolRevisionUnknown,
	}
	if h.Policy != nil {
		status := h.Policy.Status()
		release.ServingPolicyReleaseID = status.ActiveReleaseID
		release.ServingPolicySHA256 = status.ActivePolicySHA256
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

func healthOutcomeBreakdown(value turnrecord.OutcomeBreakdown) HealthOutcomeBreakdown {
	return HealthOutcomeBreakdown{
		Recorded:           value.Recorded,
		Answered:           value.Answered,
		Rescued:            value.Rescued,
		ConfirmedExhausted: value.ConfirmedExhausted,
		Cancelled:          value.Cancelled,
		PredispatchFailed:  value.PredispatchFailed,
		Incomplete:         value.Incomplete,
	}
}

func healthServedByProvider(served []turnrecord.ServedProvider) *HealthServedByProvider {
	out := &HealthServedByProvider{Providers: []HealthServedProvider{}}
	for _, entry := range served {
		if entry.Requests <= 0 {
			continue
		}
		out.Providers = append(out.Providers, HealthServedProvider{Provider: entry.Provider, Requests: entry.Requests})
		out.SampleSize += entry.Requests
	}
	return out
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

func catalogHealth(configuredProviders []string) HealthCatalog {
	return catalogHealthFromModels(catalog.Models, configuredProviders)
}

func catalogHealthFromModels(models []catalog.Model, configuredProviders []string) HealthCatalog {
	configured := map[string]struct{}{}
	for _, name := range configuredProviders {
		configured[name] = struct{}{}
	}
	out := HealthCatalog{
		CatalogProviders:      []string{},
		ConfiguredProviders:   []string{},
		UnconfiguredProviders: []string{},
		Models:                []HealthModel{},
	}
	for name := range configured {
		out.ConfiguredProviders = append(out.ConfiguredProviders, name)
	}
	slices.Sort(out.ConfiguredProviders)
	catalogProviders := map[string]struct{}{}
	for _, model := range models {
		if model.ID == "" {
			continue
		}
		entry := HealthModel{
			Model: model.ID, Provider: model.PrimaryProvider(),
			Providers:  []string{},
			Bindings:   []HealthBinding{},
			ImageInput: imageInputLabel(model.ImageInput), ToolQuality: toolQualityLabel(model.ToolUseQuality),
		}
		seen := map[string]struct{}{}
		for _, binding := range model.Providers {
			catalogProviders[binding.Provider] = struct{}{}
			if _, dup := seen[binding.Provider]; dup {
				continue
			}
			seen[binding.Provider] = struct{}{}
			_, isConfigured := configured[binding.Provider]
			entry.Providers = append(entry.Providers, binding.Provider)
			entry.Bindings = append(entry.Bindings, HealthBinding{
				Provider:   binding.Provider,
				UpstreamID: binding.UpstreamID,
				Priced:     binding.Price.InputUSDPer1M > 0 || binding.Price.OutputUSDPer1M > 0,
				Alias:      binding.UpstreamID != "" && binding.UpstreamID != model.ID,
				Configured: isConfigured,
				Plan:       string(catalog.EndpointPlanForBinding(binding)),
			})
		}
		out.ModelCount++
		out.BindingCount += len(entry.Bindings)
		out.Models = append(out.Models, entry)
	}
	for provider := range catalogProviders {
		out.CatalogProviders = append(out.CatalogProviders, provider)
		if _, ok := configured[provider]; !ok {
			out.UnconfiguredProviders = append(out.UnconfiguredProviders, provider)
		}
	}
	slices.Sort(out.CatalogProviders)
	slices.Sort(out.UnconfiguredProviders)
	return out
}

func (h HealthOverviewHandler) endpoints(c *gin.Context) HealthEndpoints {
	out := HealthEndpoints{Status: "unknown", ByProvider: map[string]int{}}
	if h.Auth == nil {
		return out
	}
	installation := middleware.InstallationFrom(c)
	if installation == nil {
		existing, found, err := h.Auth.FindAdminInstallation(c.Request.Context())
		if err != nil {
			observability.FromGin(c).Warn("Health overview could not read the admin installation", "err", err)
			return out
		}
		if !found {
			return out
		}
		installation = existing
	}
	keys, err := h.Auth.ListExternalAPIKeys(c.Request.Context(), installation.ID)
	if err != nil {
		observability.FromGin(c).Warn("Health overview could not list provider endpoints", "err", err)
		return out
	}
	out.Status = "ok"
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
	if h.Outcomes == nil || middleware.AdminPrincipalFrom(c) == nil {
		return out
	}
	out.Status = "unavailable"
	result, err := h.Outcomes.ServingOutcomes(c.Request.Context(), "", from, to)
	if err != nil {
		observability.FromGin(c).Warn("Health overview could not read serving outcomes", "err", err)
		return out
	}
	out.Status = "ok"
	out.RecordedOperations, out.Answered, out.Rescued, out.Unanswered = result.Operations, result.Answered, result.Rescued, result.Unanswered
	out.UserRequests = healthOutcomeBreakdown(result.UserRequests)
	out.AncillaryOperations = healthOutcomeBreakdown(result.AncillaryOperations)
	out.ServedByProvider = healthServedByProvider(result.ServedProviders)
	return out
}
