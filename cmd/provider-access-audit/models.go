package main

import "sort"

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
	for _, model := range sortedModelNames(states) {
		classifyModel(model, states[model], beforeEP, afterEP, report)
	}
}

func sortedModelNames(states map[string]*modelState) []string {
	models := make([]string, 0, len(states))
	for model := range states {
		models = append(models, model)
	}
	sort.Strings(models)
	return models
}

func classifyModel(model string, st *modelState, beforeEP, afterEP map[string]endpoint, report *auditReport) {
	classifyAccess(model, st, beforeEP, report)
	classifyPriceTransition(model, st, afterEP, report)
	classifyAuto(model, st, report)
}

func classifyAccess(model string, st *modelState, beforeEP map[string]endpoint, report *auditReport) {
	if len(st.before) == 0 && len(st.after) > 0 {
		report.Models.GainedAccess = append(report.Models.GainedAccess, model)
	}
	if len(st.after) == 0 && hasNewOutage(st.outage, beforeEP) {
		appendUniqueModel(&report.Models.UnknownDueToOutage, model)
	}
	if len(st.before) > 0 && len(st.after) == 0 && !hasNewOutage(st.outage, beforeEP) {
		report.Models.LostLastRoute = append(report.Models.LostLastRoute, model)
		report.Review = append(report.Review, "model lost its last available route: "+model)
	}
}

func hasNewOutage(outage []routeSummary, beforeEP map[string]endpoint) bool {
	for _, r := range outage {
		if beforeEP[r.Endpoint].Status != statusListingFailed {
			return true
		}
	}
	return false
}

func classifyPriceTransition(model string, st *modelState, afterEP map[string]endpoint, report *auditReport) {
	if len(st.after) == 0 {
		return
	}
	beforeIncluded := countRoutes(st.before, isIncluded)
	if countRoutes(st.before, isNoIncrementalPrice) == 0 {
		return
	}
	allExplicitZero := countRoutes(st.after, isExplicitZero) == len(st.after)
	if (allExplicitZero || countRoutes(st.after, isNoIncrementalPrice) == 0) && outageHidesIncludedRoute(st, afterEP) {
		appendUniqueModel(&report.Models.UnknownDueToOutage, model)
		return
	}
	if beforeIncluded > 0 && allExplicitZero {
		report.Models.NewlyExplicitZero = append(report.Models.NewlyExplicitZero, model)
		return
	}
	if countRoutes(st.after, isNoIncrementalPrice) > 0 {
		return
	}
	if countRoutes(st.after, isPaygPlan) == len(st.after) {
		report.Models.NewlyMeteredOnly = append(report.Models.NewlyMeteredOnly, model)
		report.Review = append(report.Review, "plan transition: model had an included or explicit-zero route before and is now available only through explicit payg plan routes: "+model)
		return
	}
	report.Models.NewlyUnknownPlan = append(report.Models.NewlyUnknownPlan, model)
	report.Review = append(report.Review,
		"possible plan transition: model had an included or explicit-zero route before and remaining routes are not all explicit payg plan routes: "+model)
}

func outageHidesIncludedRoute(st *modelState, afterEP map[string]endpoint) bool {
	for _, r := range st.before {
		if isNoIncrementalPrice(r) && afterEP[r.Endpoint].Status == statusListingFailed {
			return true
		}
	}
	for _, r := range st.outage {
		if r.Plan != planPayg || r.Provenance != provenancePayg {
			return true
		}
	}
	return false
}

func classifyAuto(model string, st *modelState, report *auditReport) {
	beforeAuto := countRoutes(st.before, isAuto)
	afterAuto := countRoutes(st.after, isAuto)
	if beforeAuto == 0 && afterAuto > 0 {
		report.Models.GainedAuto = append(report.Models.GainedAuto, model)
	}
	if beforeAuto > 0 && afterAuto == 0 && len(st.after) > 0 {
		if countRoutes(st.outage, isAuto) > 0 {
			appendUniqueModel(&report.Models.UnknownDueToOutage, model)
			return
		}
		report.Models.LostAutoStillForced = append(report.Models.LostAutoStillForced, model)
		report.Review = append(report.Review,
			"Auto eligibility lost; remaining available routes are forced-only or overflow-only: "+model)
	}
}

func appendUniqueModel(list *[]string, model string) {
	for _, existing := range *list {
		if existing == model {
			return
		}
	}
	*list = append(*list, model)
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
