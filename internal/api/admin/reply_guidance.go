package admin

import (
	"errors"
	"net/http"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/server/middleware"

	"github.com/gin-gonic/gin"
)

const (
	replyGuidanceModeOn      = "on"
	replyGuidanceModeOff     = "off"
	replyGuidanceModeInherit = "inherit"
)

type replyGuidanceActionFirstResponse struct {
	Mode              string `json:"mode"`
	OverridesDisabled bool   `json:"overrides_disabled"`
}

type updateReplyGuidanceActionFirstRequest struct {
	Mode string `json:"mode"`
}

func replyGuidanceActionFirstResponseFor(installation *auth.Installation, overridesDisabled bool) replyGuidanceActionFirstResponse {
	mode := replyGuidanceModeInherit
	if installation != nil {
		if enabled, ok := installation.FlagOverrides.Bools[flags.KeyReplyGuidanceActionFirst]; ok {
			mode = replyGuidanceModeOff
			if enabled {
				mode = replyGuidanceModeOn
			}
		}
	}
	return replyGuidanceActionFirstResponse{Mode: mode, OverridesDisabled: overridesDisabled}
}

func GetReplyGuidanceActionFirstHandler(authSvc *auth.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		installation := middleware.InstallationFrom(c)
		if installation == nil {
			if middleware.AdminPrincipalFrom(c) == nil {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid_key"})
				return
			}
			existing, found, err := authSvc.FindAdminInstallation(c.Request.Context())
			if err != nil {
				observability.FromGin(c).Error("Failed to read reply guidance setting", "err", err)
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "Failed to read reply guidance setting."})
				return
			}
			if found {
				installation = existing
			}
		}
		c.JSON(http.StatusOK, replyGuidanceActionFirstResponseFor(installation, authSvc.FlagOverridesDisabled()))
	}
}

func UpdateReplyGuidanceActionFirstHandler(authSvc *auth.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		log := observability.FromGin(c)
		var req updateReplyGuidanceActionFirstRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "Invalid request body."})
			return
		}
		var enabled *bool
		switch req.Mode {
		case replyGuidanceModeOn:
			value := true
			enabled = &value
		case replyGuidanceModeOff:
			value := false
			enabled = &value
		case replyGuidanceModeInherit:
		default:
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "mode must be on, off, or inherit."})
			return
		}
		installation, ok := resolveInstallation(c, authSvc)
		if !ok {
			return
		}
		if err := authSvc.SetInstallationReplyGuidanceActionFirst(c.Request.Context(), installation.ExternalID, installation.ID, enabled); err != nil {
			switch {
			case errors.Is(err, auth.ErrFlagOverridesDisabled):
				c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "flag_overrides_disabled"})
			case errors.Is(err, auth.ErrInstallationNotFound):
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "Installation not found."})
			default:
				log.Error("Failed to update reply guidance setting", "err", err, "installation_id", installation.ID)
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "Failed to update reply guidance setting."})
			}
			return
		}
		mode := replyGuidanceModeInherit
		if enabled != nil {
			mode = replyGuidanceModeOff
			if *enabled {
				mode = replyGuidanceModeOn
			}
		}
		c.JSON(http.StatusOK, replyGuidanceActionFirstResponse{Mode: mode, OverridesDisabled: authSvc.FlagOverridesDisabled()})
	}
}
