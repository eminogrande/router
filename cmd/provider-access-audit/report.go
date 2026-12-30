package main

import (
	"fmt"
	"sort"
	"strings"
)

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
		&report.Models.NewlyExplicitZero, &report.Models.NewlyUnknownPlan,
		&report.Models.GainedAuto, &report.Models.LostAutoStillForced,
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
	return len(r.Endpoints.Added)+len(r.Endpoints.Removed)+
		len(r.Endpoints.Recovered)+len(r.Endpoints.Changed)+len(r.Routes.Added)+
		len(r.Routes.Removed)+len(r.Routes.Changed)+len(r.Routes.UnverifiedOutage)+
		len(r.Models.GainedAccess)+len(r.Models.LostLastRoute)+len(r.Models.UnknownDueToOutage)+
		len(r.Models.NewlyMeteredOnly)+len(r.Models.NewlyExplicitZero)+len(r.Models.NewlyUnknownPlan)+
		len(r.Models.GainedAuto)+len(r.Models.LostAutoStillForced) > 0
}

func formatRate(r routeSummary) string {
	if r.Provenance == provenanceIncluded || r.Provenance == provenanceMissing {
		return r.Provenance
	}
	if r.InputUSD == nil || r.OutputUSD == nil {
		return r.Provenance + " rate-unknown"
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

func writeSection(b *strings.Builder, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	b.WriteString("\n" + title + ":\n")
	for _, line := range lines {
		b.WriteString("  " + line + "\n")
	}
}

func (r auditReport) text() string {
	var b strings.Builder
	b.WriteString("Provider access audit (read-only)\n")
	r.writeEndpointSections(&b)
	r.writeRouteSections(&b)
	r.writeModelSections(&b)
	r.writeNoteSections(&b)
	if !r.HasChanges {
		b.WriteString("\nNo changes.\n")
	}
	fmt.Fprintf(&b, "\nUnchanged: %d models, %d routes. Read-only: no catalog, pool or measured skills written.\n",
		r.Unchanged.Models, r.Unchanged.Routes)
	return b.String()
}

func (r auditReport) writeEndpointSections(b *strings.Builder) {
	var lines []string
	for _, ep := range r.Endpoints.Added {
		lines = append(lines, fmt.Sprintf("+ %s (provider=%s protocol=%s plan=%s status=%s)", ep.ID, ep.Provider, ep.Protocol, ep.Plan, ep.Status))
	}
	writeSection(b, "Endpoints added", lines)
	lines = nil
	for _, ep := range r.Endpoints.Removed {
		lines = append(lines, fmt.Sprintf("- %s (provider=%s protocol=%s plan=%s) removed deliberately", ep.ID, ep.Provider, ep.Protocol, ep.Plan))
	}
	writeSection(b, "Endpoints removed", lines)
	lines = nil
	for _, ep := range r.Endpoints.ListingFailed {
		lines = append(lines, fmt.Sprintf("! %s listing_failed (outage, access unknown)", ep.ID))
	}
	writeSection(b, "Endpoints unavailable", lines)
	lines = nil
	for _, ep := range r.Endpoints.Recovered {
		lines = append(lines, fmt.Sprintf("~ %s listing succeeded again", ep.ID))
	}
	writeSection(b, "Endpoints recovered", lines)
	lines = nil
	for _, c := range r.Endpoints.Changed {
		lines = append(lines, fmt.Sprintf("~ %s: plan=%s -> %s provider=%s -> %s protocol=%s -> %s status=%s -> %s",
			c.After.ID, c.Before.Plan, c.After.Plan, c.Before.Provider, c.After.Provider,
			c.Before.Protocol, c.After.Protocol, c.Before.Status, c.After.Status))
	}
	writeSection(b, "Endpoints changed", lines)
}

func (r auditReport) writeRouteSections(b *strings.Builder) {
	var lines []string
	for _, route := range r.Routes.Added {
		lines = append(lines, "+ "+formatRoute(route))
	}
	writeSection(b, "Routes added", lines)
	lines = nil
	for _, route := range r.Routes.Removed {
		lines = append(lines, "- "+formatRoute(route))
	}
	writeSection(b, "Routes removed", lines)
	lines = nil
	for _, c := range r.Routes.Changed {
		lines = append(lines, fmt.Sprintf("~ before: %s", formatRoute(*c.Before)))
		lines = append(lines, fmt.Sprintf("  after:  %s", formatRoute(*c.After)))
	}
	writeSection(b, "Routes changed", lines)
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
	writeSection(b, "Routes unverified (outage)", lines)
}

func (r auditReport) writeModelSections(b *strings.Builder) {
	sections := []struct {
		title string
		mark  string
		list  []string
	}{
		{"Models gaining available access", "+", r.Models.GainedAccess},
		{"Models losing last available route", "-", r.Models.LostLastRoute},
		{"Models with access unknown (outage)", "?", r.Models.UnknownDueToOutage},
		{"Models now reachable only through explicit payg plan routes", "!", r.Models.NewlyMeteredOnly},
		{"Models now reachable only through explicit zero price", "~", r.Models.NewlyExplicitZero},
		{"Models now reachable only through routes without an explicit payg plan", "?", r.Models.NewlyUnknownPlan},
		{"Models gaining Auto eligibility", "+", r.Models.GainedAuto},
		{"Models losing Auto eligibility (forced-only routes remain)", "-", r.Models.LostAutoStillForced},
	}
	for _, section := range sections {
		lines := make([]string, 0, len(section.list))
		for _, item := range section.list {
			lines = append(lines, section.mark+" "+item)
		}
		writeSection(b, section.title, lines)
	}
}

func (r auditReport) writeNoteSections(b *strings.Builder) {
	lines := make([]string, 0, len(r.Unknowns))
	for _, u := range r.Unknowns {
		lines = append(lines, "? "+u)
	}
	writeSection(b, "Unknowns", lines)
	lines = make([]string, 0, len(r.Review))
	for _, v := range r.Review {
		lines = append(lines, "! "+v)
	}
	writeSection(b, "Review flags", lines)
}
