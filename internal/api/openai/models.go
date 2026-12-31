package openai

import (
	"context"
	"net/http"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"

	"github.com/gin-gonic/gin"
)

type codexModelsResponse struct {
	Models []struct{} `json:"models"`
}

func ModelsHandler(fallback gin.HandlerFunc, codexCatalog func(context.Context, http.Header, string) (providers.CodexModelCatalog, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := requestcontext.ClientIdentityFromHeaders(c.Request.Header)
		if id.ClientApp != requestcontext.ClientAppCodex {
			fallback(c)
			return
		}
		if c.GetHeader(requestcontext.CodexNativeModelPinHeader) != "1" {
			c.JSON(http.StatusOK, codexModelsResponse{Models: []struct{}{}})
			return
		}
		catalog, err := codexCatalog(c.Request.Context(), c.Request.Header, c.Query("client_version"))
		if err != nil {
			observability.FromGin(c).Warn("Codex model catalog unavailable", "err", err)
			c.JSON(http.StatusOK, codexModelsResponse{Models: []struct{}{}})
			return
		}
		writeCodexCatalog(c, catalog)
	}
}

func CodexCatalogHandler(catalog func(context.Context, http.Header, string) (providers.CodexModelCatalog, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		selection, err := catalog(c.Request.Context(), c.Request.Header, c.Query("client_version"))
		if err != nil {
			observability.FromGin(c).Error("Codex model catalog unavailable", "err", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "codex_model_catalog_unavailable"})
			return
		}
		writeCodexCatalog(c, selection)
	}
}

func writeCodexCatalog(c *gin.Context, catalog providers.CodexModelCatalog) {
	if catalog.ETag != "" {
		c.Header("ETag", catalog.ETag)
	}
	c.Data(http.StatusOK, "application/json", catalog.Body)
}

type routerModelEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

type routerModelList struct {
	Object string             `json:"object"`
	Data   []routerModelEntry `json:"data"`
}

func RouterModelsHandler(models func(context.Context, http.Header) []string) gin.HandlerFunc {
	return func(c *gin.Context) {
		entries := make([]routerModelEntry, 0, 64)
		seen := map[string]struct{}{}
		add := func(id string) {
			if id == "" {
				return
			}
			if _, ok := seen[id]; ok {
				return
			}
			seen[id] = struct{}{}
			entries = append(entries, routerModelEntry{ID: id, Object: "model", OwnedBy: "paymentrequired"})
		}
		add(router.ModelAutomaticAlias)
		if models != nil {
			for _, id := range models(c.Request.Context(), c.Request.Header) {
				add(id)
			}
		}
		c.JSON(http.StatusOK, routerModelList{Object: "list", Data: entries})
	}
}
