package admin

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/provideraccounts"
)

func ProviderAccountsHandler(service *provideraccounts.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		if service == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "Provider accounts are not configured."})
			return
		}
		response, err := service.Get(c.Request.Context())
		if err != nil {
			observability.FromGin(c).Error("Failed to read provider accounts", "err", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch provider accounts."})
			return
		}
		c.JSON(http.StatusOK, response)
	}
}
