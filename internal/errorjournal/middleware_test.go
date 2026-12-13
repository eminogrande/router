package errorjournal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

type capturedWriter struct {
	events []Event
}

func (w *capturedWriter) Record(_ context.Context, event Event) {
	w.events = append(w.events, event)
}

func newTestEngine(writer Writer, handler gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Middleware(writer))
	engine.POST("/v1/chat/completions", handler)
	engine.POST("/v1/messages", handler)
	return engine
}

func TestMiddlewareRecordsClientVisibleErrors(t *testing.T) {
	writer := &capturedWriter{}
	engine := newTestEngine(writer, func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{"error": gin.H{"message": "Upstream returned no assistant output."}})
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil)
	engine.ServeHTTP(recorder, request)

	if len(writer.events) != 1 {
		t.Fatalf("expected one journal event, got %d", len(writer.events))
	}
	event := writer.events[0]
	if !event.ClientSaw {
		t.Fatal("client saw the 502, so client_saw must be true")
	}
	if event.ErrorClass != ClassEmptyAnswer {
		t.Fatalf("class = %q, want %q", event.ErrorClass, ClassEmptyAnswer)
	}
	if event.Ingress != "openai" {
		t.Fatalf("ingress = %q", event.Ingress)
	}
	if event.UpstreamStatus != http.StatusBadGateway {
		t.Fatalf("status = %d", event.UpstreamStatus)
	}
	if event.Message == "" {
		t.Fatal("message must be captured from the error body")
	}
}

func TestMiddlewareSkipsSuccessfulResponses(t *testing.T) {
	writer := &capturedWriter{}
	engine := newTestEngine(writer, func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil))

	if len(writer.events) != 0 {
		t.Fatalf("successful turns must not be journaled, got %+v", writer.events)
	}
}

func TestMiddlewareRecordsTurnFailuresTheClientNeverSawAsError(t *testing.T) {
	writer := &capturedWriter{}
	engine := newTestEngine(writer, func(c *gin.Context) {
		RecorderFromContext(c.Request.Context()).Set(Facts{
			SessionKey:     "session",
			RequestedModel: "claude-opus-5",
			RoutedModel:    "minimax/minimax-m4",
			Provider:       "minimax",
			ErrorClass:     ClassRefusal,
			FailureOwner:   "provider",
			UpstreamStatus: 200,
			DurationMs:     900,
			Message:        "model refused the request",
			Failed:         true,
		})
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil))

	if len(writer.events) != 1 {
		t.Fatalf("turn failures must be journaled, got %d", len(writer.events))
	}
	event := writer.events[0]
	if event.ClientSaw {
		t.Fatal("client received 200, so client_saw must be false")
	}
	if event.ErrorClass != ClassRefusal || event.Provider != "minimax" || event.RoutedModel != "minimax/minimax-m4" {
		t.Fatalf("recorder facts must reach the journal: %+v", event)
	}
	if event.Ingress != "anthropic" {
		t.Fatalf("ingress = %q", event.Ingress)
	}
	if event.DurationMs != 900 {
		t.Fatalf("duration = %d", event.DurationMs)
	}
}

func TestMiddlewareRecordsUnknownRoutesWithoutBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	writer := &capturedWriter{}
	engine := gin.New()
	engine.Use(Middleware(writer))

	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/definitely-not-a-route", nil))

	if len(writer.events) != 1 {
		t.Fatalf("unknown routes must be journaled, got %d events", len(writer.events))
	}
	if writer.events[0].ErrorClass != ClassNotFound {
		t.Fatalf("class = %q, want %q", writer.events[0].ErrorClass, ClassNotFound)
	}
	if writer.events[0].Message == "" {
		t.Fatal("a route error with no captured body must still carry a message")
	}
	if Origin(writer.events[0]) != OriginExternal {
		t.Fatalf("unknown route origin = %q", Origin(writer.events[0]))
	}
}

func TestMiddlewareRecordsAuthRejections(t *testing.T) {
	writer := &capturedWriter{}
	engine := newTestEngine(writer, func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": gin.H{"message": "invalid api key"}})
	})

	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil))

	if len(writer.events) != 1 || writer.events[0].ErrorClass != ClassAuthRejected {
		t.Fatalf("auth rejections must be journaled: %+v", writer.events)
	}
}
