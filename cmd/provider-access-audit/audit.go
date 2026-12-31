package main

import (
	"fmt"

	"weave-os/router/internal/router/catalog"
)

const reportSchema = "provider-access-audit-v1"

type auditReport struct {
	SchemaVersion string       `json:"schema_version"`
	HasChanges    bool         `json:"has_changes"`
	Endpoints     endpointDiff `json:"endpoints"`
	Routes        routeDiff    `json:"routes"`
	Models        modelDiff    `json:"models"`
	Unknowns      []string     `json:"unknowns"`
	Review        []string     `json:"review"`
	Unchanged     unchanged    `json:"unchanged"`
}

type endpointDiff struct {
	Added         []endpoint       `json:"added"`
	Removed       []endpoint       `json:"removed"`
	ListingFailed []endpoint       `json:"listing_failed"`
	Recovered     []endpoint       `json:"recovered"`
	Changed       []endpointChange `json:"changed"`
}

type endpointChange struct {
	Before endpoint `json:"before"`
	After  endpoint `json:"after"`
}

type routeDiff struct {
	Added            []routeSummary `json:"added"`
	Removed          []routeSummary `json:"removed"`
	Changed          []routeChange  `json:"changed"`
	UnverifiedOutage []routeChange  `json:"unverified_outage"`
}

type routeChange struct {
	Before *routeSummary `json:"before,omitempty"`
	After  *routeSummary `json:"after,omitempty"`
}

type routeSummary struct {
	Model       string   `json:"model"`
	Endpoint    string   `json:"endpoint"`
	Provider    string   `json:"provider"`
	Protocol    string   `json:"protocol"`
	Plan        string   `json:"plan"`
	PlanLimits  string   `json:"plan_limits,omitempty"`
	UpstreamID  string   `json:"upstream_id"`
	Provenance  string   `json:"price_provenance"`
	InputUSD    *float64 `json:"input_usd_per_1m,omitempty"`
	OutputUSD   *float64 `json:"output_usd_per_1m,omitempty"`
	Eligibility string   `json:"eligibility"`
}

type modelDiff struct {
	GainedAccess        []string `json:"gained_access"`
	LostLastRoute       []string `json:"lost_last_route"`
	UnknownDueToOutage  []string `json:"unknown_due_to_outage"`
	NewlyMeteredOnly    []string `json:"newly_metered_only"`
	NewlyExplicitZero   []string `json:"newly_explicit_zero_only"`
	NewlyUnknownPlan    []string `json:"newly_unknown_plan_only"`
	GainedAuto          []string `json:"gained_auto"`
	LostAutoStillForced []string `json:"lost_auto_still_forced_only"`
}

type unchanged struct {
	Models int `json:"models"`
	Routes int `json:"routes"`
}

func newReport() auditReport {
	return auditReport{
		SchemaVersion: reportSchema,
		Endpoints: endpointDiff{
			Added: []endpoint{}, Removed: []endpoint{}, ListingFailed: []endpoint{},
			Recovered: []endpoint{}, Changed: []endpointChange{},
		},
		Routes: routeDiff{
			Added: []routeSummary{}, Removed: []routeSummary{},
			Changed: []routeChange{}, UnverifiedOutage: []routeChange{},
		},
		Models: modelDiff{
			GainedAccess: []string{}, LostLastRoute: []string{},
			UnknownDueToOutage: []string{}, NewlyMeteredOnly: []string{},
			NewlyExplicitZero: []string{}, NewlyUnknownPlan: []string{},
			GainedAuto: []string{}, LostAutoStillForced: []string{},
		},
		Unknowns: []string{},
		Review:   []string{},
	}
}

func audit(before, after snapshot) auditReport {
	report := newReport()
	beforeEP := map[string]endpoint{}
	for _, ep := range before.Endpoints {
		beforeEP[ep.ID] = ep
	}
	afterEP := map[string]endpoint{}
	for _, ep := range after.Endpoints {
		afterEP[ep.ID] = ep
	}

	diffEndpoints(before, after, beforeEP, afterEP, &report)

	beforeRoutes := routeMap(before, beforeEP)
	afterRoutes := routeMap(after, afterEP)

	diffRoutes(beforeRoutes, afterRoutes, beforeEP, afterEP, &report)
	diffModels(beforeRoutes, afterRoutes, beforeEP, afterEP, &report)
	collectUnknowns(afterRoutes, afterEP, &report)
	report.Unchanged = unchangedCounts(beforeRoutes, afterRoutes, beforeEP, afterEP)

	sortReport(&report)
	report.HasChanges = reportHasChanges(report)
	return report
}

func diffEndpoints(before, after snapshot, beforeEP, afterEP map[string]endpoint, report *auditReport) {
	for _, ep := range after.Endpoints {
		old, ok := beforeEP[ep.ID]
		if !ok {
			report.Endpoints.Added = append(report.Endpoints.Added, ep)
		} else {
			if old.Provider != ep.Provider || old.Protocol != ep.Protocol || old.Plan != ep.Plan || old.PlanLimits != ep.PlanLimits || old.Status != ep.Status {
				report.Endpoints.Changed = append(report.Endpoints.Changed, endpointChange{Before: old, After: ep})
				if old.Plan != ep.Plan {
					report.Review = append(report.Review,
						fmt.Sprintf("plan changed on endpoint %s: %s -> %s", ep.ID, old.Plan, ep.Plan))
				}
			}
			if old.Status == statusListingFailed && ep.Status == statusAvailable {
				report.Endpoints.Recovered = append(report.Endpoints.Recovered, ep)
			}
		}
		if ep.Status == statusListingFailed {
			report.Endpoints.ListingFailed = append(report.Endpoints.ListingFailed, ep)
		}
	}
	for _, ep := range before.Endpoints {
		if _, ok := afterEP[ep.ID]; !ok {
			report.Endpoints.Removed = append(report.Endpoints.Removed, ep)
		}
	}
}

func routeMap(s snapshot, endpoints map[string]endpoint) map[string]routeSummary {
	routes := map[string]routeSummary{}
	for _, b := range s.Bindings {
		ep := endpoints[b.Endpoint]
		routes[routeKey(b.Model, b.Endpoint)] = summarize(b, ep)
	}
	return routes
}

func summarize(b binding, ep endpoint) routeSummary {
	return routeSummary{
		Model:       b.Model,
		Endpoint:    b.Endpoint,
		Provider:    ep.Provider,
		Protocol:    ep.Protocol,
		Plan:        ep.Plan,
		PlanLimits:  ep.PlanLimits,
		UpstreamID:  b.UpstreamID,
		Provenance:  b.Price.Provenance,
		InputUSD:    b.Price.InputUSDPer1M,
		OutputUSD:   b.Price.OutputUSDPer1M,
		Eligibility: eligibility(b),
	}
}

func eligibility(b binding) string {
	if b.SubscriptionOverflowOnly {
		return "overflow-only"
	}
	model := catalog.Model{ID: b.Model, Providers: []catalog.ProviderBinding{{
		Provider:                 b.Endpoint,
		ForceModelOnly:           b.ForceModelOnly,
		SubscriptionOverflowOnly: b.SubscriptionOverflowOnly,
	}}}
	if len(catalog.RoutableBindings(model)) == 1 {
		return "auto"
	}
	return "forced-only"
}

func diffRoutes(before, after map[string]routeSummary, beforeEP, afterEP map[string]endpoint, report *auditReport) {
	keys := map[string]bool{}
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	for key := range keys {
		old, hasBefore := before[key]
		next, hasAfter := after[key]
		classifyRouteDiff(old, hasBefore, next, hasAfter, beforeEP, afterEP, report)
	}
}

func classifyRouteDiff(old routeSummary, hasBefore bool, next routeSummary, hasAfter bool, beforeEP, afterEP map[string]endpoint, report *auditReport) {
	if hasBefore && hasAfter {
		if afterEP[next.Endpoint].Status != statusListingFailed {
			if !sameRoute(old, next) {
				report.Routes.Changed = append(report.Routes.Changed, routeChange{Before: &old, After: &next})
			}
			return
		}
		if beforeEP[old.Endpoint].Status != statusListingFailed || !sameRoute(old, next) {
			report.Routes.UnverifiedOutage = append(report.Routes.UnverifiedOutage, routeChange{Before: &old, After: &next})
		}
		return
	}
	if hasAfter {
		if afterEP[next.Endpoint].Status == statusListingFailed {
			report.Routes.UnverifiedOutage = append(report.Routes.UnverifiedOutage, routeChange{After: &next})
			return
		}
		report.Routes.Added = append(report.Routes.Added, next)
		return
	}
	if afterEP[old.Endpoint].Status == statusListingFailed {
		report.Routes.UnverifiedOutage = append(report.Routes.UnverifiedOutage, routeChange{Before: &old})
		return
	}
	report.Routes.Removed = append(report.Routes.Removed, old)
}

func sameRoute(a, b routeSummary) bool {
	return a.UpstreamID == b.UpstreamID && a.Provider == b.Provider &&
		a.Protocol == b.Protocol && a.Plan == b.Plan &&
		a.PlanLimits == b.PlanLimits && a.Provenance == b.Provenance &&
		a.Eligibility == b.Eligibility && sameRate(a.InputUSD, b.InputUSD) &&
		sameRate(a.OutputUSD, b.OutputUSD)
}

func sameRate(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func isIncluded(r routeSummary) bool {
	return r.Plan == planSubscription && r.Provenance == provenanceIncluded
}

func isExplicitZero(r routeSummary) bool { return r.Provenance == provenanceExplicitZero }

func isNoIncrementalPrice(r routeSummary) bool { return isIncluded(r) || isExplicitZero(r) }

func isPaygPlan(r routeSummary) bool {
	return r.Plan == planPayg && !isNoIncrementalPrice(r)
}

func isRateUnknown(r routeSummary) bool {
	return r.InputUSD == nil || r.OutputUSD == nil
}

func isAuto(r routeSummary) bool { return r.Eligibility == "auto" }

func collectUnknowns(after map[string]routeSummary, afterEP map[string]endpoint, report *auditReport) {
	for _, r := range after {
		switch r.Provenance {
		case provenanceMissing:
			report.Unknowns = append(report.Unknowns,
				fmt.Sprintf("%s via %s: price missing, not treated as free", r.Model, r.Endpoint))
		case provenancePayg, provenanceCatalog:
			if isRateUnknown(r) {
				report.Unknowns = append(report.Unknowns,
					fmt.Sprintf("%s via %s: %s price without rates, rate unknown", r.Model, r.Endpoint, r.Provenance))
			}
		case provenanceEstimated:
			report.Unknowns = append(report.Unknowns,
				fmt.Sprintf("%s via %s: price estimated, not a verified rate", r.Model, r.Endpoint))
		case provenanceExplicitZero:
			report.Unknowns = append(report.Unknowns,
				fmt.Sprintf("%s via %s: explicit zero incremental price", r.Model, r.Endpoint))
		case provenanceIncluded:
			if r.Plan != planSubscription {
				msg := fmt.Sprintf("%s via %s: included price on non-subscription plan %s", r.Model, r.Endpoint, r.Plan)
				report.Unknowns = append(report.Unknowns, msg)
				report.Review = append(report.Review, msg)
			}
			if r.PlanLimits != "" {
				report.Unknowns = append(report.Unknowns,
					fmt.Sprintf("%s via %s: subscription inclusion has limits: %s", r.Model, r.Endpoint, r.PlanLimits))
			}
		}
	}
	for _, ep := range afterEP {
		if ep.Status == statusListingFailed {
			report.Unknowns = append(report.Unknowns,
				fmt.Sprintf("endpoint %s: listing failed, access unknown (not a deliberate removal)", ep.ID))
		}
	}
}
