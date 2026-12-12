package admin_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/paymentedge"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubAccountsSource struct {
	accounts []paymentedge.Account
	turns    []paymentedge.AccountTurn
	err      error
	gotID    string
}

func (s *stubAccountsSource) ListAccounts(context.Context) ([]paymentedge.Account, error) {
	return s.accounts, s.err
}

func (s *stubAccountsSource) GetAccount(_ context.Context, id string) (paymentedge.Account, []paymentedge.AccountTurn, error) {
	s.gotID = id
	if s.err != nil {
		return paymentedge.Account{}, nil, s.err
	}
	for _, account := range s.accounts {
		if account.ID == id {
			return account, s.turns, nil
		}
	}
	return paymentedge.Account{}, nil, paymentedge.ErrAccountNotFound
}

func accountsTestEngine(source admin.AccountsSource) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/admin/v1/accounts", admin.AccountsListHandler(source))
	engine.GET("/admin/v1/accounts/:id", admin.AccountDetailHandler(source))
	return engine
}

func TestAccountsListHandlerReturnsAccounts(t *testing.T) {
	seen := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	source := &stubAccountsSource{accounts: []paymentedge.Account{{
		ID: "0xabc", Kind: paymentedge.AccountKindWallet, LastSeen: seen, FirstSeen: seen,
		RequestCount: 2, InputTokens: 100, OutputTokens: 40, SpendUSD: 0.02,
		ModelUsage: map[string]paymentedge.ModelUsage{"m1": {Requests: 2, InputTokens: 100, OutputTokens: 40, SpendUSD: 0.02}},
	}}}
	engine := accountsTestEngine(source)

	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/admin/v1/accounts", nil))

	require.Equal(t, http.StatusOK, response.Code)
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	assert.JSONEq(t, `{"accounts":[{"id":"0xabc","kind":"wallet","first_seen":"2026-02-03T04:05:06Z","last_seen":"2026-02-03T04:05:06Z","request_count":2,"input_tokens":100,"output_tokens":40,"estimated_spend_usd":0.02,"model_usage":{"m1":{"requests":2,"input_tokens":100,"output_tokens":40,"spend_usd":0.02}}}]}`, response.Body.String())
}

func TestAccountsListHandlerReportsStoreFailure(t *testing.T) {
	engine := accountsTestEngine(&stubAccountsSource{err: errors.New("db down")})

	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/admin/v1/accounts", nil))

	assert.Equal(t, http.StatusInternalServerError, response.Code)
	assert.JSONEq(t, `{"error":"account_list_failed"}`, response.Body.String())
}

func TestAccountDetailHandlerReturnsAccountAndTurns(t *testing.T) {
	seen := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	source := &stubAccountsSource{
		accounts: []paymentedge.Account{{ID: "token:key_a", Kind: paymentedge.AccountKindToken, DisplayName: "A", FirstSeen: seen, LastSeen: seen, RequestCount: 1, ModelUsage: map[string]paymentedge.ModelUsage{}}},
		turns:    []paymentedge.AccountTurn{{Time: seen, Model: "m1", Provider: "anthropic", InputTokens: 10, OutputTokens: 5, CostUSD: 0.001, Status: 200}},
	}
	engine := accountsTestEngine(source)

	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/admin/v1/accounts/token:key_a", nil))

	require.Equal(t, http.StatusOK, response.Code)
	assert.Equal(t, "token:key_a", source.gotID)
	assert.Contains(t, response.Body.String(), `"account"`)
	assert.Contains(t, response.Body.String(), `"turns"`)
	assert.Contains(t, response.Body.String(), `"provider":"anthropic"`)
}

func TestAccountDetailHandlerUnknownAccountIs404(t *testing.T) {
	engine := accountsTestEngine(&stubAccountsSource{})

	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/admin/v1/accounts/missing", nil))

	assert.Equal(t, http.StatusNotFound, response.Code)
	assert.JSONEq(t, `{"error":"not_found"}`, response.Body.String())
}
