package paymentedge

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"sync"
	"time"

	"weave-os/router/internal/requestcontext"
)

const freePath = "/v1/free/chat/completions"

type chatInput struct {
	Model    string `json:"model"`
	Messages []struct {
		Role       string  `json:"role"`
		Content    *string `json:"content"`
		ToolCallID string  `json:"tool_call_id,omitempty"`
		ToolCalls  []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls,omitempty"`
	} `json:"messages"`
	Tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string         `json:"name"`
			Description string         `json:"description,omitempty"`
			Parameters  map[string]any `json:"parameters"`
		} `json:"function"`
	} `json:"tools,omitempty"`
	MaxTokens int  `json:"max_tokens"`
	Stream    bool `json:"stream"`
}

func (in *chatInput) valid() bool {
	if in.Stream || len(in.Messages) == 0 || len(in.Tools) > 12 || in.MaxTokens < 0 {
		return false
	}
	for _, m := range in.Messages {
		switch m.Role {
		case "system", "user", "assistant", "tool":
		default:
			return false
		}
		for _, call := range m.ToolCalls {
			if m.Role != "assistant" || call.Type != "function" || call.Function.Name == "" {
				return false
			}
		}
	}
	for _, tool := range in.Tools {
		if tool.Type != "function" || tool.Function.Name == "" {
			return false
		}
	}
	return true
}

// One process-wide ceiling even behind a reverse proxy. Never trust forwarded IP headers.
type chatLimit struct {
	mu     sync.Mutex
	until  time.Time
	total  int
	counts map[string]int
}

func (l *chatLimit) allow(addr string) bool {
	peer, _, _ := net.SplitHostPort(addr)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !now.Before(l.until) {
		l.until = now.Add(time.Minute)
		l.total = 0
		l.counts = make(map[string]int)
	}
	if l.total >= 60 || l.counts[peer] >= 10 {
		return false
	}
	l.total++
	l.counts[peer]++
	return true
}

// WithFreeChat sponsors a small chat request through the normal metered pipeline.
// Use a dedicated installation restricted to one model and a hard spend limit.
func WithFreeChat(next http.Handler, key, model, paidKey string) http.Handler {
	if key == "" && model == "" {
		return next
	}
	if !isRouterCredential(key) || key == paidKey || !regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.:-]+$`).MatchString(model) {
		panic("free chat needs a dedicated router key and a single provider/model")
	}
	var limit chatLimit
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != freePath {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !limit.allow(r.RemoteAddr) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 24<<10))
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		var in chatInput
		if json.Unmarshal(raw, &in) != nil || !in.valid() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		in.Model = model
		if in.MaxTokens == 0 || in.MaxTokens > 256 {
			in.MaxTokens = 256
		}
		// Construct from scratch so client credentials, query options, trailers, routing
		// overrides and provider-specific parameters cannot travel with the sponsor key.
		data, err := json.Marshal(in)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "/v1/chat/completions", bytes.NewReader(data))
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		req.RemoteAddr, req.TLS, req.Host, req.RequestURI = r.RemoteAddr, r.TLS, r.Host, req.URL.Path
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Weave-Router-Key", key)
		req.Header.Set(requestcontext.AllowedModelsHeader, model)
		req.Header.Set(requestcontext.ForceModelHeader, model)
		next.ServeHTTP(w, req)
	})
}
