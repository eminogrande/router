package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/conversation"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/handover"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
	"weave-os/router/internal/usage"
)

const DefaultHandoverTimeout = 8 * time.Second

const DefaultHandoverMaxTokens = 800

const handoverInstruction = "Summarize the conversation so far in <= 800 tokens. " +
	"Preserve all decisions, file paths, code snippets, and the user's latest intent. " +
	"Output only the summary text — no preamble, no closing remark."

const DefaultCompactionMaxTokens = 4000

type ProviderSummarizer struct {
	plans     *policy.PlanResolver
	executor  *dispatch.Executor
	service   *Service
	strategy  router.Strategy
	timeout   time.Duration
	maxTokens int
}

func NewProviderSummarizer(plans *policy.PlanResolver, executor *dispatch.Executor, service *Service, strategy router.Strategy, timeout time.Duration) *ProviderSummarizer {
	if timeout <= 0 {
		timeout = DefaultHandoverTimeout
	}
	return &ProviderSummarizer{
		plans:     plans,
		executor:  executor,
		service:   service,
		strategy:  strategy,
		timeout:   timeout,
		maxTokens: DefaultHandoverMaxTokens,
	}
}

func (s *ProviderSummarizer) WithMaxTokens(n int) *ProviderSummarizer {
	if n > 0 {
		s.maxTokens = n
	}
	return s
}

func (s *ProviderSummarizer) Provider() string {
	return ""
}

func (s *Service) WithSummarizer(summarizer handover.Summarizer) *Service {
	if s.lifecycle == nil {
		s.lifecycle = &conversation.Lifecycle{}
	}
	s.lifecycle.SetSummarizer(summarizer)
	return s
}

var ErrEmptySummary = errors.New("handover: upstream returned no summary text")

var errSummaryAccessDenied = errors.New("handover: no authorized key for the selected summarizer provider")

func (s *ProviderSummarizer) Summarize(ctx context.Context, env *translate.RequestEnvelope, scope router.Request, access handover.SummarizerAccess) (string, handover.Usage, error) {
	request := policy.ResolutionRequest{
		Purpose:       policy.PurposeHandoverSummary,
		RouterRequest: summarizerRequest(scope, env),
	}
	deadline := s.now().Add(s.timeout)
	summaryCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var summaryErr error
	tried := make(map[string]struct{})
	for {
		if err := summaryCtx.Err(); err != nil {
			return "", handover.Usage{}, err
		}
		if !s.now().Before(deadline) {
			return "", handover.Usage{}, summaryFailure(summaryErr, context.DeadlineExceeded)
		}
		plan, err := s.resolve(summaryCtx, request)
		if err != nil {
			return "", handover.Usage{}, summaryFailure(summaryErr, err)
		}
		deadline = s.attemptDeadline(deadline, plan)
		target := plan.SelectedTarget().CatalogID
		if _, seen := tried[target]; seen {
			return "", handover.Usage{}, summaryFailure(summaryErr, errors.New("handover: summarizer made no route progress"))
		}
		tried[target] = struct{}{}
		text, usage, err := s.attempt(summaryCtx, env, access, plan, deadline)
		if err == nil {
			return text, usage, nil
		}
		summaryErr = err
		request.RouterRequest = excludingModel(request.RouterRequest, target)
	}
}

func summaryFailure(summaryErr, err error) error {
	if summaryErr != nil {
		return summaryErr
	}
	return err
}

func (s *ProviderSummarizer) attemptDeadline(deadline time.Time, plan policy.ResolvedPlan) time.Time {
	budget := plan.Budget().TimeoutMillis
	if budget <= 0 {
		return deadline
	}
	planDeadline := s.now().Add(time.Duration(budget) * time.Millisecond)
	if planDeadline.Before(deadline) {
		return planDeadline
	}
	return deadline
}

func (s *ProviderSummarizer) attempt(ctx context.Context, env *translate.RequestEnvelope, access handover.SummarizerAccess, plan policy.ResolvedPlan, deadline time.Time) (string, handover.Usage, error) {
	attemptCtx, allowed := s.targetAccess(ctx, access, plan.SelectedTarget().Provider)
	if !allowed {
		return "", handover.Usage{}, errSummaryAccessDenied
	}
	return s.run(attemptCtx, env, plan, handoverInstruction, s.maxTokens, deadline)
}

func (s *ProviderSummarizer) targetAccess(ctx context.Context, access handover.SummarizerAccess, provider string) (context.Context, bool) {
	if access == nil {
		return ctx, true
	}
	return access.SummaryContext(ctx, provider)
}

func (s *ProviderSummarizer) now() time.Time {
	var clock auth.Clock
	if s.service != nil {
		clock = s.service.clock
	}
	return clock.Now()
}

func singleAttemptPerCandidate(dispatch.Attempt, error) bool { return true }

func excludingModel(request router.Request, catalogID string) router.Request {
	excluded := cloneStringSet(request.Candidates.ExcludedModels)
	if excluded == nil {
		excluded = make(map[string]struct{}, 1)
	}
	excluded[catalogID] = struct{}{}
	request.Candidates.ExcludedModels = excluded
	return request
}

func summarizerRequest(scope router.Request, env *translate.RequestEnvelope) router.Request {
	request := router.Request{
		EnabledProviders: scope.EnabledProviders,
		Candidates: router.Candidates{
			ExcludedModels: scope.Candidates.ExcludedModels,
		},
		HasImages:               scope.HasImages,
		ImageCount:              scope.ImageCount,
		TranslationRequirements: scope.TranslationRequirements,
		GatewayProviders:        scope.GatewayProviders,
		CustomBindings:          scope.CustomBindings,
		PreferredProvider:       scope.PreferredProvider,
		PlanProviders:           scope.PlanProviders,
		ConversationMessages:    scope.ConversationMessages,
		PromptText:              scope.PromptText,
		RoutingKnobs:            scope.RoutingKnobs,
	}
	if env != nil {
		request.EstimatedInputTokens = env.ContextOverflowTokenEstimate()
	}
	return request
}

func (s *ProviderSummarizer) resolve(ctx context.Context, request policy.ResolutionRequest) (policy.ResolvedPlan, error) {
	if s.plans == nil || s.executor == nil {
		return policy.ResolvedPlan{}, errors.New("handover: summarizer has no plan resolver or executor")
	}
	if s.service == nil {
		return policy.ResolvedPlan{}, errors.New("handover: summarizer has no serving strategy")
	}
	request.RouterRequest = applySubscriptionExclusions(ctx, request.RouterRequest)
	decision, err := s.service.routeWithStrategy(ctx, s.strategy, request.RouterRequest)
	if err != nil {
		observability.FromContext(ctx).Warn("Summarizer routing failed", "purpose", string(request.Purpose), "err", err)
		return policy.ResolvedPlan{}, fmt.Errorf("handover: route summarizer: %w", err)
	}
	request.Selection = policy.CandidateSelection{RosterID: decision.Model}
	plan, err := s.plans.Resolve(request)
	if err != nil {
		observability.FromContext(ctx).Warn("Summarizer plan resolution failed", "purpose", string(request.Purpose), "err", err)
		return policy.ResolvedPlan{}, fmt.Errorf("handover: resolve plan: %w", err)
	}
	return plan, nil
}

func (s *ProviderSummarizer) Admits(ctx context.Context, env *translate.RequestEnvelope, scope router.Request) bool {
	if s.service == nil || env == nil {
		return false
	}
	request := applySubscriptionExclusions(ctx, summarizerRequest(scope, env))
	_, err := s.service.routeWithStrategy(ctx, s.strategy, request)
	return err == nil
}

func applySubscriptionExclusions(ctx context.Context, request router.Request) router.Request {
	if !subscriptionStateModelsEnabled(ctx) {
		return request
	}
	paidCtx := context.WithValue(ctx, subscriptionStateAllowedModelsKey{}, candidates.ModelSet(installationSubscriptionModelsWhenInactiveFromContext(ctx)))
	allowed := allowedModelsForRequest(paidCtx)
	request.Candidates.ExcludedModels = cloneStringSet(request.Candidates.ExcludedModels)
	if request.Candidates.ExcludedModels == nil {
		request.Candidates.ExcludedModels = make(map[string]struct{})
	}
	for _, model := range catalog.Models {
		if _, permitted := allowed[model.ID]; !permitted {
			request.Candidates.ExcludedModels[model.ID] = struct{}{}
		}
	}
	return request
}

func (s *ProviderSummarizer) run(ctx context.Context, env *translate.RequestEnvelope, plan policy.ResolvedPlan, instruction string, maxTokens int, deadline time.Time) (string, handover.Usage, error) {
	log := observability.FromContext(ctx)
	if env == nil {
		return "", handover.Usage{}, errors.New("handover: nil envelope")
	}
	if budget := plan.Budget().MaxOutputTokens; budget > 0 && budget < maxTokens {
		maxTokens = budget
	}
	callCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	var (
		text  string
		usage handover.Usage
	)
	transport := dispatch.Buffered{
		Reason: string(plan.Purpose()),
		Prepare: func(prepareCtx context.Context, attempt dispatch.Attempt) (providers.PreparedRequest, *http.Request, error) {
			return prepareSummaryCall(prepareCtx, env, attempt.Target, instruction, maxTokens)
		},
		Consume: func(_ context.Context, attempt dispatch.Attempt, resp *http.Response) (err error) {
			text, usage, err = summaryFromResponse(resp, attempt.Target)
			return err
		},
	}.Transport()
	transport.Terminal = singleAttemptPerCandidate
	result, err := s.executor.Run(callCtx, inference.InvocationRequest{Purpose: plan.Purpose(), RequestID: observability.RequestIDFromContext(ctx)}, plan, transport)
	if err != nil {
		log.Warn("Summarizer upstream call failed", "purpose", string(plan.Purpose()), "err", err, "model", plan.SelectedTarget().CatalogID, "provider", plan.SelectedTarget().Provider, "fallback_reason", result.Summary.FallbackReason)
		return "", handover.Usage{}, err
	}
	return text, usage, nil
}

func prepareSummaryCall(ctx context.Context, env *translate.RequestEnvelope, target inference.Target, instruction string, maxTokens int) (providers.PreparedRequest, *http.Request, error) {
	prep, path, err := buildSummaryRequestBody(env, target, instruction, maxTokens)
	if err != nil {
		return providers.PreparedRequest{}, nil, fmt.Errorf("build summary request: %w", err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(prep.Body))
	req.Header.Set("content-type", "application/json")
	return prep, req, nil
}

func summaryFromResponse(resp *http.Response, target inference.Target) (string, handover.Usage, error) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return "", handover.Usage{}, fmt.Errorf("handover: %w", &providers.UpstreamStatusError{Status: resp.StatusCode})
	}
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", handover.Usage{}, fmt.Errorf("read summary response: %w", err)
	}
	text, stopReason := extractSummaryText(respBody, target)
	if text == "" {
		return "", handover.Usage{}, ErrEmptySummary
	}
	switch stopReason {
	case "max_tokens", "model_context_window_exceeded", "length":
		return "", handover.Usage{}, fmt.Errorf("handover: summary truncated by %s", stopReason)
	}
	usage := extractSummaryUsage(respBody, target)
	usage.Model = target.CatalogID
	usage.Provider = target.Provider
	return text, usage, nil
}

func summaryChatProtocol(provider string) bool {
	return providers.FamilyFor(provider) == providers.FamilyOpenAICompat
}

func extractSummaryText(body []byte, target inference.Target) (string, string) {
	if !summaryChatProtocol(target.Provider) {
		return extractAnthropicAssistantText(body), jsonpath.GetBytes(body, "stop_reason").Str
	}
	if !jsonpath.ValidBytes(body) {
		return "", ""
	}
	choice := jsonpath.GetBytes(body, "choices.0")
	return strings.TrimSpace(choice.Get("message.content").String()), choice.Get("finish_reason").Str
}

func extractSummaryUsage(body []byte, target inference.Target) handover.Usage {
	if !summaryChatProtocol(target.Provider) {
		return extractAnthropicUsage(body)
	}
	if !jsonpath.ValidBytes(body) {
		return handover.Usage{}
	}
	facts := usage.ParseOpenAI(jsonpath.GetBytes(body, "usage"))
	return handover.Usage{
		InputTokens:   facts.Input.Value,
		OutputTokens:  facts.Output.Value,
		CacheCreation: facts.CacheWrite.Value,
		CacheRead:     facts.CacheRead.Value,
	}
}

func extractAnthropicUsage(body []byte) handover.Usage {
	if !jsonpath.ValidBytes(body) {
		return handover.Usage{}
	}
	facts := usage.ParseAnthropic(jsonpath.GetBytes(body, "usage"))
	return handover.Usage{
		InputTokens:     facts.Input.Value,
		OutputTokens:    facts.Output.Value,
		CacheCreation:   facts.CacheWrite.Value,
		CacheRead:       facts.CacheRead.Value,
		CacheCreation1h: facts.CacheWrite1h.Value,
		InferenceGeo:    string(facts.InferenceGeo),
	}
}

func buildSummaryRequestBody(env *translate.RequestEnvelope, target inference.Target, instruction string, maxTokens int) (providers.PreparedRequest, string, error) {
	opts := translate.EmitOptions{TargetModel: target.CatalogID, TargetProvider: target.Provider, Capabilities: router.Lookup(target.CatalogID)}
	var prep providers.PreparedRequest
	var err error
	path := "/v1/messages"
	if summaryChatProtocol(target.Provider) {
		path = "/v1/chat/completions"
		prep, err = env.PrepareOpenAI(nil, opts)
	} else {
		prep, err = env.PrepareAnthropic(nil, opts)
	}
	if err != nil {
		return providers.PreparedRequest{}, "", fmt.Errorf("prepare summary body: %w", err)
	}
	if prep.Headers == nil {
		prep.Headers = make(http.Header)
	}
	if !summaryChatProtocol(target.Provider) {
		prep.Headers.Set("anthropic-version", "2023-06-01")
	}
	body := prep.Body

	body, err = jsonpath.SetBytes(body, "model", target.CatalogID)
	if err != nil {
		return providers.PreparedRequest{}, "", fmt.Errorf("set model: %w", err)
	}
	body, err = jsonpath.SetBytes(body, "stream", false)
	if err != nil {
		return providers.PreparedRequest{}, "", fmt.Errorf("set stream: %w", err)
	}
	limitField := "max_tokens"
	if summaryChatProtocol(target.Provider) && jsonpath.GetBytes(body, "max_completion_tokens").Exists() {
		limitField = "max_completion_tokens"
	}
	body, err = jsonpath.SetBytes(body, limitField, maxTokens)
	if err != nil {
		return providers.PreparedRequest{}, "", fmt.Errorf("set %s: %w", limitField, err)
	}
	if limitField != "max_tokens" {
		body, _ = jsonpath.DeleteBytes(body, "max_tokens")
	}

	body, err = appendUserInstruction(body, instruction)
	if err != nil {
		return providers.PreparedRequest{}, "", fmt.Errorf("append instruction: %w", err)
	}

	for _, key := range []string{"tools", "tool_choice", "thinking", "context_management", "effort", "output_config", "metadata"} {
		body, _ = jsonpath.DeleteBytes(body, key)
	}

	prep.Body = body
	return prep, path, nil
}

func appendUserInstruction(body []byte, text string) ([]byte, error) {
	msg := map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": text},
		},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return jsonpath.SetRawBytes(body, "messages.-1", raw)
}

func extractAnthropicAssistantText(body []byte) string {
	if !jsonpath.ValidBytes(body) {
		return ""
	}
	content := jsonpath.GetBytes(body, "content")
	if !content.IsArray() {
		return ""
	}
	var out bytes.Buffer
	content.ForEach(func(_, block jsonpath.Result) bool {
		if block.Get("type").String() != "text" {
			return true
		}
		text := block.Get("text").String()
		if text == "" {
			return true
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(text)
		return true
	})
	return out.String()
}

var _ handover.Summarizer = (*ProviderSummarizer)(nil)
