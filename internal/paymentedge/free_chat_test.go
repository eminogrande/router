package paymentedge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/observability"
)

const freeTestModel = "deepseek/deepseek-v4.1-flash"

type freeDB struct {
	PostgresDB
	calls int
	tag   string
	err   error
	args  []any
}

func (db *freeDB) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	db.calls++
	db.args = args
	return pgconn.NewCommandTag(db.tag), db.err
}

func TestFreeChatReservation(t *testing.T) {
	const key, paid = "rk_synthetic_sponsor", "rk_synthetic_paid"
	const valid = `{"messages":[{"role":"user","content":"hi"}]}`
	db := &freeDB{tag: "UPDATE 1"}
	calls := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if db.calls != 1 {
			t.Fatal("dispatched before reservation")
		}
		w.WriteHeader(http.StatusBadGateway)
	})
	gateway := WithFreeChat(next, key, freeTestModel, paid, db)
	send := func(method, body string, want int) {
		req := httptest.NewRequestWithContext(t.Context(), method, freePath, strings.NewReader(body))
		out := httptest.NewRecorder()
		gateway.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("got %d, want %d", out.Code, want)
		}
	}
	send(http.MethodGet, valid, 405)
	send(http.MethodPost, `{}`, 400)
	send(http.MethodPost, `{"messages":[{"role":"user"}]}`, 400)
	send(http.MethodPost, valid, 502)
	if db.calls != 1 || len(db.args) != 4 || db.args[0] != auth.HashAPIKeySHA256(key) || db.args[1] != auth.HashAPIKeySHA256(paid) || db.args[2] != freeTestModel {
		t.Fatal("expected one nonrefundable reservation bound to both fingerprints and the exact model")
	}
	db.tag = "UPDATE 0"
	send(http.MethodPost, valid, 503)
	db.tag, db.err = "UPDATE 1", context.DeadlineExceeded
	send(http.MethodPost, valid, 503)
	if calls != 1 || db.calls != 3 {
		t.Fatal("reservation denial or error must stop dispatch")
	}
}

func TestFreeChatReservationDenials(t *testing.T) {
	var logs bytes.Buffer
	ctx := observability.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))
	db := &freeDB{tag: "UPDATE 1"}
	reserve := func() bool { return reserveFreeChat(ctx, db, "sponsor-secret", "paid-secret", freeTestModel) }
	if !reserve() || logs.Len() != 0 {
		t.Fatal("funded reservation should succeed silently")
	}
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{errors.New("private database error"), "database_error"},
		{nil, "no_matching_reservation"},
	} {
		db.tag, db.err = "UPDATE 0", tc.err
		var previous uint64
		for range 2 {
			if reserve() {
				t.Fatal("reservation should have been denied")
			}
			var entry struct {
				Reason string `json:"reason"`
				Count  uint64 `json:"count"`
			}
			if json.Unmarshal(logs.Bytes(), &entry) != nil || entry.Reason != tc.reason ||
				entry.Count == 0 || (previous != 0 && entry.Count != previous+1) {
				t.Fatalf("missing or incorrect %s counter", tc.reason)
			}
			for _, private := range []string{"private database error", "sponsor-secret", "paid-secret", freeTestModel} {
				if strings.Contains(logs.String(), private) {
					t.Fatal("reservation log leaked private data")
				}
			}
			previous = entry.Count
			logs.Reset()
		}
	}
}

func TestFreeChat(t *testing.T) {
	engine := gin.New()
	engine.Use(Middleware(Config{Enabled: true, X402PayTo: "0x" + strings.Repeat("1", 40), X402Amount: "1000"}))
	const model = freeTestModel
	const key = "rk_synthetic_sponsor"
	calls := 0
	engine.POST("/v1/chat/completions", func(c *gin.Context) {
		calls++
		r := c.Request
		if r.RequestURI != "/v1/chat/completions" || r.Header.Get("X-Weave-Router-Key") != key ||
			r.Header.Get("X-Weave-Allowed-Models") != model || r.Header.Get("X-Weave-Force-Model") != model ||
			len(r.Header) != 4 {
			t.Error("unexpected routing or credentials")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["model"] != model || body["max_tokens"] != float64(256) || body["tools"] == nil || body["provider"] != nil {
			t.Error("sponsored input not constrained")
		}
		c.Status(200)
	})
	db := &freeDB{tag: "UPDATE 1"}
	gateway := WithFreeChat(engine, key, model, "rk_synthetic_paid", db)
	request := func(h http.Handler, path, body string) int {
		req := httptest.NewRequestWithContext(t.Context(), "POST", path, strings.NewReader(body))
		if strings.HasPrefix(path, freePath) {
			for _, header := range []string{"Authorization", "X-Api-Key", "X-Weave-Router-Key", "X-Weave-Force-Model", "X-Forwarded-For", "Payment-Signature", "Cookie"} {
				req.Header.Set(header, "ignored")
			}
		}
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		return out.Code
	}
	input := `{"model":"other","provider":"ignored","max_tokens":9000,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"status","parameters":{"type":"object"}}}]}`
	for _, tt := range []struct {
		path, body string
		want       int
	}{
		{freePath + "?provider=ignored", input, 200}, {"/v1/chat/completions", input, 402},
		{freePath, `{"stream":true,"messages":[{"role":"user"}]}`, 400},
		{freePath, `{"messages":[{"role":"user"}],"tools":[{"type":"web_search"}]}`, 400},
		{freePath, strings.Repeat("x", 24577), 413},
	} {
		if got := request(gateway, tt.path, tt.body); got != tt.want {
			t.Errorf("%s: got %d want %d", tt.path, got, tt.want)
		}
	}
	if calls != 1 {
		t.Fatal("unexpected sponsor use")
	}
	if got := request(WithFreeChat(engine, "", "", "", nil), freePath, input); got != 404 {
		t.Fatalf("disabled path: %d", got)
	}
	for i := 0; i < 6; i++ {
		request(gateway, freePath, input)
	}
	if request(gateway, freePath, input) != 429 || db.calls != 7 {
		t.Fatal("missing peer limit or invalid reservation count")
	}
}

type atomicFreeDB struct {
	PostgresDB
	calls atomic.Int64
}

func (db *atomicFreeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.calls.Add(1)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

// TestFreeChatSerializesSponsoredInference pins the admission invariant for
// the sponsored path: while one request is generating, a second request must
// not reserve sponsor budget or dispatch alongside it.
func TestFreeChatSerializesSponsoredInference(t *testing.T) {
	const key, paid = "rk_synthetic_sponsor", "rk_synthetic_paid"
	const valid = `{"messages":[{"role":"user","content":"hi"}]}`
	db := &atomicFreeDB{}
	entered := make(chan struct{}, 3)
	unblock := make(chan struct{})
	done := make(chan int, 3)
	var inFlight, peak atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := inFlight.Add(1)
		for {
			seen := peak.Load()
			if n <= seen || peak.CompareAndSwap(seen, n) {
				break
			}
		}
		entered <- struct{}{}
		<-unblock
		inFlight.Add(-1)
		w.WriteHeader(http.StatusOK)
	})
	gateway := WithFreeChat(next, key, freeTestModel, paid, db)
	serve := func() {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, freePath, strings.NewReader(valid))
		out := httptest.NewRecorder()
		gateway.ServeHTTP(out, req)
		done <- out.Code
	}
	go serve()
	<-entered
	go serve()
	go serve()
	deadline := time.Now().Add(500 * time.Millisecond)
	for db.calls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := db.calls.Load(); got != 1 {
		t.Errorf("%d concurrent requests reserved sponsor budget, want one in flight", got)
	}
	close(unblock)
	for range 3 {
		<-done
	}
	if got := peak.Load(); got != 1 {
		t.Errorf("dispatched %d sponsored requests at once, want one", got)
	}
}

func queuedWaiters(admission *freeChatAdmission) int {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	return len(admission.waiters)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestFreeChatBusyQueueResponse(t *testing.T) {
	const key, paid = "rk_synthetic_sponsor", "rk_synthetic_paid"
	const valid = `{"messages":[{"role":"user","content":"hi"}]}`
	db := &freeDB{tag: "UPDATE 1"}
	entered := make(chan struct{}, 3)
	unblock := make(chan struct{})
	var dispatched atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatched.Add(1)
		entered <- struct{}{}
		<-unblock
		w.WriteHeader(http.StatusOK)
	})
	admission := &freeChatAdmission{pending: 1, wait: time.Second}
	gateway := withFreeChatAdmission(next, key, freeTestModel, paid, db, admission)
	serve := func(ctx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, freePath, strings.NewReader(valid))
		out := httptest.NewRecorder()
		gateway.ServeHTTP(out, req)
		return out
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- serve(t.Context()) }()
	<-entered
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- serve(t.Context()) }()
	waitFor(t, "queued request", func() bool { return queuedWaiters(admission) == 1 })

	busy := serve(t.Context())
	if busy.Code != http.StatusTooManyRequests || busy.Header().Get("Retry-After") != "1" ||
		busy.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("busy response: %d %v", busy.Code, busy.Header())
	}
	var body struct {
		Error struct {
			Message string  `json:"message"`
			Type    string  `json:"type"`
			Param   *string `json:"param"`
			Code    string  `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(busy.Body.Bytes(), &body) != nil || body.Error.Message != freeChatBusyMessage ||
		body.Error.Type != "rate_limit_error" || body.Error.Param != nil || body.Error.Code != "rate_limit_exceeded" {
		t.Fatalf("unexpected busy body: %s", busy.Body.String())
	}
	if db.calls != 1 || dispatched.Load() != 1 {
		t.Fatalf("busy request reserved or dispatched: reservations=%d dispatches=%d", db.calls, dispatched.Load())
	}

	close(unblock)
	if got := <-first; got.Code != http.StatusOK {
		t.Fatalf("first request: %d", got.Code)
	}
	if got := <-second; got.Code != http.StatusOK {
		t.Fatalf("queued request after release: %d", got.Code)
	}
	if db.calls != 2 || dispatched.Load() != 2 {
		t.Fatalf("queued request did not run exactly once: reservations=%d dispatches=%d", db.calls, dispatched.Load())
	}
}

func TestFreeChatWaitTimeoutDoesNotReserve(t *testing.T) {
	const key, paid = "rk_synthetic_sponsor", "rk_synthetic_paid"
	const valid = `{"messages":[{"role":"user","content":"hi"}]}`
	db := &freeDB{tag: "UPDATE 1"}
	entered := make(chan struct{}, 2)
	unblock := make(chan struct{})
	var dispatched atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatched.Add(1)
		entered <- struct{}{}
		<-unblock
		w.WriteHeader(http.StatusOK)
	})
	admission := &freeChatAdmission{pending: 2, wait: 50 * time.Millisecond}
	gateway := withFreeChatAdmission(next, key, freeTestModel, paid, db, admission)
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, freePath, strings.NewReader(valid))
		out := httptest.NewRecorder()
		gateway.ServeHTTP(out, req)
		first <- out
	}()
	<-entered

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, freePath, strings.NewReader(valid))
	out := httptest.NewRecorder()
	gateway.ServeHTTP(out, req)
	if out.Code != http.StatusTooManyRequests || out.Header().Get("Retry-After") != "1" {
		t.Fatalf("wait timeout: %d %v", out.Code, out.Header())
	}
	if db.calls != 1 || dispatched.Load() != 1 {
		t.Fatalf("timed-out waiter reserved or dispatched: reservations=%d dispatches=%d", db.calls, dispatched.Load())
	}
	close(unblock)
	<-first
}

func TestFreeChatCancelledWaiterDoesNotReserve(t *testing.T) {
	const key, paid = "rk_synthetic_sponsor", "rk_synthetic_paid"
	const valid = `{"messages":[{"role":"user","content":"hi"}]}`
	db := &freeDB{tag: "UPDATE 1"}
	entered := make(chan struct{}, 2)
	unblock := make(chan struct{})
	var dispatched atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatched.Add(1)
		entered <- struct{}{}
		<-unblock
		w.WriteHeader(http.StatusOK)
	})
	admission := &freeChatAdmission{pending: 2, wait: time.Minute}
	gateway := withFreeChatAdmission(next, key, freeTestModel, paid, db, admission)
	serve := func(ctx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, freePath, strings.NewReader(valid))
		out := httptest.NewRecorder()
		gateway.ServeHTTP(out, req)
		return out
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- serve(t.Context()) }()
	<-entered

	ctx, cancel := context.WithCancel(t.Context())
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- serve(ctx) }()
	waitFor(t, "queued request", func() bool { return queuedWaiters(admission) == 1 })
	cancel()
	select {
	case got := <-second:
		if got.Code != http.StatusTooManyRequests {
			t.Fatalf("cancelled waiter: %d", got.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled waiter stayed queued")
	}
	if db.calls != 1 || dispatched.Load() != 1 {
		t.Fatalf("cancelled waiter reserved or dispatched: reservations=%d dispatches=%d", db.calls, dispatched.Load())
	}

	third := make(chan *httptest.ResponseRecorder, 1)
	go func() { third <- serve(t.Context()) }()
	waitFor(t, "replacement waiter", func() bool { return queuedWaiters(admission) == 1 })
	close(unblock)
	<-first
	if got := <-third; got.Code != http.StatusOK {
		t.Fatalf("request after cancellation: %d", got.Code)
	}
	if db.calls != 2 || dispatched.Load() != 2 {
		t.Fatalf("cancellation leaked or double-counted admission: reservations=%d dispatches=%d", db.calls, dispatched.Load())
	}
}

func TestFreeChatAdmissionIsFIFO(t *testing.T) {
	admission := &freeChatAdmission{pending: 3, wait: time.Second}
	held, ok := admission.acquire(t.Context())
	if !ok {
		t.Fatal("idle admission rejected the first caller")
	}
	granted := make(chan int, 3)
	step := make(chan struct{})
	for i := range 3 {
		go func() {
			release, ok := admission.acquire(context.Background())
			if !ok {
				granted <- -1
				return
			}
			granted <- i
			<-step
			release()
		}()
		waitFor(t, "queued waiter", func() bool { return queuedWaiters(admission) == i+1 })
	}
	if _, ok := admission.acquire(context.Background()); ok || queuedWaiters(admission) != 3 {
		t.Fatal("admission grew past its pending bound")
	}
	held()
	for want := range 3 {
		select {
		case got := <-granted:
			if got != want {
				t.Fatalf("granted waiter %d before waiter %d", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("waiter %d was not granted", want)
		}
		step <- struct{}{}
	}
}

func TestFreeChatAdmissionCancellationHandover(t *testing.T) {
	admission := &freeChatAdmission{pending: 1, wait: time.Second}
	for range 200 {
		held, ok := admission.acquire(context.Background())
		if !ok {
			t.Fatal("idle admission rejected the first caller")
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			if release, ok := admission.acquire(ctx); ok {
				release()
			}
			close(done)
		}()
		waitFor(t, "queued waiter", func() bool { return queuedWaiters(admission) == 1 })
		cancel()
		held()
		<-done
		release, ok := admission.acquire(context.Background())
		if !ok {
			t.Fatal("in-flight slot leaked after a cancelled waiter")
		}
		release()
	}
}

func TestFreeChatRejectsExternalSponsor(t *testing.T) {
	const key = "rk_synthetic_sponsor"
	db := &freeDB{tag: "UPDATE 1"}
	gateway := WithFreeChat(http.NotFoundHandler(), key, freeTestModel, "rk_synthetic_paid", db)
	for _, tt := range []struct{ path, header, value string }{
		{"/v1/chat/completions", "Authorization", "bEaReR  " + key},
		{"/v1/responses", "X-Weave-Router-Key", key},
		{"/v1/messages", "X-Api-Key", key},
		{"/v1beta/models", "X-Goog-Api-Key", key},
		{"/v1beta/models?key=" + key, "", ""},
		{"/v1/route", "Authorization", "Bearer\t" + key},
		{"/antigravity/k/" + key + "/v1/models", "", ""},
		{freePath, "Authorization", "Bearer " + key},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tt.path, strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("X-Api-Key", "rk_synthetic_other")
		if tt.header != "" {
			req.Header.Add(tt.header, tt.value)
		}
		out := httptest.NewRecorder()
		gateway.ServeHTTP(out, req)
		if out.Code != http.StatusUnauthorized || db.calls != 0 {
			t.Errorf("external sponsor via %s: got %d", tt.header, out.Code)
		}
	}
}

func TestFreeChatProcessLimit(t *testing.T) {
	var limit chatLimit
	for _, peer := range []string{"192.0.2.1:1", "192.0.2.2:1", "192.0.2.3:1", "192.0.2.4:1", "192.0.2.5:1", "192.0.2.6:1"} {
		for range 10 {
			if !limit.allow(peer) {
				t.Fatal("rejected before reaching the process limit")
			}
		}
	}
	if limit.allow("192.0.2.7:1") {
		t.Fatal("new peer exceeded the process limit")
	}
}

func TestFreeChatRequiresDedicatedKey(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("shared key accepted")
		}
	}()
	WithFreeChat(http.NotFoundHandler(), "rk_test", freeTestModel, "rk_test", &freeDB{})
}

func TestFreeChatRequiresExactCatalogModel(t *testing.T) {
	for _, model := range []string{"example/unknown", freeTestModel + ":high", freeTestModel + "-20260101"} {
		t.Run(model, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("non-catalog model accepted for sponsored inference")
				}
			}()
			WithFreeChat(http.NotFoundHandler(), "rk_synthetic_sponsor", model, "rk_synthetic_paid", &freeDB{})
		})
	}
}

func TestFreeChatToolFollowup(t *testing.T) {
	const tool = `{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}`
	const input = `{"model":"free","stream":false,"max_tokens":240,"messages":[
		{"role":"user","content":"check"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"ok"}],"tools":[`
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got chatInput
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.Model != freeTestModel || got.MaxTokens != 240 || len(got.Tools) != 12 || len(got.Messages) != 3 ||
			got.Messages[1].Content != nil || len(got.Messages[1].ToolCalls) != 1 || got.Messages[1].ToolCalls[0].ID != "call_1" || got.Messages[2].ToolCallID != "call_1" {
			t.Error("unexpected sponsored tool follow-up")
		}
		w.WriteHeader(http.StatusOK)
	})
	gateway := WithFreeChat(next, "rk_synthetic_sponsor", freeTestModel, "rk_synthetic_paid", &freeDB{tag: "UPDATE 1"})
	for count, want := range map[int]int{12: http.StatusOK, 13: http.StatusBadRequest} {
		body := input + strings.Repeat(tool+",", count-1) + tool + `]}`
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, freePath, strings.NewReader(body))
		out := httptest.NewRecorder()
		gateway.ServeHTTP(out, req)
		if out.Code != want {
			t.Errorf("%d tools: got %d want %d", count, out.Code, want)
		}
	}
}
