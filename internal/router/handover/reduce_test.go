package handover_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/handover"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

type windowSummarizer struct {
	window    int
	ratio     int
	calls     int
	refusals  int
	usages    []handover.Usage
	refuseAll bool
}

func (f *windowSummarizer) Summarize(_ context.Context, env *translate.RequestEnvelope, _ router.Request, _ handover.SummarizerAccess) (string, handover.Usage, error) {
	f.calls++
	if f.refuseAll {
		f.refusals++
		return "", handover.Usage{}, fmt.Errorf("summarize: every authorized route refused")
	}
	estimate := env.ContextOverflowTokenEstimate()
	if estimate > f.window {
		f.refusals++
		return "", handover.Usage{}, fmt.Errorf("summarize: %w", policy.ErrContextWindowExceeded)
	}
	ratio := f.ratio
	if ratio <= 0 {
		ratio = 25
	}
	summary := strings.Repeat("s", max(1, estimate*ratio/100*4))
	f.usages = append(f.usages, handover.Usage{Model: "summarizer-model", Provider: "summarizer-provider", OutputTokens: len(summary) / 4})
	return summary, f.usages[len(f.usages)-1], nil
}

func (f *windowSummarizer) Provider() string { return "summarizer-provider" }

func (f *windowSummarizer) Admits(_ context.Context, env *translate.RequestEnvelope, _ router.Request) bool {
	return env.ContextOverflowTokenEstimate() <= f.window
}

func oversizedConversation(t *testing.T) *translate.RequestEnvelope {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(`{"model":"auto","max_tokens":1024,"messages":[`)
	for i := range 40 {
		if i > 0 {
			sb.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		sb.WriteString(`{"role":"` + role + `","content":"` + strings.Repeat("history ", 400) + `"}`)
	}
	sb.WriteString(`]}`)
	env, err := translate.ParseAnthropic([]byte(sb.String()))
	require.NoError(t, err)
	return env
}

func TestReduceSplitsAnOversizedHistoryIntoChunks(t *testing.T) {
	env := oversizedConversation(t)
	summarizer := &windowSummarizer{window: 5000}

	reduction, err := (handover.Reducer{Summarizer: summarizer}).Reduce(t.Context(), env, router.Request{})

	require.NoError(t, err)
	require.NotNil(t, reduction.Envelope)
	assert.NotSame(t, env, reduction.Envelope)
	assert.Less(t, reduction.Envelope.ContextOverflowTokenEstimate(), env.ContextOverflowTokenEstimate())
	assert.Greater(t, summarizer.calls, len(summarizer.usages), "an oversized history must be chunked")
	assert.Len(t, reduction.Usages, len(summarizer.usages))
}

func TestReduceKeepsTheOriginalWhenNoSummaryShrinks(t *testing.T) {
	env := oversizedConversation(t)
	summarizer := &windowSummarizer{window: 5000, ratio: 200}

	_, err := (handover.Reducer{Summarizer: summarizer}).Reduce(t.Context(), env, router.Request{})

	require.ErrorIs(t, err, handover.ErrNoShrink)
}

func TestReduceReducesAgainWhenTheSummaryIsStillTooLarge(t *testing.T) {
	env := oversizedConversation(t)
	summarizer := &windowSummarizer{window: 5000, ratio: 50}

	reduction, err := (handover.Reducer{Summarizer: summarizer}).Reduce(t.Context(), env, router.Request{})

	require.NoError(t, err)
	require.NotNil(t, reduction.Envelope)
	assert.GreaterOrEqual(t, reduction.Levels, 2, "a summary that still exceeds every window needs another level")
	assert.Less(t, reduction.Envelope.ContextOverflowTokenEstimate(), env.ContextOverflowTokenEstimate())
}

func TestReduceStopsWhenEveryRouteRefuses(t *testing.T) {
	env := oversizedConversation(t)
	summarizer := &windowSummarizer{window: 5000, refuseAll: true}

	_, err := (handover.Reducer{Summarizer: summarizer}).Reduce(t.Context(), env, router.Request{})

	require.Error(t, err)
	assert.Equal(t, 1, summarizer.calls, "a refused route must not be retried")
}

func TestReduceStopsWhenTheCallerCancels(t *testing.T) {
	env := oversizedConversation(t)
	summarizer := &windowSummarizer{window: 5000}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := (handover.Reducer{Summarizer: summarizer}).Reduce(ctx, env, router.Request{})

	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 0, summarizer.calls)
}

func TestReduceWithoutReducibleHistoryFails(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(`{"model":"auto","messages":[{"role":"user","content":"only one"}]}`))
	require.NoError(t, err)

	_, err = (handover.Reducer{Summarizer: &windowSummarizer{window: 1000}}).Reduce(t.Context(), env, router.Request{})

	require.ErrorIs(t, err, handover.ErrNoReducibleHistory)
}

func TestReduceAccountsEveryServingSummaryCall(t *testing.T) {
	env := oversizedConversation(t)
	summarizer := &windowSummarizer{window: 5000}

	reduction, err := (handover.Reducer{Summarizer: summarizer}).Reduce(t.Context(), env, router.Request{})

	require.NoError(t, err)
	require.Len(t, reduction.Usages, len(summarizer.usages))
	for _, usage := range reduction.Usages {
		assert.Equal(t, "summarizer-model", usage.Model)
		assert.Equal(t, "summarizer-provider", usage.Provider)
	}
}
