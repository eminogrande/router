package server

import (
	"time"

	"github.com/gin-gonic/gin"
	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/auth"
)

func registerHealthOverview(mgmt *gin.RouterGroup, authSvc *auth.Service, readinessChecker admin.HealthChecker, features Features) {
	mgmt.GET("/health", admin.HealthOverviewHandler{
		Auth: authSvc, Policy: features.PolicyStatus, Version: features.Version, Readiness: readinessChecker,
		Outcomes: features.ServingOutcomes, Checklist: features.RefreshChecklist,
		ConfiguredProviders: features.ModelDiscoveryProviders, Now: time.Now,
	}.Handle)
}

func registerAccountViews(mgmt *gin.RouterGroup, features Features) {
	mgmt.GET("/provider-accounts", admin.ProviderAccountsHandler(features.ProviderAccounts))
	mgmt.GET("/paid-wallets", admin.PaidWalletsHandler(features.PaidWallets))
}
