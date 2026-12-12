package admin

import (
	"context"
	"errors"
	"net/http"

	"weave-os/router/internal/paymentedge"

	"github.com/gin-gonic/gin"
)

type AccountsSource interface {
	ListAccounts(c context.Context) ([]paymentedge.Account, error)
	GetAccount(c context.Context, id string) (paymentedge.Account, []paymentedge.AccountTurn, error)
}

func AccountsListHandler(source AccountsSource) gin.HandlerFunc {
	return func(c *gin.Context) {
		accounts, err := source.ListAccounts(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "account_list_failed"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"accounts": accounts})
	}
}

func AccountDetailHandler(source AccountsSource) gin.HandlerFunc {
	return func(c *gin.Context) {
		account, turns, err := source.GetAccount(c.Request.Context(), c.Param("id"))
		if errors.Is(err, paymentedge.ErrAccountNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "account_get_failed"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{"account": account, "turns": turns})
	}
}
