package policy

import (
	"slices"
	"sort"
	"strings"
)

func candidateLogFields(resolved ResolvedCandidates) []any {
	offered := make([]string, 0, len(resolved.Candidates))
	for _, c := range resolved.Candidates {
		offered = append(offered, c.CatalogID)
	}
	byReason := make(map[ExclusionReason][]string)
	reasons := make([]ExclusionReason, 0)
	for _, d := range resolved.Diagnostics {
		if _, seen := byReason[d.Reason]; !seen {
			reasons = append(reasons, d.Reason)
		}
		byReason[d.Reason] = append(byReason[d.Reason], d.CatalogID)
	}
	slices.Sort(reasons)
	fields := []any{
		"candidate_count", len(offered),
		"candidates", strings.Join(offered, ","),
	}
	for _, reason := range reasons {
		models := byReason[reason]
		sort.Strings(models)
		fields = append(fields, "excluded_"+string(reason), strings.Join(models, ","))
	}
	return fields
}
