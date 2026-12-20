package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"weave-os/router/cmd/sponsorconfig"
	"weave-os/router/internal/basewallet"
	"weave-os/router/internal/config"
	"weave-os/router/internal/paymentedge"
)

func mustRegisterPaymentEdge(engine *gin.Engine, pool paymentedge.PostgresDB) *paymentedge.PostgresJournal {
	if !strings.EqualFold(config.GetOr("ROUTER_PAYMENT_EDGE_ENABLED", "false"), "true") {
		return nil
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
	origin := strings.TrimSuffix(strings.TrimSpace(config.GetOr("ROUTER_X402_PUBLIC_ORIGIN", "https://auto.paymentrequired.com")), "/")
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || origin != "https://"+parsed.Host {
		panic("ROUTER_X402_PUBLIC_ORIGIN must be an HTTPS origin")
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
	defer bootCancel()
	tokenStore, tokenStoreErr := paymentedge.NewPostgresTokenStore(bootCtx, pool)
	if tokenStoreErr != nil {
		panic(tokenStoreErr)
	}
	journal, err := paymentedge.NewPostgresJournal(bootCtx, pool)
	if err != nil {
		panic(err)
	}
	paymentedge.RegisterAdminRoutes(engine, tokenStore, internalBearer)
	paymentedge.RegisterAccountRoutes(engine, journal, origin, walletContractVerifier())
	engine.Use(paymentedge.Middleware(paymentedge.Config{
		Enabled: true, X402PayTo: payTo, X402Amount: amount, Journal: journal, PublicOrigin: origin,
		X402MaxTimeoutSeconds: parseEnvInt("ROUTER_X402_MAX_TIMEOUT_SECONDS", 60),
		L402Enabled:           l402Enabled, Verifier: verifier, TokenStore: tokenStore, InternalRouterKey: internalRouterKey,
	}))
	return journal
}

func walletContractVerifier() paymentedge.ContractVerifier {
	endpoint := strings.TrimSpace(config.GetOr("ROUTER_WALLET_BASE_RPC_URL", ""))
	if endpoint == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		panic("ROUTER_WALLET_BASE_RPC_URL must be a trusted HTTPS endpoint")
	}
	return basewallet.New(endpoint, &http.Client{Timeout: 5 * time.Second})
}

func withFreeChat(next http.Handler, pool paymentedge.PostgresDB) http.Handler {
	key := strings.TrimSpace(config.GetOr("ROUTER_FREE_CHAT_KEY", ""))
	if key != "" && !sponsorconfig.IncludedCodeFastGateway() {
		return paymentedge.PauseFreeChat(next, key)
	}
	return paymentedge.WithFreeChat(next, key,
		config.FreeChatModel(),
		strings.TrimSpace(config.GetOr("ROUTER_INTERNAL_ROUTER_KEY", "")), pool)
}
