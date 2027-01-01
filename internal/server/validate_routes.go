package server

import (
	"github.com/gin-gonic/gin"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/server/middleware"
)

func registerValidate(adminAuthed *gin.RouterGroup, authSvc *auth.Service, billingSvc *billing.Service, features Features) {
	adminAuthed.GET("/validate", admin.ValidateHandler)
	for surface, routePath := range map[string]string{
		"messages":  requestcontext.RoutePathMessages,
		"responses": requestcontext.RoutePathResponses,
		"chat":      requestcontext.RoutePathChatCompletions,
	} {
		var fundingCheck []gin.HandlerFunc
		if features.SubscriberAllowance != nil {
			fundingCheck = append(fundingCheck, middleware.WithCallerSubscriber(authSvc), middleware.WithSubscriberAllowance(features.SubscriberAllowance, middleware.CoverageForRoute(routePath, features.SubscriptionCoverage)))
		}
		if billingSvc != nil {
			funding := middleware.FundingForRoute(routePath, features.CustomerFunding)
			fundingCheck = append(fundingCheck,
				middleware.WithBalanceCheck(billingSvc, billing.MinBalanceMicros, funding),
				middleware.WithAPIKeySpendCap(billingSvc, funding),
				middleware.WithDelegatedSpendCap(billingSvc, funding),
				middleware.WithOrgMonthlySpendCap(billingSvc, funding),
				middleware.RequireFundingWhenCreditsDenied(funding),
			)
		}
		adminAuthed.GET("/validate/funding/"+surface, append(fundingCheck, admin.FundingDryRunPassedHandler)...)
	}
}
