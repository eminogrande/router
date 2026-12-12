package paymentedge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemoryTokenStoreLifecycleAndUsage(t *testing.T) {
	store := NewMemoryTokenStore()
	created, err := store.Create(context.Background(), "  friend-bot  ")
	require.NoError(t, err)
	assert.Equal(t, "friend-bot", created.Name)
	assert.Regexp(t, `^key_[0-9a-f]{12}$`, created.ID)
	assert.Regexp(t, `^nuri_sk_[0-9a-f]{48}$`, created.APIKey)
	assert.Equal(t, created.APIKey[:16], created.KeyPrefix)
	assert.False(t, created.CreatedAt.IsZero())

	token, err := store.Authenticate(context.Background(), created.APIKey)
	require.NoError(t, err)
	assert.Equal(t, created.ID, token.ID)
	assert.True(t, token.Active)
	assert.Equal(t, int64(1), token.RequestCount)
	token, err = store.Authenticate(context.Background(), created.APIKey)
	require.NoError(t, err)
	assert.Equal(t, int64(2), token.RequestCount)

	listed, err := store.List(context.Background())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, int64(2), listed[0].RequestCount)
	encoded, err := json.Marshal(listed)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), created.APIKey)
	assert.NotContains(t, string(encoded), "hash")
	assert.NotContains(t, string(encoded), "api_key")

	revoked, err := store.Revoke(context.Background(), created.ID)
	require.NoError(t, err)
	assert.False(t, revoked.Active)
	assert.NotNil(t, revoked.RevokedAt)
	_, err = store.Authenticate(context.Background(), created.APIKey)
	require.ErrorIs(t, err, ErrInvalidToken)
	_, err = store.Revoke(context.Background(), created.ID)
	require.NoError(t, err, "revocation is idempotent")
	_, err = store.Revoke(context.Background(), "key_000000000000")
	require.ErrorIs(t, err, ErrTokenNotFound)
}

func TestTokenValidationAndCreationNames(t *testing.T) {
	store := NewMemoryTokenStore()
	for _, name := range []string{"", " ", strings.Repeat("x", 129), "bad\nname"} {
		_, err := store.Create(context.Background(), name)
		require.ErrorIs(t, err, ErrInvalidTokenName)
	}
	for _, token := range []string{"", "nuri_sk_", "nuri_sk_abc", "nuri_sk_" + strings.Repeat("z", 48)} {
		_, err := store.Authenticate(context.Background(), token)
		require.ErrorIs(t, err, ErrInvalidToken)
	}
}

func TestNuriTokenAdminRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := NewMemoryTokenStore()
	engine := gin.New()
	RegisterAdminRoutes(engine, store, "synthetic-admin-bearer")

	request := func(method, path, body, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		return response
	}

	for _, bearer := range []string{"", "wrong"} {
		response := request(http.MethodGet, "/v1/internal/nuri-keys", "", bearer)
		assert.Equal(t, http.StatusUnauthorized, response.Code)
	}
	response := request(http.MethodPost, "/v1/internal/nuri-keys", `{"name":"friend"}`, "synthetic-admin-bearer")
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var created CreatedToken
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &created))
	assert.NotEmpty(t, created.APIKey)
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))

	response = request(http.MethodGet, "/v1/internal/nuri-keys", "", "synthetic-admin-bearer")
	require.Equal(t, http.StatusOK, response.Code)
	assert.NotContains(t, response.Body.String(), created.APIKey)
	assert.NotContains(t, response.Body.String(), "key_hash")
	var listed struct {
		Keys []Token `json:"keys"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &listed))
	require.Len(t, listed.Keys, 1)
	assert.Equal(t, created.ID, listed.Keys[0].ID)
	assert.True(t, listed.Keys[0].Active)

	response = request(http.MethodDelete, "/v1/internal/nuri-keys/"+created.ID, "", "synthetic-admin-bearer")
	require.Equal(t, http.StatusOK, response.Code)
	var revoked Token
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &revoked))
	assert.False(t, revoked.Active)
	_, err := store.Authenticate(context.Background(), created.APIKey)
	require.ErrorIs(t, err, ErrInvalidToken)
	response = request(http.MethodDelete, "/v1/internal/nuri-keys/key_000000000000", "", "synthetic-admin-bearer")
	assert.Equal(t, http.StatusNotFound, response.Code)
}
