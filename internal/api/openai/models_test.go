package openai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/api/openai"
	"weave-os/router/internal/providers"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelsHandler_CodexShapeByClientApp(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name      string
		xApp      string
		wantCodex bool
	}{
		{"codex", "codex", true},
		{"eval-tagged codex keeps the codex shape", "weave-eval-codex", true},
		{"claude-code falls through", "claude-code", false},
		{"unknown falls through", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fallbackHit := false
			engine := gin.New()
			engine.GET("/v1/models", openai.ModelsHandler(func(c *gin.Context) {
				fallbackHit = true
				c.Status(http.StatusNoContent)
			}, func(context.Context, http.Header, string) (providers.CodexModelCatalog, error) {
				t.Fatal("legacy Codex requests must not fetch a catalog")
				return providers.CodexModelCatalog{}, nil
			}))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
			if tc.xApp != "" {
				req.Header.Set("X-App", tc.xApp)
			}
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)

			if tc.wantCodex {
				assert.False(t, fallbackHit)
				assert.Equal(t, http.StatusOK, rec.Code)
				assert.JSONEq(t, `{"models":[]}`, rec.Body.String())
				return
			}
			assert.True(t, fallbackHit)
			assert.Equal(t, http.StatusNoContent, rec.Code)
		})
	}
}

func TestModelsHandler_NativeModelPinCatalog(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/v1/models", openai.ModelsHandler(func(c *gin.Context) {
		t.Fatal("Codex must not use the fallback provider")
	}, func(_ context.Context, headers http.Header, version string) (providers.CodexModelCatalog, error) {
		assert.Equal(t, "1", headers.Get("X-Weave-Codex-Native-Model-Pin"))
		assert.Equal(t, "0.155.1", version)
		return providers.CodexModelCatalog{Body: []byte(`{"models":[{"slug":"gpt-6-sol"},{"slug":"weave-auto"}]}`), ETag: `W/"catalog"`}, nil
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models?client_version=0.155.1", nil)
	req.Header.Set("X-App", "codex")
	req.Header.Set("X-Weave-Codex-Native-Model-Pin", "1")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"models":[{"slug":"gpt-6-sol"},{"slug":"weave-auto"}]}`, rec.Body.String())
	assert.Equal(t, `W/"catalog"`, rec.Header().Get("ETag"))
}

func TestModelsHandler_CatalogFailureKeepsBundledModels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/v1/models", openai.ModelsHandler(func(c *gin.Context) {
		t.Fatal("Codex must not use the fallback provider")
	}, func(context.Context, http.Header, string) (providers.CodexModelCatalog, error) {
		return providers.CodexModelCatalog{}, errors.New("catalog unavailable")
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req.Header.Set("X-App", "codex")
	req.Header.Set("X-Weave-Codex-Native-Model-Pin", "1")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	assert.JSONEq(t, `{"models":[]}`, rec.Body.String())
	assert.Empty(t, rec.Header().Get("ETag"))
}

func TestCodexCatalogHandler_ServesCatalogForClientVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/v1/codex/models", openai.CodexCatalogHandler(func(_ context.Context, _ http.Header, version string) (providers.CodexModelCatalog, error) {
		if version != "0.164.0" {
			return providers.CodexModelCatalog{}, errors.New("unexpected client version")
		}
		return providers.CodexModelCatalog{Body: []byte(`{"models":[{"slug":"gpt-6-sol"},{"slug":"weave-auto"}]}`), ETag: `W/"catalog"`}, nil
	}))
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/codex/models?client_version=0.164.0", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"models":[{"slug":"gpt-6-sol"},{"slug":"weave-auto"}]}`, rec.Body.String())
	assert.Equal(t, `W/"catalog"`, rec.Header().Get("ETag"))

	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/codex/models", nil))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

type routerModelListBody struct {
	Object string `json:"object"`
	Data   []struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	} `json:"data"`
}

func listedModelIDs(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code)
	var listing routerModelListBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listing))
	assert.Equal(t, "list", listing.Object)
	ids := make([]string, 0, len(listing.Data))
	for _, entry := range listing.Data {
		assert.Equal(t, "model", entry.Object)
		assert.Equal(t, "paymentrequired", entry.OwnedBy)
		ids = append(ids, entry.ID)
	}
	return ids
}

func serveRouterModelList(t *testing.T, models func(context.Context, http.Header) []string) *httptest.ResponseRecorder {
	t.Helper()
	engine := gin.New()
	engine.GET("/v1/models", openai.RouterModelsHandler(models))
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil))
	return rec
}

func TestRouterModelsHandlerListsTheInstallationSelection(t *testing.T) {
	calls := 0
	rec := serveRouterModelList(t, func(context.Context, http.Header) []string {
		calls++
		return []string{"model-b", "model-a", "model-b", ""}
	})

	assert.Equal(t, []string{"auto", "model-b", "model-a"}, listedModelIDs(t, rec))
	assert.Equal(t, 1, calls, "the inventory is read once per request")
}

func TestRouterModelsHandlerWithoutAnInventoryListsOnlyAuto(t *testing.T) {
	assert.Equal(t, []string{"auto"}, listedModelIDs(t, serveRouterModelList(t, nil)))
}
