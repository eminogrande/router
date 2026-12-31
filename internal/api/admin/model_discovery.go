package admin

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"time"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"

	"github.com/gin-gonic/gin"
)

const (
	ModelDiscoveryStatusListed      = "listed"
	ModelDiscoveryStatusUnsupported = "unsupported"
	ModelDiscoveryStatusFailed      = "failed"

	modelDiscoveryProviderTimeout = 15 * time.Second
)

type ModelDiscoveryProvider struct {
	Provider     string                     `json:"provider"`
	Status       string                     `json:"status"`
	ErrorClass   string                     `json:"error_class,omitempty"`
	StatusCode   int                        `json:"status_code,omitempty"`
	UpstreamCode string                     `json:"upstream_code,omitempty"`
	Models       []providers.ModelListEntry `json:"models,omitempty"`
}

type ModelDiscoveryResponse struct {
	Providers []ModelDiscoveryProvider `json:"providers"`
}

func InternalModelDiscoveryHandler(lister dispatch.UpstreamModelEntryLister, configured []string) gin.HandlerFunc {
	names := append([]string(nil), configured...)
	sort.Strings(names)
	return func(c *gin.Context) {
		response := ModelDiscoveryResponse{Providers: make([]ModelDiscoveryProvider, 0, len(names))}
		for _, name := range names {
			response.Providers = append(response.Providers, discoverProvider(c.Request.Context(), lister, name))
		}
		c.JSON(http.StatusOK, response)
	}
}

func discoverProvider(ctx context.Context, lister dispatch.UpstreamModelEntryLister, name string) ModelDiscoveryProvider {
	ctx, cancel := context.WithTimeout(ctx, modelDiscoveryProviderTimeout)
	defer cancel()
	entries, err := lister.ListUpstreamModelEntries(ctx, name, nil)
	if err != nil {
		result := classifyModelDiscoveryError(err)
		result.Provider = name
		observability.FromContext(ctx).Warn("Upstream model discovery failed",
			"provider", name, "status", result.Status, "error_class", result.ErrorClass,
			"status_code", result.StatusCode, "upstream_code", result.UpstreamCode, "err", err)
		return result
	}
	return ModelDiscoveryProvider{Provider: name, Status: ModelDiscoveryStatusListed, Models: entries}
}

func classifyModelDiscoveryError(err error) ModelDiscoveryProvider {
	var statusErr *providers.ModelListHTTPStatusError
	switch {
	case errors.As(err, &statusErr):
		status := ModelDiscoveryStatusFailed
		if statusErr.Status == http.StatusNotFound || statusErr.Status == http.StatusNotImplemented {
			status = ModelDiscoveryStatusUnsupported
		}
		return ModelDiscoveryProvider{Status: status, ErrorClass: "upstream_status", StatusCode: statusErr.Status, UpstreamCode: statusErr.UpstreamCode}
	case errors.Is(err, dispatch.ErrModelListingUnsupported), errors.Is(err, dispatch.ErrProviderNotConfigured):
		return ModelDiscoveryProvider{Status: ModelDiscoveryStatusUnsupported, ErrorClass: "unsupported"}
	case errors.Is(err, providers.ErrModelDiscoveryDestination):
		return ModelDiscoveryProvider{Status: ModelDiscoveryStatusFailed, ErrorClass: "destination"}
	case errors.Is(err, providers.ErrModelDiscoveryTransport):
		return ModelDiscoveryProvider{Status: ModelDiscoveryStatusFailed, ErrorClass: "transport"}
	default:
		return ModelDiscoveryProvider{Status: ModelDiscoveryStatusFailed, ErrorClass: "other"}
	}
}
