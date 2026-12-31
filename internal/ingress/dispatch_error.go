package ingress

import (
	"log/slog"
	"strconv"

	"weave-os/router/internal/observability/logsafe"
	"weave-os/router/internal/refusal"
)

type DispatchErrorKind int

const (
	DispatchErrorNone DispatchErrorKind = iota
	DispatchErrorUpstreamStatus
	DispatchErrorNotImplemented
	DispatchErrorProviderNotConfigured
	DispatchErrorAnthropicFederationUnavailable
	DispatchErrorRequestNotJSONObject
	DispatchErrorResponsesChatCompletionsBody
	DispatchErrorNoEligibleProvider
	DispatchErrorAllowlistEmptiesPool
	DispatchErrorContextWindowExceeded
	DispatchErrorImageLimitExceeded
	DispatchErrorInvalidRoutingKnobs
	_
	DispatchErrorHMMUnavailable
	DispatchErrorPolicyUnavailable
	DispatchErrorClusterUnavailable
	DispatchErrorCreditsExhausted
	DispatchErrorSubscriptionPoolExhausted
	DispatchErrorSubscriptionPoolUnavailable
	DispatchErrorSubscriptionPoolThrottled
	DispatchErrorTranslationIntrinsicallyIncompatible
	DispatchErrorTranslationProviderUnavailable
	DispatchErrorUserSpendLimitReached
	DispatchErrorSpendLimitUnavailable
	DispatchErrorAnthropicCacheControlInvalid
	DispatchErrorForcedModelExcluded
	DispatchErrorForcedModelUnknown
	DispatchErrorPassthroughModelUnknown
	DispatchErrorForcedClusterUnsupportedStrategy
	DispatchErrorForcedClusterUnservable
	DispatchErrorRoutedModelIncompatible
	DispatchErrorGatewayServesNoModel
	DispatchErrorNoRoutableModels
	DispatchErrorPlanTargetMismatch
	DispatchErrorPlanOverrideRejected
	DispatchErrorPlanUnresolvable
	DispatchErrorPolicyPinUnavailable
	DispatchErrorHandoff
	DispatchErrorProductIneligible
	DispatchErrorClassifierHistory
	DispatchErrorClassifierInputTooLong
	DispatchErrorClassifierUnavailable
	DispatchErrorSpendCapReached
	DispatchErrorSubscriptionClientAppRefused
	DispatchErrorDecisionModelUnavailable
	DispatchErrorCompactionUnservable
	DispatchErrorClaudeEnterpriseOnly
	DispatchErrorWeaveCreditsDisabled
	DispatchErrorSubscriptionUnavailableForTurn
	DispatchErrorNoEligibleArm
	DispatchErrorToolSchemaTooLarge
	DispatchErrorCapacityExhausted
	DispatchErrorCapacityOutcomeUnknown
)

type ContextOverflowDetail struct {
	Model          string `json:"model"`
	Provider       string `json:"provider"`
	ContextWindow  int    `json:"context_window,omitempty"`
	EstimateTokens int    `json:"estimate_tokens,omitempty"`
	MaxTokens      int    `json:"max_tokens,omitempty"`
	UpstreamTokens int    `json:"upstream_tokens,omitempty"`
	UpstreamLimit  int    `json:"upstream_limit,omitempty"`
}

type DispatchErrorClass struct {
	Kind            DispatchErrorKind
	Status          int
	Message         string
	RetryAfter      bool
	NoClientRetry   bool
	LogLevel        string
	LogMessage      string
	Refusal         *refusal.Contract
	ContextOverflow *ContextOverflowDetail
}

func (k DispatchErrorKind) IsClientError() bool {
	switch k {
	case DispatchErrorClassifierHistory, DispatchErrorClassifierInputTooLong:
		return true
	case DispatchErrorRequestNotJSONObject, DispatchErrorResponsesChatCompletionsBody, DispatchErrorNoEligibleProvider, DispatchErrorAllowlistEmptiesPool, DispatchErrorContextWindowExceeded, DispatchErrorImageLimitExceeded, DispatchErrorInvalidRoutingKnobs, DispatchErrorTranslationIntrinsicallyIncompatible, DispatchErrorAnthropicCacheControlInvalid, DispatchErrorForcedModelExcluded, DispatchErrorForcedModelUnknown, DispatchErrorPassthroughModelUnknown, DispatchErrorForcedClusterUnsupportedStrategy, DispatchErrorForcedClusterUnservable, DispatchErrorGatewayServesNoModel, DispatchErrorNoRoutableModels, DispatchErrorPlanOverrideRejected, DispatchErrorProductIneligible, DispatchErrorSubscriptionClientAppRefused, DispatchErrorNoEligibleArm, DispatchErrorToolSchemaTooLarge:
		return true
	default:
		return false
	}
}

func LogDispatchErrorClass(log *slog.Logger, cls DispatchErrorClass, err error) {
	attrs := []any{"err", logsafe.Error(err)}
	if d := cls.ContextOverflow; d != nil {
		attrs = append(attrs,
			"model", d.Model, "provider", d.Provider,
			"context_window", d.ContextWindow, "estimate_tokens", d.EstimateTokens,
			"max_tokens", d.MaxTokens, "upstream_tokens", d.UpstreamTokens, "upstream_limit", d.UpstreamLimit)
	}
	switch cls.LogLevel {
	case "warn":
		log.Warn(cls.LogMessage, attrs...)
	case "error":
		log.Error(cls.LogMessage, attrs...)
	}
}

type ErrorVocabulary struct {
	Classify        func(error) (DispatchErrorClass, bool)
	TerminalMessage func(error) string
}

const OpenAIContextOverflowCode = "context_length_exceeded"

const (
	CapacityExhaustedCode      = "capacity_exhausted"
	CapacityOutcomeUnknownCode = "upstream_outcome_unknown"
)

var capacitySignalCodes = map[DispatchErrorKind]string{
	DispatchErrorCapacityExhausted:      CapacityExhaustedCode,
	DispatchErrorCapacityOutcomeUnknown: CapacityOutcomeUnknownCode,
}

const CapacityRetryAfterSeconds = 10

func IsCapacitySignal(kind DispatchErrorKind) bool {
	_, ok := capacitySignalCodes[kind]
	return ok
}

func OpenAIErrorCode(kind DispatchErrorKind) string {
	if kind == DispatchErrorContextWindowExceeded {
		return OpenAIContextOverflowCode
	}
	return capacitySignalCodes[kind]
}

func RetryAfterHeader(cls DispatchErrorClass) string {
	if IsCapacitySignal(cls.Kind) {
		return strconv.Itoa(CapacityRetryAfterSeconds)
	}
	return "1"
}
