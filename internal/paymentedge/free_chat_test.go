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
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/observability"
)

const freeTestModel = "minimax/minimax-m4"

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
	if db.calls != 1 || len(db.args) != 3 || db.args[0] != auth.HashAPIKeySHA256(key) || db.args[1] != auth.HashAPIKeySHA256(paid) || db.args[2] != freeTestModel {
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
