package main

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"weave-os/router/internal/config"
	"weave-os/router/internal/paymentedge"
)

func mustRegisterPaymentEdge(engine *gin.Engine, pool paymentedge.PostgresDB) {
	if !strings.EqualFold(config.GetOr("ROUTER_PAYMENT_EDGE_ENABLED", "false"), "true") {
		return
	}
	payTo := strings.TrimSpace(config.GetOr("ROUTER_X402_PAY_TO", ""))
	amount := config.GetOr("ROUTER_X402_AMOUNT", paymentedge.DefaultX402Amount)
	internalBearer := strings.TrimSpace(config.GetOr("ROUTER_INTERNAL_BEARER", ""))
	internalRouterKey := strings.TrimSpace(config.GetOr("ROUTER_INTERNAL_ROUTER_KEY", ""))
	l402Enabled := strings.EqualFold(config.GetOr("ROUTER_L402_ENABLED", "true"), "true")
	l402Secret := []byte(config.GetOr("ROUTER_L402_MACAROON_SECRET", ""))
	if internalBearer == "" {
		panic("ROUTER_INTERNAL_BEARER is required when ROUTER_PAYMENT_EDGE_ENABLED=true")
	}
	if !strings.HasPrefix(internalRouterKey, "rk_") || len(internalRouterKey) <= len("rk_") {
		panic("ROUTER_INTERNAL_ROUTER_KEY must be an active rk_* key")
	}
	if l402Enabled && len(l402Secret) == 0 {
		panic("ROUTER_L402_MACAROON_SECRET is required when ROUTER_L402_ENABLED=true")
	}
	verifier, verifierErr := paymentedge.NewPayAIVerifier(paymentedge.PayAIConfig{
		PayTo: payTo, MinAmountAtomic: amount,
		FacilitatorURL:     config.GetOr("ROUTER_X402_FACILITATOR_URL", paymentedge.DefaultFacilitatorURL),
		L402MacaroonSecret: l402Secret,
	})
	if verifierErr != nil {
		panic(verifierErr)
	}
	bootCtx, bootCancel := context.WithTimeout(context.Background(), 5*time.Second)
	tokenStore, tokenStoreErr := paymentedge.NewPostgresTokenStore(bootCtx, pool)
	bootCancel()
	if tokenStoreErr != nil {
		panic(tokenStoreErr)
	}
	paymentedge.RegisterAdminRoutes(engine, tokenStore, internalBearer)
	engine.Use(paymentedge.Middleware(paymentedge.Config{
		Enabled: true, X402PayTo: payTo, X402Amount: amount,
		X402MaxTimeoutSeconds: parseEnvInt("ROUTER_X402_MAX_TIMEOUT_SECONDS", 60),
		L402Enabled:           l402Enabled, Verifier: verifier, TokenStore: tokenStore, InternalRouterKey: internalRouterKey,
	}))
}

func withFreeChat(next http.Handler) http.Handler {
	return paymentedge.WithFreeChat(next,
		strings.TrimSpace(config.GetOr("ROUTER_FREE_CHAT_KEY", "")),
		strings.TrimSpace(config.GetOr("ROUTER_FREE_CHAT_MODEL", "")),
		strings.TrimSpace(config.GetOr("ROUTER_INTERNAL_ROUTER_KEY", "")))
}
