package server

import (
	"net/http"
	"time"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/auth"
	"weave-os/router/internal/server/middleware"

	"github.com/gin-gonic/gin"
)

func registerSelfHostedAdmin(engine *gin.Engine, authSvc *auth.Service, services Services, hmmModels admin.HMMRosterSource, byokRequiresOptIn bool, features Features) {
	routingCatalog := services.RoutingCatalog

	engine.GET("/", func(c *gin.Context) { c.Redirect(http.StatusFound, "/ui") })
	registerUIStatic(engine, "./assets/ui")

	authPublic := engine.Group("/admin/v1/auth", middleware.WithTimeout(adminTimeout))
	authPublic.POST("/login", admin.LoginHandler(authSvc, features.Admin))
	authPublic.POST("/logout", admin.LogoutHandler(features.Admin))
	authPublic.GET("/me", admin.MeHandler(authSvc, features.Admin))

	metrics := engine.Group("/admin/v1", middleware.WithTimeout(adminTimeout), middleware.WithAdminOrAuth(authSvc, byokRequiresOptIn))
	metrics.GET("/metrics/summary", admin.MetricsSummaryHandler(features.TelemetryQueries))
	metrics.GET("/metrics/timeseries", admin.MetricsTimeseriesHandler(features.TelemetryQueries))
	metrics.GET("/metrics/details", admin.MetricsDetailsHandler(features.TelemetryQueries))
	metrics.GET("/metrics/model-breakdown", admin.MetricsModelBreakdownHandler(features.TelemetryQueries))
	metrics.GET("/metrics/series", admin.MetricsSeriesHandler(features.TelemetryQueries))
	metrics.GET("/metrics/report-summary", admin.MetricsReportSummaryHandler(features.TelemetryQueries))
	metrics.GET("/metrics/people", admin.MetricsPeopleHandler(features.TelemetryQueries))
	metrics.GET("/metrics/drill-down", admin.MetricsDrillDownHandler(features.TelemetryQueries))
	metrics.GET("/metrics/individuals", admin.MetricsIndividualsHandler(features.TelemetryQueries))
	metrics.GET("/subscription-pool", admin.SubscriptionPoolHandler(features.TelemetryQueries, features.SubscriptionPoolsEnabled, time.Now))

	mgmt := engine.Group("/admin/v1", middleware.WithTimeout(adminTimeout), middleware.WithAdminOnly(authSvc))
	mgmt.GET("/keys", admin.ListAPIKeysHandler(authSvc))
	mgmt.POST("/keys", admin.IssueAPIKeyHandler(authSvc))
	mgmt.POST("/keys/:id/rotate", admin.RotateAPIKeyHandler(authSvc))
	mgmt.DELETE("/keys/:id", admin.DeleteAPIKeyHandler(authSvc))
	mgmt.GET("/router/flags", admin.RouterFlagsHandler())
	mgmt.GET("/provider-keys", admin.ListExternalKeysHandler(authSvc))
	mgmt.POST("/provider-keys", admin.UpsertExternalKeyHandler(authSvc, hmmModels, features.Admin))
	mgmt.PUT("/provider-keys/:id/model-aliases", admin.UpdateExternalKeyAliasesHandler(authSvc, hmmModels))
	mgmt.PUT("/provider-keys/:id/funding-priority", admin.UpdateExternalKeyFundingPriorityHandler(authSvc))
	mgmt.GET("/provider-keys/:id/models", admin.ListUpstreamModelsHandler(authSvc, services.UpstreamModels))
	mgmt.POST("/provider-keys/discover-models", admin.DiscoverModelsHandler(services.UpstreamModels))
	mgmt.DELETE("/provider-keys/:id", admin.DeleteExternalKeyHandler(authSvc))
	mgmt.GET("/config", admin.ConfigHandler(features.Admin))
	mgmt.GET("/onboarding", admin.OnboardingHandler(authSvc))
	mgmt.GET("/routing-preferences", admin.GetRoutingPreferencesHandler(authSvc))
	mgmt.PUT("/routing-preferences", admin.UpdateRoutingPreferencesHandler(authSvc))
	mgmt.GET("/content-capture", admin.GetContentCaptureHandler(authSvc, features.ContentCaptureMode))
	mgmt.PUT("/content-capture", admin.UpdateContentCaptureHandler(authSvc, features.ContentCaptureMode))
	registerInstallationModelRoutes(mgmt, authSvc, hmmModels, services.ResolveModelName)
	if features.SubscriptionLogins != nil && features.SubscriptionLoginOwners != nil {
		loginGroup := engine.Group("/admin/v1/subscription-logins", middleware.WithTimeout(time.Minute), middleware.WithAdminOnly(authSvc))
		loginGroup.POST("/start", admin.AdminStartSubscriptionLoginHandler(authSvc, features.SubscriptionLogins, features.SubscriptionLoginOwners))
		loginGroup.POST("/complete", admin.AdminCompleteSubscriptionLoginHandler(authSvc, features.SubscriptionLogins, features.SubscriptionLoginOwners))
	}
	if hmmModels != nil {
		mgmt.GET("/excluded-models", admin.GetExcludedModelsHandler(authSvc, routingCatalog))
		mgmt.PUT("/excluded-models", admin.UpdateExcludedModelsHandler(authSvc, routingCatalog))
		mgmt.GET("/allowed-models", admin.GetAllowedModelsHandler(authSvc))
		mgmt.PUT("/allowed-models", admin.UpdateAllowedModelsHandler(authSvc, routingCatalog))
		registerInstallationProviderRoutes(mgmt, authSvc, hmmModels, routingCatalog)
	}
}
