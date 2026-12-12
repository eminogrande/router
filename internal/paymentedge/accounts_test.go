package paymentedge

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func accountTestEngine(cfg Config, handler gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Middleware(cfg))
	engine.POST("/v1/chat/completions", handler)
	engine.POST("/v1/messages", handler)
	return engine
}

func servedTurnHandler(c *gin.Context) {
	c.Header("x-router-model", "claude-sonnet-4-5")
	c.Header("x-router-provider", "anthropic")
	c.Header("x-router-cost-usd", "0.0042")
	c.JSON(http.StatusOK, gin.H{
		"usage": gin.H{"prompt_tokens": 120, "completion_tokens": 45},
	})
}

func TestX402PayerBecomesWalletAccount(t *testing.T) {
	accounts := NewMemoryAccountStore()
	credential, payload := validX402Payload(t)
	engine := accountTestEngine(Config{
		Enabled: true, Accounts: accounts,
		Verifier: VerifierFunc(func(context.Context, Payment) error { return nil }),
	}, servedTurnHandler)

	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{PaymentSignatureHeader: credential})
	require.Equal(t, http.StatusOK, response.Code)

	listed, err := accounts.ListAccounts(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	account := listed[0]
	assert.Equal(t, strings.ToLower(payload.Payload.Authorization.From), account.ID)
	assert.Equal(t, AccountKindWallet, account.Kind)
	assert.Equal(t, int64(1), account.RequestCount)
	assert.Equal(t, int64(120), account.InputTokens)
	assert.Equal(t, int64(45), account.OutputTokens)
	assert.InDelta(t, 0.0042, account.SpendUSD, 1e-9)
	assert.Equal(t, ModelUsage{Requests: 1, InputTokens: 120, OutputTokens: 45, SpendUSD: 0.0042}, account.ModelUsage["claude-sonnet-4-5"])

	detail, turns, err := accounts.GetAccount(context.Background(), account.ID)
	require.NoError(t, err)
	assert.Equal(t, account.ID, detail.ID)
	require.Len(t, turns, 1)
	assert.Equal(t, "claude-sonnet-4-5", turns[0].Model)
	assert.Equal(t, "anthropic", turns[0].Provider)
	assert.Equal(t, http.StatusOK, turns[0].Status)
	assert.Empty(t, turns[0].ErrorClass)
}

func TestX402PayerAddressIsLowercased(t *testing.T) {
	accounts := NewMemoryAccountStore()
	_, payload := validX402Payload(t)
	payload.Payload.Authorization.From = "0xABCDEF0000000000000000000000000000000001"
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	engine := accountTestEngine(Config{
		Enabled: true, Accounts: accounts,
		Verifier: VerifierFunc(func(context.Context, Payment) error { return nil }),
	}, servedTurnHandler)

	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{
		PaymentSignatureHeader: base64.StdEncoding.EncodeToString(raw),
	})
	require.Equal(t, http.StatusOK, response.Code)

	listed, err := accounts.ListAccounts(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "0xabcdef0000000000000000000000000000000001", listed[0].ID)
}

func TestNuriTokenUserBecomesTokenAccount(t *testing.T) {
	tokens := NewMemoryTokenStore()
	created, err := tokens.Create(context.Background(), "friend")
	require.NoError(t, err)
	accounts := NewMemoryAccountStore()
	engine := accountTestEngine(Config{Enabled: true, TokenStore: tokens, Accounts: accounts}, servedTurnHandler)

	response := servePaymentRequest(engine, "/v1/messages", map[string]string{"x-api-key": created.APIKey})
	require.Equal(t, http.StatusOK, response.Code)

	listed, err := accounts.ListAccounts(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "token:"+created.ID, listed[0].ID)
	assert.Equal(t, AccountKindToken, listed[0].Kind)
	assert.Equal(t, "friend", listed[0].DisplayName)
	assert.Equal(t, int64(1), listed[0].RequestCount)
}

func TestUnpaidRequestIsNotAnAccount(t *testing.T) {
	accounts := NewMemoryAccountStore()
	engine := accountTestEngine(Config{Enabled: true, X402PayTo: testPayTo, Accounts: accounts}, servedTurnHandler)

	response := servePaymentRequest(engine, "/v1/chat/completions", nil)
	require.Equal(t, http.StatusPaymentRequired, response.Code)

	listed, err := accounts.ListAccounts(context.Background())
	require.NoError(t, err)
	assert.Empty(t, listed)
}

func TestRejectedPaymentIsNotAnAccount(t *testing.T) {
	accounts := NewMemoryAccountStore()
	credential, _ := validX402Payload(t)
	engine := accountTestEngine(Config{
		Enabled: true, X402PayTo: testPayTo, Accounts: accounts,
		Verifier: VerifierFunc(func(context.Context, Payment) error { return ErrInvalidPayment }),
	}, servedTurnHandler)

	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{PaymentSignatureHeader: credential})
	require.Equal(t, http.StatusPaymentRequired, response.Code)

	listed, err := accounts.ListAccounts(context.Background())
	require.NoError(t, err)
	assert.Empty(t, listed)
}

func TestL402PayerBecomesPaymentHashAccount(t *testing.T) {
	accounts := NewMemoryAccountStore()
	secret := []byte("synthetic-macaroon-root-key")
	preimage := []byte(strings.Repeat("B", 32))
	paymentHash := sha256.Sum256(preimage)
	macaroon := testMacaroon(t, secret, []byte("payment_hash="+hex.EncodeToString(paymentHash[:])), nil)
	credential := base64.RawURLEncoding.EncodeToString(macaroon) + ":" + hex.EncodeToString(preimage)
	engine := accountTestEngine(Config{
		Enabled: true, L402Enabled: true, Accounts: accounts,
		Verifier: VerifierFunc(func(context.Context, Payment) error { return nil }),
	}, servedTurnHandler)

	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{"Authorization": "L402 " + credential})
	require.Equal(t, http.StatusOK, response.Code)

	listed, err := accounts.ListAccounts(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "l402:"+hex.EncodeToString(paymentHash[:]), listed[0].ID)
	assert.Equal(t, AccountKindWallet, listed[0].Kind)
}

func TestStreamingUsageIsAttributedWithoutBuffering(t *testing.T) {
	accounts := NewMemoryAccountStore()
	credential, payload := validX402Payload(t)
	engine := accountTestEngine(Config{
		Enabled: true, Accounts: accounts,
		Verifier: VerifierFunc(func(context.Context, Payment) error { return nil }),
	}, func(c *gin.Context) {
		c.Header("x-router-model", "claude-sonnet-4-5")
		c.Header("x-router-cost-usd", "0.01")
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.Write([]byte("event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":200,\"output_tokens\":1}}}\n\n"))
		c.Writer.Flush()
		_, _ = c.Writer.Write([]byte("event: message_delta\ndata: {\"usage\":{\"output_tokens\":80},\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"))
		c.Writer.Flush()
	})

	response := servePaymentRequest(engine, "/v1/messages", map[string]string{PaymentSignatureHeader: credential})
	require.Equal(t, http.StatusOK, response.Code)
	assert.Contains(t, response.Body.String(), "message_start")

	listed, err := accounts.ListAccounts(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, strings.ToLower(payload.Payload.Authorization.From), listed[0].ID)
	assert.Equal(t, int64(200), listed[0].InputTokens)
	assert.Equal(t, int64(80), listed[0].OutputTokens)
}

func TestErrorTurnsRecordErrorClass(t *testing.T) {
	accounts := NewMemoryAccountStore()
	tokens := NewMemoryTokenStore()
	created, err := tokens.Create(context.Background(), "errors")
	require.NoError(t, err)
	engine := accountTestEngine(Config{Enabled: true, TokenStore: tokens, Accounts: accounts}, func(c *gin.Context) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate_limited"})
	})

	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{"x-api-key": created.APIKey})
	require.Equal(t, http.StatusTooManyRequests, response.Code)

	_, turns, err := accounts.GetAccount(context.Background(), "token:"+created.ID)
	require.NoError(t, err)
	require.Len(t, turns, 1)
	assert.Equal(t, "rate_limited", turns[0].ErrorClass)
	assert.Equal(t, http.StatusTooManyRequests, turns[0].Status)
}

func TestMemoryAccountStoreAggregatesAndSorts(t *testing.T) {
	store := NewMemoryAccountStore()
	ctx := context.Background()
	older := time.Now().UTC().Add(-time.Hour)
	newer := time.Now().UTC()
	require.NoError(t, store.RecordTurn(ctx, "0xaaa", AccountKindWallet, "", AccountTurn{Time: older, Model: "m1", InputTokens: 10, OutputTokens: 5, CostUSD: 0.1}))
	require.NoError(t, store.RecordTurn(ctx, "0xaaa", AccountKindWallet, "", AccountTurn{Time: newer, Model: "m2", InputTokens: 20, OutputTokens: 7, CostUSD: 0.2}))
	require.NoError(t, store.RecordTurn(ctx, "token:key_b", AccountKindToken, "B", AccountTurn{Time: newer.Add(time.Minute), Model: "m1"}))

	listed, err := store.ListAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, listed, 2)
	assert.Equal(t, "token:key_b", listed[0].ID)
	assert.Equal(t, "0xaaa", listed[1].ID)
	assert.Equal(t, int64(2), listed[1].RequestCount)
	assert.Equal(t, int64(30), listed[1].InputTokens)
	assert.Equal(t, int64(12), listed[1].OutputTokens)
	assert.InDelta(t, 0.3, listed[1].SpendUSD, 1e-9)
	assert.Equal(t, int64(1), listed[1].ModelUsage["m1"].Requests)
	assert.Equal(t, int64(1), listed[1].ModelUsage["m2"].Requests)
	assert.Equal(t, older, listed[1].FirstSeen)
	assert.Equal(t, newer, listed[1].LastSeen)

	_, turns, err := store.GetAccount(ctx, "0xaaa")
	require.NoError(t, err)
	require.Len(t, turns, 2)
	assert.Equal(t, "m2", turns[0].Model)

	_, _, err = store.GetAccount(ctx, "missing")
	assert.ErrorIs(t, err, ErrAccountNotFound)
}
