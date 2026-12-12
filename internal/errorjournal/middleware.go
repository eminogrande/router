package errorjournal

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/requestcontext"

	"github.com/gin-gonic/gin"
)

const maxCapturedBodyBytes = 2048

func Middleware(writer Writer) gin.HandlerFunc {
	if writer == nil {
		writer = Noop()
	}
	return func(c *gin.Context) {
		recorder := &Recorder{}
		c.Request = c.Request.WithContext(WithRecorder(c.Request.Context(), recorder))
		captured := &bodyCapture{ResponseWriter: c.Writer}
		c.Writer = captured
		started := time.Now()

		c.Next()

		c.Writer = captured.ResponseWriter
		status := captured.Status()
		facts := recorder.Snapshot()
		if status < http.StatusBadRequest && !facts.Failed {
			return
		}
		message := facts.Message
		if message == "" {
			message = messageFromBody(captured.body)
		}
		if message == "" {
			message = http.StatusText(status)
		}
		class := facts.ErrorClass
		if class == "" {
			class = ClassForResponse(status, c.Request.URL.Path, message)
		}
		header := captured.Header()
		event := Event{
			Timestamp:      started.UTC(),
			RequestID:      observability.RequestIDFromContext(c.Request.Context()),
			SessionKey:     facts.SessionKey,
			APIKeyID:       requestcontext.APIKeyIDFromContext(c.Request.Context()),
			Ingress:        IngressForPath(c.Request.URL.Path),
			RequestedModel: facts.RequestedModel,
			RoutedModel:    firstNonEmpty(facts.RoutedModel, header.Get(requestcontext.HeaderRouterModel)),
			Provider:       firstNonEmpty(facts.Provider, header.Get(requestcontext.HeaderRouterProvider)),
			ErrorClass:     class,
			FailureOwner:   facts.FailureOwner,
			UpstreamStatus: firstNonZero(facts.UpstreamStatus, status),
			ClientSaw:      status >= http.StatusBadRequest,
			DurationMs:     firstNonZeroInt64(facts.DurationMs, time.Since(started).Milliseconds()),
			Message:        message,
		}
		writer.Record(c.Request.Context(), event)
	}
}

type bodyCapture struct {
	gin.ResponseWriter
	body []byte
}

func (w *bodyCapture) Write(data []byte) (int, error) {
	w.capture(data)
	return w.ResponseWriter.Write(data)
}

func (w *bodyCapture) WriteString(s string) (int, error) {
	w.capture([]byte(s))
	return w.ResponseWriter.WriteString(s)
}

func (w *bodyCapture) capture(data []byte) {
	if len(w.body) >= maxCapturedBodyBytes {
		return
	}
	remaining := maxCapturedBodyBytes - len(w.body)
	if len(data) > remaining {
		data = data[:remaining]
	}
	w.body = append(w.body, data...)
}

func messageFromBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload struct {
		Error            json.RawMessage `json:"error"`
		Message          string          `json:"message"`
		Detail           string          `json:"detail"`
		ErrorDescription string          `json:"error_description"`
	}
	if json.Unmarshal(body, &payload) == nil {
		if text := errorText(payload.Error); text != "" {
			return text
		}
		for _, candidate := range []string{payload.Message, payload.Detail, payload.ErrorDescription} {
			if strings.TrimSpace(candidate) != "" {
				return candidate
			}
		}
	}
	return string(body)
}

func errorText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var object struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	}
	if json.Unmarshal(raw, &object) == nil {
		for _, candidate := range []string{object.Message, object.Type, object.Code} {
			if strings.TrimSpace(candidate) != "" {
				return candidate
			}
		}
	}
	return ""
}

func ClassForResponse(status int, path, message string) string {
	if status == http.StatusNotFound && !strings.Contains(path, "/models/") {
		return ClassNotFound
	}
	return ClassFromStatus(status, message)
}

func IngressForPath(path string) string {
	switch {
	case strings.HasPrefix(path, "/v1/messages"), strings.HasPrefix(path, "/v1/route/handoff"):
		return "anthropic"
	case strings.HasPrefix(path, "/v1/chat/completions"), strings.HasPrefix(path, "/v1/responses"), strings.HasPrefix(path, "/v1/images"):
		return "openai"
	case strings.HasPrefix(path, "/v1beta/models"), strings.Contains(path, "generateContent"), strings.HasPrefix(path, "/v1internal"):
		return "gemini"
	default:
		return "other"
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func firstNonZero(values ...int) int {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func firstNonZeroInt64(values ...int64) int64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}
