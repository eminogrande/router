package turnrecord

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSummarizeDebugCallsEmptyWindow(t *testing.T) {
	got := SummarizeDebugCalls(DebugCallTotals{}, nil, nil, nil)
	assert.Zero(t, got.TotalCalls)
	assert.Zero(t, got.Answered)
	assert.Zero(t, got.Rescued)
	assert.Zero(t, got.FailedUnanswered)
	assert.Zero(t, got.DistinctModels)
	assert.Empty(t, got.TopModel)
	assert.Zero(t, got.TopModelConcentrationPct)
	assert.Empty(t, got.ModelDistribution)
	assert.Empty(t, got.ErrorClasses)
	assert.Empty(t, got.FailureReasons)
}

func TestSummarizeDebugCallsCollapseConcentration(t *testing.T) {
	totals := DebugCallTotals{TotalCalls: 100, Answered: 90, Rescued: 10, FailedUnanswered: 10}
	models := []DebugModelCount{
		{Model: "minimax/minimax-m4", Provider: "minimax", Calls: 80},
		{Model: "z-ai/glm-5.4", Provider: "z-ai", Calls: 20},
	}
	got := SummarizeDebugCalls(totals, models, nil, nil)
	assert.EqualValues(t, 100, got.TotalCalls)
	assert.EqualValues(t, 90, got.Answered)
	assert.EqualValues(t, 10, got.Rescued)
	assert.EqualValues(t, 10, got.FailedUnanswered)
	assert.Equal(t, 2, got.DistinctModels)
	assert.Equal(t, "minimax/minimax-m4", got.TopModel)
	assert.InDelta(t, 80.0, got.TopModelConcentrationPct, 0.001)
	require.Len(t, got.ModelDistribution, 2)
	assert.InDelta(t, 80.0, got.ModelDistribution[0].SharePct, 0.001)
	assert.InDelta(t, 20.0, got.ModelDistribution[1].SharePct, 0.001)
	var sum float64
	for _, m := range got.ModelDistribution {
		sum += m.SharePct
	}
	assert.InDelta(t, 100.0, sum, 0.01)
}

func TestSummarizeDebugCallsOrdersModelsByCallsDesc(t *testing.T) {
	models := []DebugModelCount{
		{Model: "b", Provider: "p", Calls: 1},
		{Model: "a", Provider: "p", Calls: 3},
		{Model: "c", Provider: "p", Calls: 2},
	}
	got := SummarizeDebugCalls(DebugCallTotals{TotalCalls: 6}, models, nil, nil)
	require.Len(t, got.ModelDistribution, 3)
	assert.Equal(t, "a", got.ModelDistribution[0].Model)
	assert.Equal(t, "c", got.ModelDistribution[1].Model)
	assert.Equal(t, "b", got.ModelDistribution[2].Model)
	assert.Equal(t, "a", got.TopModel)
	assert.InDelta(t, 50.0, got.TopModelConcentrationPct, 0.001)
}

func TestSummarizeDebugCallsRoundsShareAndCountsClasses(t *testing.T) {
	models := []DebugModelCount{
		{Model: "a", Provider: "p", Calls: 1},
		{Model: "b", Provider: "p", Calls: 1},
		{Model: "c", Provider: "p", Calls: 1},
	}
	errors := []DebugClassCount{{Name: "timeout", Count: 2}, {Name: "rate_limited", Count: 5}}
	got := SummarizeDebugCalls(DebugCallTotals{TotalCalls: 3}, models, errors, nil)
	assert.InDelta(t, 33.33, got.ModelDistribution[0].SharePct, 0.001)
	require.Len(t, got.ErrorClasses, 2)
	assert.Equal(t, "rate_limited", got.ErrorClasses[0].Name)
	assert.EqualValues(t, 5, got.ErrorClasses[0].Count)
}

func TestSummarizeDebugCallsIgnoresUnchosenRows(t *testing.T) {
	totals := DebugCallTotals{TotalCalls: 4, Answered: 2, Rescued: 1, FailedUnanswered: 2}
	models := []DebugModelCount{
		{Model: "", Provider: "", Calls: 2},
		{Model: "z-ai/glm-5.4", Provider: "minimax", Calls: 2},
	}
	got := SummarizeDebugCalls(totals, models, nil, nil)
	assert.EqualValues(t, 4, got.TotalCalls)
	assert.Equal(t, 1, got.DistinctModels)
	assert.Equal(t, "z-ai/glm-5.4", got.TopModel)
	assert.InDelta(t, 50.0, got.TopModelConcentrationPct, 0.001)
	require.Len(t, got.ModelDistribution, 1)
	assert.Equal(t, "z-ai/glm-5.4", got.ModelDistribution[0].Model)
}
