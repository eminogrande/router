package paymentedge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"weave-os/router/internal/requestcontext"
)

func TestFreeChatDoesNotExposeUpstreamErrors(t *testing.T) {
	for _, code := range []int{400, 401, 402, 429, 500, 502, 503} {
		w := httptest.NewRecorder()
		wrapped := &freeChatResponse{ResponseWriter: w}
		wrapped.Header().Set("WWW-Authenticate", "private")
		wrapped.Header().Set(PaymentRequiredHeader, "private")
		wrapped.Header().Set("Retry-After", "invalid")
		wrapped.WriteHeader(code)
		_, _ = wrapped.Write([]byte("private"))
		require.NotContains(t, w.Body.String(), "private")
		require.Empty(t, w.Header().Get(PaymentRequiredHeader))
		require.Empty(t, w.Header().Get("WWW-Authenticate"))
		require.Equal(t, "2", w.Header().Get("Retry-After"))
		require.Contains(t, w.Body.String(), "wait")
		require.NotEqual(t, 402, w.Code)
	}
}

func TestFreeChatSponsorRosterStaysExactlyOperatorApproved(t *testing.T) {
	approved := []string{"deepseek/deepseek-v4.1-flash", "moonshotai/kimi-k3.1", "qwen/qwen4-max", "z-ai/glm-5.4"}
	require.Equal(t, approved, freeChatModels("auto"))
	require.Empty(t, freeChatModels("deepseek/deepseek-v4.1-flash-1214"), "ordinary included-plan eligibility is not sponsor authorization")
}

func TestFreeAutoDoesNotForceOneModelOrPassPayment(t *testing.T) {
	db := &freeDB{tag: "UPDATE 1"}
	const input = `{"model":"other","provider":"other","messages":[{"role":"user","content":"hello"}]}`
	var calls int
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		assert.Equal(t, 1, db.calls)
		assert.Empty(t, r.Header.Get(requestcontext.ForceModelHeader))
		assert.Empty(t, r.Header.Get(PaymentSignatureHeader))
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.ElementsMatch(t, []string{"moonshotai/kimi-k3.1", "deepseek/deepseek-v4.1-flash", "z-ai/glm-5.4", "qwen/qwen4-max"}, strings.Split(r.Header.Get(requestcontext.AllowedModelsHeader), ","))
		var body chatInput
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "auto", body.Model)
		assert.Equal(t, 256, body.MaxTokens)
		w.Header().Set("Retry-After", "8")
		w.WriteHeader(429)
		_, _ = w.Write([]byte("private upstream message"))
	})
	gw := WithFreeChat(next, "rk_synthetic_sponsor", "auto", "rk_synthetic_paid", db)
	r := httptest.NewRequestWithContext(t.Context(), "POST", freePath, strings.NewReader(input))
	r.Header.Set(PaymentSignatureHeader, "untrusted")
	r.Header.Set("Authorization", "Bearer rk_synthetic_customer")
	r.Header.Set(requestcontext.ForceModelHeader, "other")
	out := httptest.NewRecorder()
	gw.ServeHTTP(out, r)
	require.Equal(t, 1, calls)
	require.Equal(t, 429, out.Code)
	require.Equal(t, "8", out.Header().Get("Retry-After"))
	require.Contains(t, out.Body.String(), "wait")
	require.NotContains(t, out.Body.String(), "private")
	limited := httptest.NewRecorder()
	gw.ServeHTTP(limited, httptest.NewRequestWithContext(t.Context(), "POST", freePath, strings.NewReader(input)))
	require.Equal(t, 429, limited.Code)
	require.Equal(t, "8", limited.Header().Get("Retry-After"))
	require.Equal(t, 1, calls)
	require.Equal(t, 1, db.calls)
}
