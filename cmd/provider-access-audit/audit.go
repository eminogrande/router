package main

import (
	"fmt"
	"sort"
	"strings"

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
	GainedAuto          []string `json:"gained_auto"`
	LostAutoStillForced []string `json:"lost_auto_still_forced_only"`
}

type unchanged struct {
	Models int `json:"models"`
	Routes int `json:"routes"`
}

func audit(before, after snapshot) auditReport {
	report := auditReport{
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
			NewlyExplicitZero: []string{}, GainedAuto: []string{},
			LostAutoStillForced: []string{},
		},
		Unknowns: []string{},
		Review:   []string{},
	}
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
			if old.Provider != ep.Provider || old.Protocol != ep.Protocol || old.Plan != ep.Plan || old.PlanLimits != ep.PlanLimits {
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

// eligibility reuses the catalog's own routable/forced-only split so the audit
// cannot drift from serving eligibility.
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
		ep := afterEP[next.Endpoint]
		outageAfter := hasAfter && ep.Status == statusListingFailed
		if hasBefore && hasAfter {
			if outageAfter {
				report.Routes.UnverifiedOutage = append(report.Routes.UnverifiedOutage, routeChange{Before: &old, After: &next})
				continue
			}
			if !sameRoute(old, next) {
				report.Routes.Changed = append(report.Routes.Changed, routeChange{Before: &old, After: &next})
			}
			continue
		}
		if hasAfter {
			if outageAfter {
				report.Routes.UnverifiedOutage = append(report.Routes.UnverifiedOutage, routeChange{After: &next})
				continue
			}
			report.Routes.Added = append(report.Routes.Added, next)
			continue
		}
		if hasBefore {
			// An outage at the endpoint in the after snapshot makes removal
			// unverifiable; do not report it as a deliberate removal.
			if ep, ok := afterEP[old.Endpoint]; ok && ep.Status == statusListingFailed {
				report.Routes.UnverifiedOutage = append(report.Routes.UnverifiedOutage, routeChange{Before: &old})
				continue
			}
			report.Routes.Removed = append(report.Routes.Removed, old)
		}
	}
}

func sameRoute(a, b routeSummary) bool {
	return a.UpstreamID == b.UpstreamID && a.Plan == b.Plan &&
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

type modelState struct {
	before []routeSummary
	after  []routeSummary
	outage []routeSummary
}

func diffModels(before, after map[string]routeSummary, beforeEP, afterEP map[string]endpoint, report *auditReport) {
	states := map[string]*modelState{}
	state := func(model string) *modelState {
		if states[model] == nil {
			states[model] = &modelState{}
		}
		return states[model]
	}
	for _, r := range before {
		if beforeEP[r.Endpoint].Status == statusAvailable {
			state(r.Model).before = append(state(r.Model).before, r)
		}
		if ep, ok := afterEP[r.Endpoint]; ok && ep.Status == statusListingFailed {
			state(r.Model).outage = append(state(r.Model).outage, r)
		}
	}
	for _, r := range after {
		if afterEP[r.Endpoint].Status == statusAvailable {
			state(r.Model).after = append(state(r.Model).after, r)
		} else {
			state(r.Model).outage = append(state(r.Model).outage, r)
		}
	}
	models := make([]string, 0, len(states))
	for model := range states {
		models = append(models, model)
	}
	sort.Strings(models)
	for _, model := range models {
		st := states[model]
		beforeIncluded := countRoutes(st.before, isIncluded)
		afterIncluded := countRoutes(st.after, isIncluded)
		afterMetered := countRoutes(st.after, isMeteredOrUnknown)
		afterExplicitZero := countRoutes(st.after, isExplicitZero)
		beforeAuto := countRoutes(st.before, isAuto)
		afterAuto := countRoutes(st.after, isAuto)

		switch {
		case len(st.before) == 0 && len(st.after) > 0:
			report.Models.GainedAccess = append(report.Models.GainedAccess, model)
		case len(st.before) > 0 && len(st.after) == 0 && len(st.outage) == 0:
			report.Models.LostLastRoute = append(report.Models.LostLastRoute, model)
			report.Review = append(report.Review, "model lost its last available route: "+model)
		}
		if len(st.after) == 0 && len(st.outage) > 0 {
			report.Models.UnknownDueToOutage = append(report.Models.UnknownDueToOutage, model)
		}
		if beforeIncluded > 0 && len(st.after) > 0 && afterIncluded == 0 {
			if afterMetered > 0 {
				report.Models.NewlyMeteredOnly = append(report.Models.NewlyMeteredOnly, model)
				report.Review = append(report.Review,
					"paid transition: model was included before and is now available only through metered or unknown-price routes: "+model)
			} else if afterExplicitZero == len(st.after) {
				report.Models.NewlyExplicitZero = append(report.Models.NewlyExplicitZero, model)
			}
		}
		if beforeAuto == 0 && afterAuto > 0 {
			report.Models.GainedAuto = append(report.Models.GainedAuto, model)
		}
		if beforeAuto > 0 && afterAuto == 0 && len(st.after) > 0 {
			report.Models.LostAutoStillForced = append(report.Models.LostAutoStillForced, model)
			report.Review = append(report.Review,
				"Auto eligibility lost; remaining available routes are forced-only or overflow-only: "+model)
		}
	}
}

func countRoutes(routes []routeSummary, match func(routeSummary) bool) int {
	count := 0
	for _, r := range routes {
		if match(r) {
			count++
		}
	}
	return count
}

func unchangedCounts(before, after map[string]routeSummary, beforeEP, afterEP map[string]endpoint) unchanged {
	routes := 0
	beforeByModel := map[string]map[string]routeSummary{}
	afterByModel := map[string]map[string]routeSummary{}
	for key, old := range before {
		if beforeEP[old.Endpoint].Status != statusAvailable {
			continue
		}
		if beforeByModel[old.Model] == nil {
			beforeByModel[old.Model] = map[string]routeSummary{}
		}
		beforeByModel[old.Model][old.Endpoint] = old
		if next, ok := after[key]; ok && afterEP[next.Endpoint].Status == statusAvailable && sameRoute(old, next) {
			routes++
		}
	}
	for _, next := range after {
		if afterEP[next.Endpoint].Status != statusAvailable {
			continue
		}
		if afterByModel[next.Model] == nil {
			afterByModel[next.Model] = map[string]routeSummary{}
		}
		afterByModel[next.Model][next.Endpoint] = next
	}
	models := 0
	for model, beforeRoutes := range beforeByModel {
		afterRoutes := afterByModel[model]
		if len(beforeRoutes) != len(afterRoutes) {
			continue
		}
		allSame := len(beforeRoutes) > 0
		for endpointID, old := range beforeRoutes {
			next, ok := afterRoutes[endpointID]
			if !ok || !sameRoute(old, next) {
				allSame = false
				break
			}
		}
		if allSame {
			models++
		}
	}
	return unchanged{Models: models, Routes: routes}
}

func isIncluded(r routeSummary) bool {
	return r.Plan == planSubscription && r.Provenance == provenanceIncluded
}

func isExplicitZero(r routeSummary) bool { return r.Provenance == provenanceExplicitZero }

func isMeteredOrUnknown(r routeSummary) bool {
	switch r.Provenance {
	case provenancePayg, provenanceCatalog, provenanceEstimated, provenanceMissing:
		return true
	default:
		return false
	}
}

func isAuto(r routeSummary) bool { return r.Eligibility == "auto" }

func collectUnknowns(after map[string]routeSummary, afterEP map[string]endpoint, report *auditReport) {
	for _, r := range after {
		switch r.Provenance {
		case provenanceMissing:
			report.Unknowns = append(report.Unknowns,
				fmt.Sprintf("%s via %s: price missing, not treated as free", r.Model, r.Endpoint))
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

func sortReport(report *auditReport) {
	sort.Slice(report.Endpoints.Added, func(i, j int) bool { return report.Endpoints.Added[i].ID < report.Endpoints.Added[j].ID })
	sort.Slice(report.Endpoints.Removed, func(i, j int) bool { return report.Endpoints.Removed[i].ID < report.Endpoints.Removed[j].ID })
	sort.Slice(report.Endpoints.ListingFailed, func(i, j int) bool {
		return report.Endpoints.ListingFailed[i].ID < report.Endpoints.ListingFailed[j].ID
	})
	sort.Slice(report.Endpoints.Recovered, func(i, j int) bool {
		return report.Endpoints.Recovered[i].ID < report.Endpoints.Recovered[j].ID
	})
	sort.Slice(report.Endpoints.Changed, func(i, j int) bool {
		return report.Endpoints.Changed[i].After.ID < report.Endpoints.Changed[j].After.ID
	})
	sortRoutes(report.Routes.Added)
	sortRoutes(report.Routes.Removed)
	sortChanges(report.Routes.Changed)
	sortChanges(report.Routes.UnverifiedOutage)
	for _, list := range []*[]string{
		&report.Models.GainedAccess, &report.Models.LostLastRoute,
		&report.Models.UnknownDueToOutage, &report.Models.NewlyMeteredOnly,
		&report.Models.NewlyExplicitZero, &report.Models.GainedAuto,
		&report.Models.LostAutoStillForced,
		&report.Unknowns, &report.Review,
	} {
		sort.Strings(*list)
	}
}

func sortRoutes(routes []routeSummary) {
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Model != routes[j].Model {
			return routes[i].Model < routes[j].Model
		}
		return routes[i].Endpoint < routes[j].Endpoint
	})
}

func sortChanges(changes []routeChange) {
	key := func(c routeChange) string {
		r := c.After
		if r == nil {
			r = c.Before
		}
		return r.Model + "\x00" + r.Endpoint
	}
	sort.Slice(changes, func(i, j int) bool { return key(changes[i]) < key(changes[j]) })
}

func reportHasChanges(r auditReport) bool {
	return len(r.Endpoints.Added)+len(r.Endpoints.Removed)+len(r.Endpoints.ListingFailed)+
		len(r.Endpoints.Recovered)+len(r.Endpoints.Changed)+len(r.Routes.Added)+
		len(r.Routes.Removed)+len(r.Routes.Changed)+len(r.Routes.UnverifiedOutage)+
		len(r.Models.GainedAccess)+len(r.Models.LostLastRoute)+len(r.Models.UnknownDueToOutage)+
		len(r.Models.NewlyMeteredOnly)+len(r.Models.NewlyExplicitZero)+
		len(r.Review) > 0
}

func formatRate(r routeSummary) string {
	if r.Provenance == provenanceIncluded || r.Provenance == provenanceMissing {
		return r.Provenance
	}
	if r.InputUSD == nil || r.OutputUSD == nil {
		return r.Provenance
	}
	return fmt.Sprintf("%s %.4g/%.4g", r.Provenance, *r.InputUSD, *r.OutputUSD)
}

func formatRoute(r routeSummary) string {
	limits := ""
	if r.PlanLimits != "" {
		limits = " limits=" + r.PlanLimits
	}
	return fmt.Sprintf("%s via %s [provider=%s protocol=%s plan=%s%s upstream=%s price=%s %s]",
		r.Model, r.Endpoint, r.Provider, r.Protocol, r.Plan, limits,
		r.UpstreamID, formatRate(r), r.Eligibility)
}

func (r auditReport) text() string {
	var b strings.Builder
	b.WriteString("Provider access audit (read-only)\n")
	writeSection := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		b.WriteString("\n" + title + ":\n")
		for _, line := range lines {
			b.WriteString("  " + line + "\n")
		}
	}
	var lines []string
	for _, ep := range r.Endpoints.Added {
		lines = append(lines, fmt.Sprintf("+ %s (provider=%s protocol=%s plan=%s status=%s)", ep.ID, ep.Provider, ep.Protocol, ep.Plan, ep.Status))
	}
	writeSection("Endpoints added", lines)
	lines = nil
	for _, ep := range r.Endpoints.Removed {
		lines = append(lines, fmt.Sprintf("- %s (provider=%s protocol=%s plan=%s) removed deliberately", ep.ID, ep.Provider, ep.Protocol, ep.Plan))
	}
	writeSection("Endpoints removed", lines)
	lines = nil
	for _, ep := range r.Endpoints.ListingFailed {
		lines = append(lines, fmt.Sprintf("! %s listing_failed (outage, access unknown)", ep.ID))
	}
	writeSection("Endpoints unavailable", lines)
	lines = nil
	for _, ep := range r.Endpoints.Recovered {
		lines = append(lines, fmt.Sprintf("~ %s listing succeeded again", ep.ID))
	}
	writeSection("Endpoints recovered", lines)
	lines = nil
	for _, c := range r.Endpoints.Changed {
		lines = append(lines, fmt.Sprintf("~ %s: plan=%s -> %s provider=%s -> %s protocol=%s -> %s",
			c.After.ID, c.Before.Plan, c.After.Plan, c.Before.Provider, c.After.Provider,
			c.Before.Protocol, c.After.Protocol))
	}
	writeSection("Endpoints changed", lines)
	lines = nil
	for _, route := range r.Routes.Added {
		lines = append(lines, "+ "+formatRoute(route))
	}
	writeSection("Routes added", lines)
	lines = nil
	for _, route := range r.Routes.Removed {
		lines = append(lines, "- "+formatRoute(route))
	}
	writeSection("Routes removed", lines)
	lines = nil
	for _, c := range r.Routes.Changed {
		lines = append(lines, fmt.Sprintf("~ before: %s", formatRoute(*c.Before)))
		lines = append(lines, fmt.Sprintf("  after:  %s", formatRoute(*c.After)))
	}
	writeSection("Routes changed", lines)
	lines = nil
	for _, c := range r.Routes.UnverifiedOutage {
		switch {
		case c.Before != nil && c.After != nil:
			lines = append(lines, fmt.Sprintf("? both: %s", formatRoute(*c.After)))
		case c.After != nil:
			lines = append(lines, fmt.Sprintf("? after only: %s", formatRoute(*c.After)))
		default:
			lines = append(lines, fmt.Sprintf("? before only: %s", formatRoute(*c.Before)))
		}
	}
	writeSection("Routes unverified (outage)", lines)
	lines = nil
	for _, m := range r.Models.GainedAccess {
		lines = append(lines, "+ "+m)
	}
	writeSection("Models gaining available access", lines)
	lines = nil
	for _, m := range r.Models.LostLastRoute {
		lines = append(lines, "- "+m)
	}
	writeSection("Models losing last available route", lines)
	lines = nil
	for _, m := range r.Models.UnknownDueToOutage {
		lines = append(lines, "? "+m)
	}
	writeSection("Models with access unknown (outage)", lines)
	lines = nil
	for _, m := range r.Models.NewlyMeteredOnly {
		lines = append(lines, "! "+m)
	}
	writeSection("Models now reachable only through metered plan", lines)
	lines = nil
	for _, m := range r.Models.NewlyExplicitZero {
		lines = append(lines, "~ "+m)
	}
	writeSection("Models now reachable only through explicit zero price", lines)
	lines = nil
	for _, m := range r.Models.GainedAuto {
		lines = append(lines, "+ "+m)
	}
	writeSection("Models gaining Auto eligibility", lines)
	lines = nil
	for _, m := range r.Models.LostAutoStillForced {
		lines = append(lines, "- "+m)
	}
	writeSection("Models losing Auto eligibility (forced-only routes remain)", lines)
	lines = nil
	for _, u := range r.Unknowns {
		lines = append(lines, "? "+u)
	}
	writeSection("Unknowns", lines)
	lines = nil
	for _, v := range r.Review {
		lines = append(lines, "! "+v)
	}
	writeSection("Review flags", lines)
	if !r.HasChanges {
		b.WriteString("\nNo changes.\n")
	}
	b.WriteString(fmt.Sprintf("\nUnchanged: %d models, %d routes. Read-only: no catalog, pool or measured skills written.\n",
		r.Unchanged.Models, r.Unchanged.Routes))
	return b.String()
}
