package admin

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"weave-os/router/internal/paymentedge"
)

type PaidWalletReader interface {
	PaidWallets(context.Context, int) ([]paymentedge.PaidWallet, error)
}

func PaidWalletsHandler(reader PaidWalletReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		wallets := []gin.H{}
		if reader != nil {
			rows, err := reader.PaidWallets(c.Request.Context(), 50)
			if err != nil {
				c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "Could not load paying wallets."})
				return
			}
			for _, row := range rows {
				wallets = append(wallets, gin.H{"address": row.Address, "payments": row.Payments, "last_paid": row.LastPaid.UTC()})
			}
		}
		c.JSON(http.StatusOK, gin.H{"enabled": reader != nil, "wallets": wallets})
	}
}
