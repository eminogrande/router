package paymentedge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router/catalog"
)

const freePath = "/v1/free/chat/completions"

const (
	freeChatPendingLimit = 4
	freeChatQueueWait    = 2 * time.Second
	freeChatBusyMessage  = "The free chat service is busy. Please wait a moment and retry."
)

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

type freeChatAdmission struct {
	pending int
	wait    time.Duration

	mu      sync.Mutex
	busy    bool
	waiters []chan struct{}
}

func newFreeChatAdmission() *freeChatAdmission {
	return &freeChatAdmission{pending: freeChatPendingLimit, wait: freeChatQueueWait}
}

func (a *freeChatAdmission) acquire(ctx context.Context) (release func(), ok bool) {
	if ctx.Err() != nil || a.pending <= 0 || a.wait <= 0 {
		return nil, false
	}
	a.mu.Lock()
	if !a.busy && len(a.waiters) == 0 {
		a.busy = true
		a.mu.Unlock()
		return a.release, true
	}
	if len(a.waiters) >= a.pending {
		a.mu.Unlock()
		return nil, false
	}
	ready := make(chan struct{}, 1)
	a.waiters = append(a.waiters, ready)
	a.mu.Unlock()

	timer := time.NewTimer(a.wait)
	defer timer.Stop()
	select {
	case <-ready:
		if ctx.Err() != nil {
			a.release()
			return nil, false
		}
		return a.release, true
	case <-ctx.Done():
	case <-timer.C:
	}

	a.mu.Lock()
	for i, waiter := range a.waiters {
		if waiter == ready {
			a.waiters = append(a.waiters[:i], a.waiters[i+1:]...)
			a.mu.Unlock()
			return nil, false
		}
	}
	a.mu.Unlock()
	a.release()
	return nil, false
}

func (a *freeChatAdmission) release() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.waiters) > 0 {
		next := a.waiters[0]
		a.waiters = a.waiters[1:]
		next <- struct{}{}
		return
	}
	a.busy = false
}

func writeFreeChatBusy(w http.ResponseWriter, wait time.Duration) {
	seconds := int((wait + time.Second - 1) / time.Second)
	w.Header().Set("Retry-After", strconv.Itoa(max(seconds, 1)))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = io.WriteString(w, `{"error":{"message":"`+freeChatBusyMessage+`","type":"rate_limit_error","param":null,"code":"rate_limit_exceeded"}}`)
}

func WithFreeChat(next http.Handler, key, model, paidKey string, db PostgresDB) http.Handler {
	return withFreeChatAdmission(next, key, model, paidKey, db, newFreeChatAdmission())
}

func PauseFreeChat(next http.Handler, key string) http.Handler {
	return &freeChatRoute{next: next, key: key}
}

func validateFreeChatRoute(key, model, paidKey string, db PostgresDB) {
	entry, known := catalog.ByID(model)
	if db == nil || !isRouterCredential(key) || !isRouterCredential(paidKey) || key == paidKey || (model != "auto" && (!known || entry.ID != model || !catalog.IsProviderQualifiedID(model))) {
		panic("free chat needs PostgreSQL, distinct sponsor and paid router keys, and auto or an exact catalog provider/model")
	}
}

func withFreeChatAdmission(next http.Handler, key, model, paidKey string, db PostgresDB, admission *freeChatAdmission) http.Handler {
	if key == "" && model == "" {
		return next
	}
	validateFreeChatRoute(key, model, paidKey, db)
	return &freeChatRoute{
		next:        next,
		key:         key,
		model:       model,
		sponsorHash: auth.HashAPIKeySHA256(key),
		paidHash:    auth.HashAPIKeySHA256(paidKey),
		db:          db,
		admission:   admission,
		models:      freeChatModels(model),
	}
}

type freeChatRoute struct {
	next        http.Handler
	key         string
	model       string
	sponsorHash string
	paidHash    string
	db          PostgresDB
	admission   *freeChatAdmission
	models      []string
	limit       chatLimit
	retryAt     time.Time
}

func (f *freeChatRoute) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if presentsSponsor(r, f.key) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.URL.Path != freePath {
		f.next.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if len(f.models) == 0 {
		(&freeChatResponse{ResponseWriter: w}).WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if !f.limit.allow(r.RemoteAddr) {
		writeFreeChatBusy(w, 60*time.Second)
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
	in.Model = f.model
	if in.MaxTokens == 0 || in.MaxTokens > 256 {
		in.MaxTokens = 256
	}
	data, err := json.Marshal(in)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	deadline := time.Now().Add(f.admission.wait)
	release, admitted := f.admission.acquire(r.Context())
	if !admitted {
		writeFreeChatBusy(w, f.admission.wait)
		return
	}
	defer release()
	if wait := time.Until(f.retryAt); wait > 0 {
		if f.retryAt.After(deadline) {
			writeFreeChatBusy(w, wait)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(wait):
		}
	}
	const path = "/v1/chat/completions"
	ctx := requestcontext.WithChatSponsor(r.Context(), f.models)
	req := (&http.Request{
		Method: http.MethodPost, URL: &url.URL{Path: path}, RequestURI: path,
		Proto: r.Proto, ProtoMajor: r.ProtoMajor, ProtoMinor: r.ProtoMinor,
		RemoteAddr: r.RemoteAddr, TLS: r.TLS, Host: r.Host, Header: make(http.Header),
		Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)),
		GetBody: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
	}).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	if !reserveFreeChat(r.Context(), f.db, f.sponsorHash, f.paidHash, f.model) {
		(&freeChatResponse{ResponseWriter: w}).WriteHeader(http.StatusServiceUnavailable)
		return
	}
	req.Header.Set(auth.RouterKeyHeader, f.key)
	req.Header.Set(requestcontext.AllowedModelsHeader, strings.Join(f.models, ","))
	if f.model != "auto" {
		req.Header.Set(requestcontext.ForceModelHeader, f.model)
	}
	response := &freeChatResponse{ResponseWriter: w, sponsor: requestcontext.ChatSponsor(ctx)}
	f.next.ServeHTTP(response, req)
	if response.retryAfter > 0 {
		f.retryAt = time.Now().Add(response.retryAfter)
	}
}
