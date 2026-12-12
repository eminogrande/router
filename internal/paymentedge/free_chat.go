package paymentedge

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router/catalog"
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
		if (m.Content == nil && len(m.ToolCalls) == 0) || (m.Role == "tool" && m.ToolCallID == "") {
			return false
		}
		for _, call := range m.ToolCalls {
			if m.Role != "assistant" || call.ID == "" || call.Type != "function" || call.Function.Name == "" {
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

func WithFreeChat(next http.Handler, key, model, paidKey string, db PostgresDB) http.Handler {
	if key == "" && model == "" {
		return next
	}
	// ByID also resolves dated variants; sponsorship requires the exact catalog ID.
	entry, known := catalog.ByID(model)
	if db == nil || !isRouterCredential(key) || !isRouterCredential(paidKey) || key == paidKey || !known || entry.ID != model || !strings.Contains(model, "/") {
		panic("free chat needs PostgreSQL, distinct sponsor and paid router keys, and an exact catalog provider/model")
	}
	sponsorHash, paidHash := auth.HashAPIKeySHA256(key), auth.HashAPIKeySHA256(paidKey)
	var limit chatLimit
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if presentsSponsor(r, key) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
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
		data, err := json.Marshal(in)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		const path = "/v1/chat/completions"
		req := (&http.Request{
			Method: http.MethodPost, URL: &url.URL{Path: path}, RequestURI: path,
			Proto: r.Proto, ProtoMajor: r.ProtoMajor, ProtoMinor: r.ProtoMinor,
			RemoteAddr: r.RemoteAddr, TLS: r.TLS, Host: r.Host, Header: make(http.Header),
			Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)),
			GetBody: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		}).WithContext(r.Context())
		req.Header.Set("Content-Type", "application/json")
		if !reserveFreeChat(r.Context(), db, sponsorHash, paidHash, model) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		req.Header.Set(auth.RouterKeyHeader, key)
		req.Header.Set(requestcontext.AllowedModelsHeader, model)
		req.Header.Set(requestcontext.ForceModelHeader, model)
		next.ServeHTTP(w, req)
	})
}
