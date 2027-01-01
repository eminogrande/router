package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/gin-gonic/gin"
)

const (
	debugCallsDefaultLimit = 50
	debugCallsMaxLimit     = 200
	debugCallsDefaultHours = 24
	debugCallsMaxHours     = 168
	debugCallsMaxFilterLen = 128
)

func DebugCallsHandler(reader turnrecord.DebugCallsReader, now func() time.Time) gin.HandlerFunc {
	if now == nil {
		now = time.Now
	}
	return func(c *gin.Context) {
		query, ok := parseDebugCallsQuery(c, now())
		if !ok {
			return
		}
		allInstallations, installationID, scopeOK := metricsScope(c)
		if !scopeOK {
			return
		}
		if allInstallations {
			query.InstallationID = ""
		} else {
			query.InstallationID = installationID
		}
		if reader == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "debug calls unavailable"})
			return
		}
		result, err := reader.DebugCalls(c.Request.Context(), query)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch debug calls."})
			return
		}
		c.JSON(http.StatusOK, newDebugCallsResponse(query, result))
	}
}

func parseDebugCallsQuery(c *gin.Context, to time.Time) (turnrecord.DebugCallsQuery, bool) {
	limit := debugCallsDefaultLimit
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > debugCallsMaxLimit {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "limit must be between 1 and 200"})
			return turnrecord.DebugCallsQuery{}, false
		}
		limit = n
	}
	hours := debugCallsDefaultHours
	if raw := c.Query("since_hours"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > debugCallsMaxHours {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "since_hours must be between 1 and 168"})
			return turnrecord.DebugCallsQuery{}, false
		}
		hours = n
	}
	status := c.DefaultQuery("status", "all")
	switch status {
	case "all", "failed", "rescued", "answered":
	default:
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "status must be all, failed, rescued or answered"})
		return turnrecord.DebugCallsQuery{}, false
	}
	provider := strings.TrimSpace(c.Query("provider"))
	model := strings.TrimSpace(c.Query("model"))
	if len(provider) > debugCallsMaxFilterLen || len(model) > debugCallsMaxFilterLen {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "provider and model filters are too long"})
		return turnrecord.DebugCallsQuery{}, false
	}
	to = to.UTC()
	return turnrecord.DebugCallsQuery{
		From:     to.Add(-time.Duration(hours) * time.Hour),
		To:       to,
		Limit:    limit,
		Status:   status,
		Provider: provider,
		Model:    model,
	}, true
}

func debugSafeCode(value string) string {
	if value == "" {
		return ""
	}
	if len(value) > 64 {
		return "other"
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.' || r == ':':
		default:
			return "other"
		}
	}
	return value
}

type debugCallsResponse struct {
	Status     string            `json:"status"`
	Provider   string            `json:"provider"`
	Model      string            `json:"model"`
	SinceHours int               `json:"since_hours"`
	Limit      int               `json:"limit"`
	From       time.Time         `json:"from"`
	To         time.Time         `json:"to"`
	Summary    debugCallsSummary `json:"summary"`
	Calls      []debugCallsCall  `json:"calls"`
}

type debugCallsSummary struct {
	TotalCalls               int64             `json:"total_calls"`
	Answered                 int64             `json:"answered"`
	Rescued                  int64             `json:"rescued"`
	FailedUnanswered         int64             `json:"failed_unanswered"`
	DistinctModels           int               `json:"distinct_models"`
	TopModel                 string            `json:"top_model"`
	TopModelConcentrationPct float64           `json:"top_model_concentration_pct"`
	ModelDistribution        []debugModelShare `json:"model_distribution"`
	ErrorClasses             []debugClassCount `json:"error_classes"`
	FailureReasons           []debugClassCount `json:"failure_reasons"`
}

type debugModelShare struct {
	Model    string  `json:"model"`
	Provider string  `json:"provider"`
	Calls    int64   `json:"calls"`
	SharePct float64 `json:"share_pct"`
}

type debugClassCount struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

type debugCallsCall struct {
	Timestamp            time.Time          `json:"timestamp"`
	RequestID            string             `json:"request_id"`
	SessionID            string             `json:"session_id"`
	Surface              string             `json:"surface"`
	Endpoint             string             `json:"endpoint"`
	RequestedModel       string             `json:"requested_model"`
	TurnType             string             `json:"turn_type"`
	Strategy             string             `json:"strategy"`
	DecisionReason       string             `json:"decision_reason"`
	PredictedLabel       string             `json:"predicted_label"`
	PinTier              string             `json:"pin_tier"`
	PlannedModel         string             `json:"planned_model"`
	PlannedProvider      string             `json:"planned_provider"`
	ServedModel          string             `json:"served_model"`
	ServedProvider       string             `json:"served_provider"`
	AttemptCount         int                `json:"attempt_count"`
	Attempts             []debugCallAttempt `json:"attempts"`
	Rescued              bool               `json:"rescued"`
	Answered             bool               `json:"answered"`
	Outcome              string             `json:"outcome"`
	StatusCode           int                `json:"status_code"`
	ErrorClass           string             `json:"error_class"`
	FailureReason        string             `json:"failure_reason"`
	FailureOwner         string             `json:"failure_owner"`
	StopReason           string             `json:"stop_reason"`
	UpstreamFinishReason string             `json:"upstream_finish_reason"`
	RefusalClass         string             `json:"refusal_class"`
	LatencyMs            int64              `json:"latency_ms"`
	InputTokens          int64              `json:"input_tokens"`
	OutputTokens         int64              `json:"output_tokens"`
}

type debugCallAttempt struct {
	AttemptIndex  int    `json:"attempt_index"`
	Model         string `json:"model"`
	Provider      string `json:"provider"`
	Outcome       string `json:"outcome"`
	ErrorClass    string `json:"error_class"`
	FailureReason string `json:"failure_reason"`
	StatusCode    int    `json:"status_code"`
	LatencyMs     int64  `json:"latency_ms"`
}

func newDebugCallsResponse(q turnrecord.DebugCallsQuery, result turnrecord.DebugCallsResult) debugCallsResponse {
	summary := debugCallsSummary{
		TotalCalls:               result.Summary.TotalCalls,
		Answered:                 result.Summary.Answered,
		Rescued:                  result.Summary.Rescued,
		FailedUnanswered:         result.Summary.FailedUnanswered,
		DistinctModels:           result.Summary.DistinctModels,
		TopModel:                 result.Summary.TopModel,
		TopModelConcentrationPct: result.Summary.TopModelConcentrationPct,
		ModelDistribution:        make([]debugModelShare, 0, len(result.Summary.ModelDistribution)),
		ErrorClasses:             make([]debugClassCount, 0, len(result.Summary.ErrorClasses)),
		FailureReasons:           make([]debugClassCount, 0, len(result.Summary.FailureReasons)),
	}
	for _, m := range result.Summary.ModelDistribution {
		summary.ModelDistribution = append(summary.ModelDistribution, debugModelShare{Model: m.Model, Provider: m.Provider, Calls: m.Calls, SharePct: m.SharePct})
	}
	for _, e := range result.Summary.ErrorClasses {
		summary.ErrorClasses = append(summary.ErrorClasses, debugClassCount{Name: debugSafeCode(e.Name), Count: e.Count})
	}
	for _, f := range result.Summary.FailureReasons {
		summary.FailureReasons = append(summary.FailureReasons, debugClassCount{Name: debugSafeCode(f.Name), Count: f.Count})
	}
	return debugCallsResponse{
		Status:     q.Status,
		Provider:   q.Provider,
		Model:      q.Model,
		SinceHours: int(q.To.Sub(q.From) / time.Hour),
		Limit:      q.Limit,
		From:       q.From,
		To:         q.To,
		Summary:    summary,
		Calls:      debugCallsList(result.Calls),
	}
}

func debugCallsList(calls []turnrecord.DebugCall) []debugCallsCall {
	out := make([]debugCallsCall, 0, len(calls))
	for _, call := range calls {
		outcome := "failed"
		if call.Answered {
			outcome = "answered"
		}
		out = append(out, debugCallsCall{
			Timestamp:            call.Timestamp,
			RequestID:            call.RequestID,
			SessionID:            call.SessionID,
			Surface:              call.Surface,
			Endpoint:             call.Endpoint,
			RequestedModel:       call.RequestedModel,
			TurnType:             call.TurnType,
			Strategy:             call.Strategy,
			DecisionReason:       call.DecisionReason,
			PredictedLabel:       call.PredictedLabel,
			PinTier:              call.PinTier,
			PlannedModel:         call.PlannedModel,
			PlannedProvider:      call.PlannedProvider,
			ServedModel:          call.ServedModel,
			ServedProvider:       call.ServedProvider,
			AttemptCount:         call.AttemptCount,
			Attempts:             debugCallsAttempts(call.Attempts),
			Rescued:              call.Rescued,
			Answered:             call.Answered,
			Outcome:              outcome,
			StatusCode:           call.StatusCode,
			ErrorClass:           debugSafeCode(call.ErrorClass),
			FailureReason:        debugSafeCode(call.FailureReason),
			FailureOwner:         debugSafeCode(call.FailureOwner),
			StopReason:           debugSafeCode(call.StopReason),
			UpstreamFinishReason: debugSafeCode(call.UpstreamFinishReason),
			RefusalClass:         debugRefusalClass(call.ErrorClass, call.StopReason),
			LatencyMs:            call.LatencyMs,
			InputTokens:          call.InputTokens,
			OutputTokens:         call.OutputTokens,
		})
	}
	return out
}

func debugCallsAttempts(attempts []turnrecord.DebugCallAttempt) []debugCallAttempt {
	if len(attempts) == 0 {
		return []debugCallAttempt{}
	}
	out := make([]debugCallAttempt, 0, len(attempts))
	for _, attempt := range attempts {
		out = append(out, debugCallAttempt{
			AttemptIndex:  attempt.AttemptIndex,
			Model:         attempt.Model,
			Provider:      attempt.Provider,
			Outcome:       debugSafeCode(attempt.Outcome),
			ErrorClass:    debugSafeCode(attempt.ErrorClass),
			FailureReason: debugSafeCode(attempt.FailureReason),
			StatusCode:    attempt.StatusCode,
			LatencyMs:     attempt.LatencyMs,
		})
	}
	return out
}

func debugRefusalClass(errorClass, stopReason string) string {
	if errorClass == "refusal" || stopReason == "refusal" {
		return "model"
	}
	if errorClass == "routing_refused" || errorClass == "funding_refused" {
		return "router"
	}
	if errorClass == "" {
		return "none"
	}
	return "other"
}
