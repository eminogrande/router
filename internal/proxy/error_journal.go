package proxy

import (
	"context"
	"errors"
	"net/http"

	"weave-os/router/internal/errorjournal"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/telemetry/turnrecord"
)

var journalSkippedClasses = map[turnrecord.TurnErrorClass]bool{
	turnrecord.TurnErrorMaxTokens:      true,
	turnrecord.TurnErrorClientCanceled: true,
}

func recordErrorJournal(ctx context.Context, writer errorjournal.Writer, p turnrecord.InsertTelemetryParams) {
	if writer == nil || journalSkippedClasses[p.ErrorClass] {
		return
	}
	status := int(p.UpstreamStatusCode)
	class := string(p.ErrorClass)
	message := ""
	if trace := attemptTraceFromContext(ctx); trace != nil {
		if last, ok := trace.LastFailure(); ok && last.Err != nil {
			message = last.Err.Error()
			if text := redactedUpstreamErrorText(last.Err); text != "" {
				message += ": " + text
			}
			if status == 0 {
				status = upstreamStatus(last.Err)
			}
			if errors.Is(last.Err, providers.ErrUpstreamEmptyCompletion) {
				class = errorjournal.ClassEmptyAnswer
			}
		}
	}
	if class == "" && status < http.StatusBadRequest {
		return
	}
	if message == "" {
		message = p.DecisionReason
	}
	if message == "" {
		message = class
	}
	facts := errorjournal.Facts{
		SessionKey:     string(p.SessionKey),
		RequestedModel: p.RequestedModel,
		RoutedModel:    p.DecisionModel,
		Provider:       p.DecisionProvider,
		ErrorClass:     class,
		FailureOwner:   string(p.FailureOwner),
		UpstreamStatus: status,
		DurationMs:     p.TotalLatencyMs,
		Message:        message,
		Failed:         true,
	}
	if recorder := errorjournal.RecorderFromContext(ctx); recorder != nil {
		recorder.Set(facts)
		return
	}
	writer.Record(ctx, errorjournal.Event{
		Timestamp:      p.Timestamp,
		RequestID:      p.RequestID,
		SessionKey:     facts.SessionKey,
		APIKeyID:       p.APIKeyID,
		Ingress:        "other",
		RequestedModel: facts.RequestedModel,
		RoutedModel:    facts.RoutedModel,
		Provider:       facts.Provider,
		ErrorClass:     facts.ErrorClass,
		FailureOwner:   facts.FailureOwner,
		UpstreamStatus: facts.UpstreamStatus,
		ClientSaw:      false,
		DurationMs:     facts.DurationMs,
		Message:        facts.Message,
	})
}
