package paymentedge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/observability"
)

type outageTokenStore struct {
	*MemoryTokenStore
	outage atomic.Bool
}

func (s *outageTokenStore) Authenticate(ctx context.Context, token string) (Token, error) {
	if s.outage.Load() {
		return Token{}, errors.New("synthetic token store outage")
	}
	return s.MemoryTokenStore.Authenticate(ctx, token)
}

func (s *outageTokenStore) setOutage(down bool) { s.outage.Store(down) }

func tokenEngine(t *testing.T, store TokenStore, nextCalls *int) *gin.Engine {
	t.Helper()
	return tokenEngineWithConfig(t, Config{Enabled: true, TokenStore: store, InternalRouterKey: "rk_internal"}, nextCalls)
}

func tokenEngineWithConfig(t *testing.T, cfg Config, nextCalls *int) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(Middleware(cfg))
	engine.POST("/v1/chat/completions", func(c *gin.Context) {
		*nextCalls++
		assert.Equal(t, "rk_internal", c.GetHeader("X-Weave-Router-Key"))
		c.Status(http.StatusNoContent)
	})
	return engine
}

func TestRememberedKeyServesDuringTokenStoreOutage(t *testing.T) {
	store := &outageTokenStore{MemoryTokenStore: NewMemoryTokenStore()}
	created, err := store.Create(context.Background(), "friend")
	require.NoError(t, err)
	nextCalls := 0
	engine := tokenEngine(t, store, &nextCalls)
	headers := map[string]string{"Authorization": "Bearer " + created.APIKey}

	warm := servePaymentRequest(engine, "/v1/chat/completions", headers)
	require.Equal(t, http.StatusNoContent, warm.Code)
	require.Equal(t, 1, nextCalls)

	store.setOutage(true)
	served := servePaymentRequest(engine, "/v1/chat/completions", headers)

	assert.Equal(t, http.StatusNoContent, served.Code, served.Body.String())
	assert.Equal(t, 2, nextCalls)
}

func TestUnrememberedKeysNeverBypassTokenStoreOutage(t *testing.T) {
	store := &outageTokenStore{MemoryTokenStore: NewMemoryTokenStore()}
	store.setOutage(true)
	nextCalls := 0
	engine := tokenEngine(t, store, &nextCalls)
	unknown := NuriTokenPrefix + strings.Repeat("0", 48)

	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{
		"Authorization": "Bearer " + unknown,
	})

	assert.Equal(t, http.StatusServiceUnavailable, response.Code)
	assert.Zero(t, nextCalls)
	assert.NotContains(t, response.Body.String(), "token_store_unavailable")
	assert.NotContains(t, response.Body.String(), "synthetic token store outage")
}

func TestTokenStoreOutageKeepsRealCauseOutOfTheCallerResponse(t *testing.T) {
	store := &outageTokenStore{MemoryTokenStore: NewMemoryTokenStore()}
	store.setOutage(true)
	nextCalls := 0
	engine := tokenEngine(t, store, &nextCalls)
	unknown := NuriTokenPrefix + strings.Repeat("0", 48)

	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{"x-api-key": unknown})

	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	body := response.Body.String()
	assert.JSONEq(t, `{"error":"service_unavailable"}`, body)
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	assert.NotContains(t, body, "token_store")
	assert.NotContains(t, body, "synthetic token store outage")
	assert.NotContains(t, body, unknown)
	assert.Zero(t, nextCalls)
}

func TestTokenStoreOutageLogsTheRealCauseInternally(t *testing.T) {
	store := &outageTokenStore{MemoryTokenStore: NewMemoryTokenStore()}
	store.setOutage(true)
	nextCalls := 0
	var logs bytes.Buffer
	cfg := Config{Enabled: true, TokenStore: store, InternalRouterKey: "rk_internal"}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(observability.WithLogger(c.Request.Context(), slog.New(slog.NewJSONHandler(&logs, nil))))
		c.Next()
	})
	engine.Use(Middleware(cfg))
	engine.POST("/v1/chat/completions", func(c *gin.Context) {
		nextCalls++
		c.Status(http.StatusNoContent)
	})

	unknown := NuriTokenPrefix + strings.Repeat("0", 48)
	response := servePaymentRequest(engine, "/v1/chat/completions", map[string]string{"x-api-key": unknown})

	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	assert.Contains(t, logs.String(), "Nuri token store unavailable")
	assert.Contains(t, logs.String(), "synthetic token store outage")
	assert.NotContains(t, logs.String(), unknown)
	assert.Zero(t, nextCalls)
}

func TestRevokedKeyStopsServingAfterTokenStoreRecovery(t *testing.T) {
	store := &outageTokenStore{MemoryTokenStore: NewMemoryTokenStore()}
	created, err := store.Create(context.Background(), "friend")
	require.NoError(t, err)
	nextCalls := 0
	engine := tokenEngine(t, store, &nextCalls)
	headers := map[string]string{"Authorization": "Bearer " + created.APIKey}

	require.Equal(t, http.StatusNoContent, servePaymentRequest(engine, "/v1/chat/completions", headers).Code)
	store.setOutage(true)
	require.Equal(t, http.StatusNoContent, servePaymentRequest(engine, "/v1/chat/completions", headers).Code)
	require.Equal(t, 2, nextCalls)

	store.setOutage(false)
	_, err = store.Revoke(context.Background(), created.ID)
	require.NoError(t, err)

	revoked := servePaymentRequest(engine, "/v1/chat/completions", headers)
	assert.Equal(t, http.StatusUnauthorized, revoked.Code)
	assert.Equal(t, 2, nextCalls)

	store.setOutage(true)
	afterRevocation := servePaymentRequest(engine, "/v1/chat/completions", headers)
	assert.Equal(t, http.StatusServiceUnavailable, afterRevocation.Code)
	assert.NotContains(t, afterRevocation.Body.String(), "token_store_unavailable")
	assert.Equal(t, 2, nextCalls)
}

func TestStoreConfirmedRevocationEvictsARememberedKeyImmediately(t *testing.T) {
	store := &outageTokenStore{MemoryTokenStore: NewMemoryTokenStore()}
	created, err := store.Create(context.Background(), "friend")
	require.NoError(t, err)
	nextCalls := 0
	engine := tokenEngine(t, store, &nextCalls)
	headers := map[string]string{"X-Weave-Router-Key": created.APIKey}

	require.Equal(t, http.StatusNoContent, servePaymentRequest(engine, "/v1/chat/completions", headers).Code)
	_, err = store.Revoke(context.Background(), created.ID)
	require.NoError(t, err)

	rejected := servePaymentRequest(engine, "/v1/chat/completions", headers)
	assert.Equal(t, http.StatusUnauthorized, rejected.Code)

	store.setOutage(true)
	afterOutage := servePaymentRequest(engine, "/v1/chat/completions", headers)
	assert.Equal(t, http.StatusServiceUnavailable, afterOutage.Code)
	assert.NotContains(t, afterOutage.Body.String(), "token_store_unavailable")
	assert.Equal(t, 1, nextCalls)
}

func TestVerifiedKeyCacheExpiresWithinItsBoundedTTL(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newVerifiedKeyCache(time.Minute, 2, func() time.Time { return now })
	token := NuriTokenPrefix + strings.Repeat("a", 48)
	cache.remember(token, Token{ID: "key_1", Active: true})

	_, ok := cache.lookup(token)
	require.True(t, ok)

	now = now.Add(time.Minute)
	if _, ok := cache.lookup(token); ok {
		t.Fatal("an entry at its TTL boundary must not serve")
	}
}

func TestVerifiedKeyCacheNeverRemembersRevokedRecords(t *testing.T) {
	cache := newVerifiedKeyCache(time.Minute, 2, time.Now)
	revokedAt := time.Now().Add(-time.Minute)
	token := NuriTokenPrefix + strings.Repeat("b", 48)
	cache.remember(token, Token{ID: "key_1", RevokedAt: &revokedAt})

	if _, ok := cache.lookup(token); ok {
		t.Fatal("a revoked record must never be remembered")
	}
}

func TestVerifiedKeyCacheBoundsItsSize(t *testing.T) {
	cache := newVerifiedKeyCache(time.Minute, 4, time.Now)
	for index := range 64 {
		cache.remember(NuriTokenPrefix+strings.Repeat(string(rune('a'+index%26)), 48)+strings.Repeat("0", index%3), Token{ID: "key", Active: true})
	}
	cache.mu.Lock()
	size := cache.entries.Len()
	cache.mu.Unlock()
	assert.LessOrEqual(t, size, 4)
}

func TestVerifiedKeyCacheRenewsOnReVerification(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newVerifiedKeyCache(time.Minute, 2, func() time.Time { return now })
	token := NuriTokenPrefix + strings.Repeat("d", 48)
	cache.remember(token, Token{ID: "key_1", Active: true})

	now = now.Add(45 * time.Second)
	cache.remember(token, Token{ID: "key_1", Active: true, RequestCount: 2})

	now = now.Add(45 * time.Second)
	record, ok := cache.lookup(token)
	require.True(t, ok, "a re-verified key renews its short window")
	assert.Equal(t, int64(2), record.RequestCount)
}

func TestVerifiedKeyCacheIsSafeUnderConcurrentAccess(t *testing.T) {
	cache := newVerifiedKeyCache(time.Minute, 64, time.Now)
	token := NuriTokenPrefix + strings.Repeat("c", 48)
	var group sync.WaitGroup
	for range 32 {
		group.Add(3)
		go func() { defer group.Done(); cache.remember(token, Token{ID: "key_1", Active: true}) }()
		go func() { defer group.Done(); cache.lookup(token) }()
		go func() { defer group.Done(); cache.forget(token) }()
	}
	group.Wait()
}
