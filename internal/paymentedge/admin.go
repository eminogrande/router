package paymentedge

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// RegisterAdminRoutes adds bearer-protected nuri_sk_* lifecycle endpoints.
func RegisterAdminRoutes(engine *gin.Engine, store TokenStore, internalBearer string) {
	group := engine.Group("/v1/internal/nuri-keys")
	group.Use(func(c *gin.Context) {
		scheme, presented := authorizationParts(c.GetHeader("Authorization"))
		if internalBearer == "" || !strings.EqualFold(scheme, "Bearer") ||
			subtle.ConstantTimeCompare([]byte(presented), []byte(internalBearer)) != 1 {
			c.Header("Cache-Control", "no-store")
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	})

	group.POST("", func(c *gin.Context) {
		var input struct {
			Name string `json:"name"`
		}
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
			return
		}
		created, err := store.Create(c.Request.Context(), input.Name)
		if errors.Is(err, ErrInvalidTokenName) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_name"})
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "token_creation_failed"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusCreated, created)
	})

	group.GET("", func(c *gin.Context) {
		tokens, err := store.List(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "token_list_failed"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"keys": tokens})
	})

	group.DELETE("/:id", func(c *gin.Context) {
		token, err := store.Revoke(c.Request.Context(), c.Param("id"))
		if errors.Is(err, ErrTokenNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "token_revocation_failed"})
			return
		}
		c.JSON(http.StatusOK, token)
	})
}
