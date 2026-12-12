package paymentedge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestFreeChat(t *testing.T) {
	engine := gin.New()
	engine.Use(Middleware(Config{Enabled: true, X402PayTo: "0x" + strings.Repeat("1", 40), X402Amount: "1000"}))
	const model = "example/small"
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
	gateway := WithFreeChat(engine, key, model, "rk_synthetic_paid")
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
	if got := request(WithFreeChat(engine, "", "", ""), freePath, input); got != 404 {
		t.Fatalf("disabled path: %d", got)
	}
	for i := 0; i < 6; i++ {
		request(gateway, freePath, input)
	}
	if request(gateway, freePath, input) != 429 {
		t.Fatal("missing peer limit")
	}
}

func TestFreeChatRequiresDedicatedKey(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("shared key accepted")
		}
	}()
	WithFreeChat(http.NotFoundHandler(), "rk_test", "example/small", "rk_test")
}
