package paymentedge

import (
	"io"
	"net/http"
	"strconv"
	"time"

	"weave-os/router/internal/requestcontext"
)

type freeChatResponse struct {
	http.ResponseWriter
	handled    bool
	sponsor    *requestcontext.ChatSponsorship
	retryAfter time.Duration
}

func (w *freeChatResponse) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *freeChatResponse) WriteHeader(code int) {
	if w.handled {
		return
	}
	if code < http.StatusBadRequest {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.handled = true
	seconds, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || seconds < 1 || seconds > 3600 {
		seconds = 2
	}
	for name := range w.Header() {
		if name != "X-Request-Id" && name != "X-Content-Type-Options" {
			delete(w.Header(), name)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if w.sponsor != nil {
		w.retryAfter = w.sponsor.RetryAfter()
	}
	if code == http.StatusTooManyRequests && w.retryAfter == 0 {
		w.retryAfter = time.Duration(seconds) * time.Second
	}
	if w.retryAfter > 0 {
		writeFreeChatBusy(w.ResponseWriter, w.retryAfter)
		return
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	w.Header().Set("Content-Type", "application/json")
	if code != http.StatusBadGateway {
		code = http.StatusServiceUnavailable
	}
	w.ResponseWriter.WriteHeader(code)
	_, _ = io.WriteString(w.ResponseWriter, `{"error":{"message":"Free chat is temporarily unavailable. Please wait and retry.","type":"api_error","code":"free_chat_unavailable"}}`)
}

func (w *freeChatResponse) Write(p []byte) (int, error) {
	if w.handled {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}
