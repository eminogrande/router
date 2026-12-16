package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"weave-os/router/internal/paymentedge"
)

type sponsorCounter struct {
	paymentedge.PostgresDB
	calls int
}

func (s *sponsorCounter) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	s.calls++
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestUnconfirmedGatewayCannotSpendSponsorBudget(t *testing.T) {
	const origin = "https://api.codefast.app/core/packages/unlimited/v1"
	const sponsor = "rk_synthetic_sponsor"
	t.Setenv("ROUTER_FREE_CHAT_KEY", sponsor)
	t.Setenv("ROUTER_INTERNAL_ROUTER_KEY", "rk_synthetic_paid")
	t.Setenv("ROUTER_FREE_CHAT_MODEL", "auto")
	t.Setenv("CODEFAST_API_KEY", "synthetic-included")
	t.Setenv("ROUTER_FREE_CHAT_CODEFAST_BASE_URL", "")
	t.Setenv("ROUTER_FREE_CHAT_CODEFAST_TOKEN", "")
	db := new(sponsorCounter)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	send := func(path, cred string) int {
		req := httptest.NewRequestWithContext(t.Context(), "POST", path, strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
		if cred != "" {
			req.Header.Set("Authorization", "Bearer "+cred)
		}
		w := httptest.NewRecorder()
		withFreeChat(next, db).ServeHTTP(w, req)
		return w.Code
	}
	const free = "/v1/free/chat/completions"
	require.Equal(t, 503, send(free, ""))
	require.Equal(t, 401, send("/v1/chat/completions", sponsor))
	require.Equal(t, 200, send("/v1/chat/completions", "rk_synthetic_customer"))
	t.Setenv("ROUTER_FREE_CHAT_CODEFAST_BASE_URL", origin)
	require.Equal(t, 503, send(free, ""))
	t.Setenv("ROUTER_FREE_CHAT_CODEFAST_TOKEN", "synthetic-included")
	t.Setenv("CODEFAST_API_KEY", "synthetic-paid")
	require.Equal(t, 503, send(free, ""))
	require.Zero(t, db.calls)
	t.Setenv("CODEFAST_API_KEY", "synthetic-included")
	t.Setenv("ROUTER_FREE_CHAT_MODEL", "")
	require.Equal(t, 200, send(free, ""))
	require.Equal(t, 1, db.calls)

	// Generic gateway drift and an exact PAYG pin cannot move sponsorship to
	// another billing pool. Only the pinned unlimited route is accepted.
	t.Setenv("OPENAI_GATEWAY_BASE_URL", "https://paid.example/v1")
	t.Setenv("OPENAI_GATEWAY_TOKEN", "synthetic-paid")
	require.Equal(t, 200, send(free, ""))
	require.Equal(t, 2, db.calls)
	t.Setenv("ROUTER_FREE_CHAT_CODEFAST_BASE_URL", "https://api.codefast.app/v1")
	require.Equal(t, 503, send(free, ""))
	require.Equal(t, 2, db.calls)
}
