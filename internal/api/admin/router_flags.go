package admin

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func RouterFlagsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"flags": gin.H{}})
	}
}
