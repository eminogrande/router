package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/conversation"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/translate"
)

// The synthetic session carries one named fact per category the issue asks
// about. Each marker appears exactly once, so a survival check is unambiguous
// and does not depend on the summarizer's prose.
const (
	factConstraint   = "CONSTRAINT-NEVER-TOUCH-MIGRATION-0042"
	factFile         = "FILE-config/nuri-models.yaml:120"
	factToolOKID     = "toolu_file_1"
	factToolOKResult = "RESULT-yaml-parses"
	factToolErrID    = "toolu_err_7"
	factToolErr      = "ERROR-403-Forbidden-from-upstream"
	factPending      = "PENDING-rerun-make-vet"
	factLatestIntent = "LATEST-continue-the-fix"
)

// factCategories maps a fact category to the marker that carries it.
var factCategories = map[string]string{
	"constraint":     factConstraint,
	"file":           factFile,
	"tool_ok_id":     factToolOKID,
	"tool_ok_result": factToolOKResult,
	"tool_err_id":    factToolErrID,
	"tool_err":       factToolErr,
	"pending":        factPending,
	"latest_intent":  factLatestIntent,
}

// survived reports which named facts are still present in a request body.
// The fake summary below is a fixed string that carries none of the markers,
// so a surviving marker is one the router kept structurally, never one the
// summarizer remembered.
func survived(body []byte) map[string]bool {
	text := string(body)
	out := map[string]bool{"handover_summary": strings.Contains(text, translate.HandoverSummaryTag)}
	for category, marker := range factCategories {
		out[category] = strings.Contains(text, marker)
	}
	return out
}

func countSurviving(facts map[string]bool) int {
	n := 0
	for category := range factCategories {
		if facts[category] {
			n++
		}
	}
	return n
}

// lastUserText returns the text of the last message in an Anthropic body.
func lastUserText(body []byte) string {
	count := int(gjson.GetBytes(body, "messages.#").Int())
	if count == 0 {
		return ""
	}
	return gjson.GetBytes(body, "messages."+strconv.Itoa(count-1)+".content.0.text").String()
}

// taskStateSession is a multi-turn Anthropic session with a deterministic
// shape:
//
//	0 user      text      constraint + bulk A        (never reducible: first user message)
//	1 assistant text      file fact + bulk B         (plain run A)
//	2 assistant tool_use  id tool_ok_id
//	3 user      tool_result id tool_ok_id, result    (tool batch: never plain, never summarized)
//	4 assistant tool_use  id tool_err_id
//	5 user      tool_result id tool_err_id, error    (tool batch: never plain, never summarized)
//	6 assistant text      pending action + bulk C    (plain run B, the largest -> summarized)
//	7 user      text      latest intent              (last user message: never reducible)
//
// The tool batch splits the dialogue into two plain-text runs. Run B carries
// the most bulk, so it is the run OverflowHistory selects. Everything outside
// run B is copied into the rewritten request byte-for-byte.
func taskStateSession(bulkA, bulkC int) []byte {
	padA := strings.Repeat("lorem ipsum dolor sit amet ", bulkA)
	padC := strings.Repeat("lorem ipsum dolor sit amet ", bulkC)
	msgs := []any{
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "Fix the failing check. " + factConstraint + ". " + padA},
		}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "Understood. Reading " + factFile + ". " + padA},
		}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": factToolOKID, "name": "Read", "input": map[string]any{"file_path": "config/nuri-models.yaml"}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": factToolOKID, "content": factToolOKResult},
		}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": factToolErrID, "name": "Bash", "input": map[string]any{"command": "make vet"}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": factToolErrID, "content": factToolErr, "is_error": true},
		}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "Vet failed on the remote. Next: " + factPending + ". " + padC},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": factLatestIntent},
		}},
	}
	body, err := json.Marshal(map[string]any{"model": "auto", "max_tokens": 1024, "messages": msgs})
	if err != nil {
		panic(err)
	}
	return body
}

const fakeSummaryText = "Prior work summarized."

// taskStateDispatchProvider answers every call. A summary request (identified
// by the router's own handover instruction) gets a fixed short text that
// deliberately carries none of the markers; a main answer gets "done".
type taskStateDispatchProvider struct {
	bodies     [][]byte
	summaries  int
	lastAnswer []byte
}

func (p *taskStateDispatchProvider) SupportsSubscriptions() bool { return true }

func (p *taskStateDispatchProvider) Proxy(_ context.Context, _ router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	body := append([]byte(nil), prep.Body...)
	p.bodies = append(p.bodies, body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if strings.Contains(gjson.GetBytes(body, "messages").Raw, "Summarize the conversation so far") {
		p.summaries++
		_, _ = w.Write([]byte(`{"id":"msg_summary","type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"` + fakeSummaryText + `"}],"usage":{"input_tokens":10,"output_tokens":5}}`))
		return nil
	}
	p.lastAnswer = body
	_, _ = w.Write([]byte(`{"id":"msg_answer","type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":10,"output_tokens":5}}`))
	return nil
}

func (p *taskStateDispatchProvider) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

func newOverflowReductionService(t *testing.T, dispatcher providers.Client, strategy router.Strategy, model string) *Service {
	t.Helper()
	svc := withHMMPorts(NewService(&overflowStaticRouter{decision: router.Decision{
		Provider: providers.ProviderAnthropic, Model: model, Reason: "auto",
	}}, dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: dispatcher}), nil, nil, false,
		providers.ProviderAnthropic, model, nil))
	svc.routing = routingpolicy.New(nil).WithAvailableModels(map[string]struct{}{model: {}})
	svc = svc.WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}})

	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	resolver := policy.NewResolver(map[string]struct{}{model: {}}, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), resolver)
	require.NoError(t, err)
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: dispatcher}))
	require.NoError(t, err)
	svc = svc.WithPolicyStrategy(policy.StrategySpec{
		Strategy: strategy,
		Router:   policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: strategy}, &firstCandidateDecider{}, resolver),
	})
	svc = svc.WithSummarizer(NewProviderSummarizer(plans, executor, svc, strategy, 5*time.Second))
	return svc
}

// TestOverflowReductionSummarizesOnlyTheLargestPlainRun drives the real
// ProxyMessages path with an oversized session and records which task-state
// facts the router keeps structurally and which it hands to the summarizer.
//
// The fake summary carries no facts, so every fact that survives did so
// because the router copied it verbatim, not because the summarizer
// remembered it. That separates "the router drops it" from "the summary
// forgot it".
func TestOverflowReductionSummarizesOnlyTheLargestPlainRun(t *testing.T) {
	const strategy router.Strategy = "task-state-overflow"
	const model = policy.HandoverSummaryDefaultModel

	// The total history is over the window, but the span the router
	// summarizes (first user message + largest plain run) still fits the
	// summarizer model, so the reduction can start.
	body := taskStateSession(12000, 13000)
	env, err := translate.ParseAnthropic(body)
	require.NoError(t, err)
	before := env.ContextOverflowTokenEstimate()
	require.Greater(t, before, catalog.ContextWindowFor(model), "fixture must overflow the serving window")
	require.Equal(t, 8, countSurviving(survived(body)), "every fact must be present in the fixture")

	dispatcher := &taskStateDispatchProvider{}
	svc := newOverflowReductionService(t, dispatcher, strategy, model)

	ctx := router.WithStrategy(overflowAuthedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)

	require.NoError(t, svc.ProxyMessages(ctx, body, rec, httpReq))
	require.Positive(t, dispatcher.summaries, "the oversized session must be summarized before the answer")
	require.NotNil(t, dispatcher.lastAnswer)

	sent := dispatcher.lastAnswer
	sentEnv, err := translate.ParseAnthropic(sent)
	require.NoError(t, err)
	after := sentEnv.ContextOverflowTokenEstimate()
	afterFacts := survived(sent)

	// The summary requests are the router's own view of what may be lost.
	// Collect every body that carried the router's handover instruction.
	summaryFacts := map[string]bool{}
	for i, b := range dispatcher.bodies {
		if !strings.Contains(string(b), "Summarize the conversation so far") {
			continue
		}
		facts := survived(b)
		count := int(gjson.GetBytes(b, "messages.#").Int())
		t.Logf("summary call %d: messages=%d est=%d kept=%v", i, count, len(b), facts)
		for k, v := range facts {
			if v && !summaryFacts[k] {
				summaryFacts[k] = true
			}
		}
	}

	t.Logf("overflow reduction: estimate before=%d after=%d window=%d messages=%d summaries=%d facts_before=%d facts_after=%d kept=%v summary_input_kept=%v",
		before, after, catalog.ContextWindowFor(model), len(gjson.GetBytes(sent, "messages").Array()), dispatcher.summaries,
		countSurviving(survived(body)), countSurviving(afterFacts), afterFacts, summaryFacts)

	assert.Less(t, after, before, "the reduction must shrink the request")
	assert.LessOrEqual(t, after, catalog.ContextWindowFor(model), "the dispatched request must fit the serving window")
	assert.True(t, afterFacts["handover_summary"], "the reduced run becomes one summary message")

	// Facts outside the reduced run are copied verbatim: the first user
	// message, the earlier plain turn, the whole tool batch and the latest
	// user instruction.
	assert.True(t, afterFacts["constraint"], "the first user message is copied verbatim")
	assert.True(t, afterFacts["file"], "the earlier plain turn is copied verbatim")
	assert.True(t, afterFacts["tool_ok_id"] && afterFacts["tool_ok_result"], "tool_use id and result must survive")
	assert.True(t, afterFacts["tool_err_id"] && afterFacts["tool_err"], "error tool_use id and result must survive")
	assert.True(t, afterFacts["latest_intent"], "the latest user instruction must survive")

	// The pending action lived in the reduced run, so only the summary prose
	// could have carried it. The fake summary does not, so it is gone: facts
	// inside the reduced run are the summarizer's responsibility.
	assert.False(t, afterFacts["pending"], "a fact inside the reduced run survives only if the summary carries it")

	// The router's half of the contract: the summarizer sees every message of
	// the span (first user message and the reduced run), and never sees the
	// tool batch or the earlier plain turn, which are copied verbatim instead.
	assert.True(t, summaryFacts["constraint"], "the summarized span starts at the first user message")
	assert.True(t, summaryFacts["pending"], "the summarized span's last message must reach the summarizer")
	assert.False(t, summaryFacts["file"], "the summarizer input must not contain the earlier plain turn")
	assert.False(t, summaryFacts["tool_ok_id"], "the summarizer input must not contain the tool batch")
	assert.False(t, summaryFacts["tool_err_id"], "the summarizer input must not contain the tool batch")
	assert.False(t, summaryFacts["tool_err"], "the summarizer input must not contain the tool batch")
}

// TestModelSwitchHandoverKeepsOnlySummaryAndLatestIntent is the model-change
// path. RewriteForHandover rebuilds the history as [summary, latest user] and
// strips tool results from that user turn, so every tool id, every tool
// result and the error are gone from the request. The summarizer does see
// the full history, so the only channel for those facts is the summary prose,
// and the router's own handover instruction does not ask for constraints,
// errors or the pending action.
func TestModelSwitchHandoverKeepsOnlySummaryAndLatestIntent(t *testing.T) {
	body := taskStateSession(1, 1)
	env, err := translate.ParseAnthropic(body)
	require.NoError(t, err)
	before := env.ContextOverflowTokenEstimate()
	beforeFacts := survived(body)
	require.Equal(t, 8, countSurviving(beforeFacts))

	fake := &taskStateDispatchProvider{}
	summarizer := newTestSummarizer(t, fake, "", time.Second)

	out, rewritten := (conversation.ModelSwitchSummary{
		Summarizer: summarizer,
		Access:     summarizerAccess{s: &Service{}},
		Now:        time.Now,
	}).Run(t.Context(), env, router.Request{}, "original-model", "fresh-model")
	require.True(t, rewritten)
	require.False(t, out.FallbackToFullHistory)
	require.Equal(t, 1, fake.summaries, "exactly one summary call serves the switch")

	// What the fresh model receives.
	prepared, err := env.PrepareAnthropic(nil, translate.EmitOptions{TargetModel: "fresh-model"})
	require.NoError(t, err)
	afterFacts := survived(prepared.Body)
	after := env.ContextOverflowTokenEstimate()

	t.Logf("model switch: estimate before=%d after=%d messages=%d facts_before=%d facts_after=%d kept=%v",
		before, after, len(gjson.GetBytes(prepared.Body, "messages").Array()), countSurviving(beforeFacts), countSurviving(afterFacts), afterFacts)

	assert.Less(t, after, before)
	assert.Len(t, gjson.GetBytes(prepared.Body, "messages").Array(), 2, "history becomes [summary, latest user]")
	assert.True(t, afterFacts["handover_summary"])
	assert.True(t, afterFacts["latest_intent"])
	for _, fact := range []string{"constraint", "file", "tool_ok_id", "tool_ok_result", "tool_err_id", "tool_err", "pending"} {
		assert.False(t, afterFacts[fact], "%s must not survive a model-switch handover", fact)
	}

	// The summarizer sees everything, so the facts are available to it.
	summaryRequest := fake.bodies[0]
	summaryFacts := survived(summaryRequest)
	for _, fact := range []string{"constraint", "file", "tool_ok_id", "tool_err_id", "tool_err", "pending"} {
		assert.True(t, summaryFacts[fact], "summarizer input must contain %s", fact)
	}
	assert.Contains(t, string(summaryRequest), "Summarize the conversation so far", "summarizer gets the router's handover instruction")
	assert.NotContains(t, string(summaryRequest), `"tools"`, "the summary call carries no tool definitions")

	// What the router asks the summarizer to preserve.
	assert.Contains(t, handoverInstruction, "decisions")
	assert.Contains(t, handoverInstruction, "file paths")
	assert.NotContains(t, handoverInstruction, "constraint")
	assert.NotContains(t, handoverInstruction, "error")
	assert.NotContains(t, handoverInstruction, "next action")
}

// TestClientCompactionTurnKeepsFullHistoryAndAppendsGuidance is the
// client-driven proactive path (Claude Code). The router does not rewrite the
// history; it appends guidance that names constraints, errors and the next
// action, which the router's own handover instruction does not.
func TestClientCompactionTurnKeepsFullHistoryAndAppendsGuidance(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Fix the failing check. " + factConstraint + ". " + factFile}}},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": factToolErrID, "name": "Bash", "input": map[string]any{"command": "make vet"}}}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": factToolErrID, "content": factToolErr, "is_error": true}}},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Next: " + factPending}}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Your task is to create a detailed summary of the conversation so far. Do not call any tools."}}},
	}
	body, err := json.Marshal(map[string]any{"model": budgetTestFable, "max_tokens": 4000, "system": "You are a helpful assistant.", "messages": msgs,
		"tools": []any{map[string]any{"name": "Read", "input_schema": map[string]any{"type": "object"}}}})
	require.NoError(t, err)

	env, err := translate.ParseAnthropic(body)
	require.NoError(t, err)
	turn := turntype.DetectFromEnvelope(env, env.RoutingFeatures(), "")
	require.Equal(t, turntype.Compaction, turn, "fixture must classify as a client compaction turn")

	before := env.ContextOverflowTokenEstimate()
	beforeFacts := survived(body)

	applied, err := conversation.ApplyClientCompactionRecovery(context.Background(), env, smallClientBudget(), turn, conversationMessagesForRouting(env), DefaultCompactionMaxTokens, claudeCodeDefaultWindow)
	require.NoError(t, err)
	require.True(t, applied)

	prepared, err := env.PrepareAnthropic(nil, translate.EmitOptions{TargetModel: budgetTestFable, Capabilities: router.Lookup(budgetTestFable)})
	require.NoError(t, err)
	after := env.ContextOverflowTokenEstimate()
	afterFacts := survived(prepared.Body)
	lastUser := lastUserText(prepared.Body)
	require.NotEmpty(t, lastUser, "the guidance message must carry text")

	t.Logf("client compaction: estimate before=%d after=%d messages=%d facts_before=%d facts_after=%d guidance_tokens=%d",
		before, after, len(gjson.GetBytes(prepared.Body, "messages").Array()), countSurviving(beforeFacts), countSurviving(afterFacts), after-before)

	assert.Greater(t, after, before, "guidance is appended, so the estimate grows")
	assert.Equal(t, beforeFacts, afterFacts, "the router must not drop any history fact on a compaction turn")
	assert.True(t, strings.HasPrefix(lastUser, "Write a compact working-state handoff"))
	for _, word := range []string{"constraints", "unresolved errors", "exact next action", "changed files"} {
		assert.Contains(t, lastUser, word, "guidance must name %s", word)
	}
}

// TestOverflowReductionCannotShrinkToolBulk is the counter-case: when the
// bulk sits inside tool results, the only plain run is small, replacing it
// does not shrink the request, and the router refuses to claim a reduction
// (ErrNoShrink). The full history is preserved and the client is asked to
// compact itself.
func TestOverflowReductionCannotShrinkToolBulk(t *testing.T) {
	bulk := factToolOKResult + " " + strings.Repeat("tool output line ", 60000)
	msgs := []any{
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Fix it. " + factConstraint + ". " + factFile}}},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": factToolOKID, "name": "Read", "input": map[string]any{"file_path": "config/nuri-models.yaml"}}}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": factToolOKID, "content": bulk}}},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": factToolErrID, "name": "Bash", "input": map[string]any{"command": "make vet"}}}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": factToolErrID, "content": factToolErr, "is_error": true}}},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Next: " + factPending}}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": factLatestIntent}}},
	}
	body, err := json.Marshal(map[string]any{"model": "auto", "max_tokens": 1024, "messages": msgs})
	require.NoError(t, err)
	env, err := translate.ParseAnthropic(body)
	require.NoError(t, err)
	before := env.ContextOverflowTokenEstimate()
	require.Greater(t, before, catalog.ContextWindowFor(policy.HandoverSummaryDefaultModel))

	// The only plain run is the two short dialogue turns, so the summarizer
	// input is tiny and the bulk survives untouched.
	input, apply := env.OverflowHistory()
	require.NotNil(t, input, "a plain run exists")
	require.Less(t, input.ContextOverflowTokenEstimate(), 200, "the summarized span is the short dialogue, not the tool bulk")
	reduced := apply(fakeSummaryText)
	require.NotNil(t, reduced)
	require.GreaterOrEqual(t, reduced.ContextOverflowTokenEstimate(), before, "the reduction cannot shrink a tool bulk")

	// Drive the real path: the router must not silently drop the tool
	// traffic.
	dispatcher := &taskStateDispatchProvider{}
	svc := newOverflowReductionService(t, dispatcher, "task-state-noreduce", policy.HandoverSummaryDefaultModel)
	ctx := router.WithStrategy(overflowAuthedCtx(uuid.NewString()), "task-state-noreduce")
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
	require.NoError(t, svc.ProxyMessages(ctx, body, rec, httpReq))
	require.NotNil(t, dispatcher.lastAnswer)
	sentFacts := survived(dispatcher.lastAnswer)
	require.Equal(t, 8, countSurviving(sentFacts), "the dispatched request keeps every fact")
	t.Logf("tool-bulk counter-case: estimate=%d messages=%d summaries=%d facts=%d", before,
		len(gjson.GetBytes(dispatcher.lastAnswer, "messages").Array()), dispatcher.summaries, countSurviving(sentFacts))
}

// BenchmarkOverflowHistorySelection is the reproducible cost of choosing the
// reducible run on an oversized session, the step that gates the trigger.
func BenchmarkOverflowHistorySelection(b *testing.B) {
	body := taskStateSession(12000, 13000)
	env, err := translate.ParseAnthropic(body)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		input, _ := env.OverflowHistory()
		if input == nil {
			b.Fatal("no reducible run")
		}
	}
}
