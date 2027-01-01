package turnrecord

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"
)

type DebugCallsQuery struct {
	InstallationID string
	From           time.Time
	To             time.Time
	Limit          int
	Status         string
	Provider       string
	Model          string
}

type DebugCallAttempt struct {
	AttemptIndex  int
	Model         string
	Provider      string
	Outcome       string
	ErrorClass    string
	FailureReason string
	StatusCode    int
	LatencyMs     int64
}

type DebugCall struct {
	Timestamp            time.Time
	RequestID            string
	SessionID            string
	Surface              string
	Endpoint             string
	RequestedModel       string
	TurnType             string
	Strategy             string
	DecisionReason       string
	PredictedLabel       string
	PinTier              string
	PlannedModel         string
	PlannedProvider      string
	ServedModel          string
	ServedProvider       string
	AttemptCount         int
	Rescued              bool
	Answered             bool
	StatusCode           int
	ErrorClass           string
	FailureReason        string
	FailureOwner         string
	StopReason           string
	UpstreamFinishReason string
	Attempts             []DebugCallAttempt
	LatencyMs            int64
	InputTokens          int64
	OutputTokens         int64
}

type DebugModelCount struct {
	Model    string
	Provider string
	Calls    int64
}

type DebugModelShare struct {
	Model    string
	Provider string
	Calls    int64
	SharePct float64
}

type DebugClassCount struct {
	Name  string
	Count int64
}

type DebugCallTotals struct {
	TotalCalls       int64
	Answered         int64
	Rescued          int64
	FailedUnanswered int64
}

type DebugCallsSummary struct {
	TotalCalls               int64
	Answered                 int64
	Rescued                  int64
	FailedUnanswered         int64
	DistinctModels           int
	ModelDistribution        []DebugModelShare
	TopModel                 string
	TopModelConcentrationPct float64
	ErrorClasses             []DebugClassCount
	FailureReasons           []DebugClassCount
}

type DebugCallsResult struct {
	Summary DebugCallsSummary
	Calls   []DebugCall
}

type DebugCallsReader interface {
	DebugCalls(ctx context.Context, q DebugCallsQuery) (DebugCallsResult, error)
}

func SummarizeDebugCalls(totals DebugCallTotals, models []DebugModelCount, errorClasses, failureReasons []DebugClassCount) DebugCallsSummary {
	ordered := slices.Clone(models)
	slices.SortFunc(ordered, func(a, b DebugModelCount) int {
		if c := cmp.Compare(b.Calls, a.Calls); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Model, b.Model); c != 0 {
			return c
		}
		return cmp.Compare(a.Provider, b.Provider)
	})

	distribution := make([]DebugModelShare, 0, len(ordered))
	seen := make(map[string]struct{}, len(ordered))
	for _, m := range ordered {
		if m.Model == "" {
			continue
		}
		share := 0.0
		if totals.TotalCalls > 0 {
			share = math.Round(float64(m.Calls)/float64(totals.TotalCalls)*10000) / 100
		}
		distribution = append(distribution, DebugModelShare{Model: m.Model, Provider: m.Provider, Calls: m.Calls, SharePct: share})
		seen[m.Model] = struct{}{}
	}

	summary := DebugCallsSummary{
		TotalCalls:        totals.TotalCalls,
		Answered:          totals.Answered,
		Rescued:           totals.Rescued,
		FailedUnanswered:  totals.FailedUnanswered,
		DistinctModels:    len(seen),
		ModelDistribution: distribution,
		ErrorClasses:      sortClassCounts(errorClasses),
		FailureReasons:    sortClassCounts(failureReasons),
	}
	if len(distribution) > 0 {
		summary.TopModel = distribution[0].Model
		summary.TopModelConcentrationPct = distribution[0].SharePct
	}
	return summary
}

func sortClassCounts(in []DebugClassCount) []DebugClassCount {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b DebugClassCount) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}
