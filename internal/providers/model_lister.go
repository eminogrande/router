package providers

import (
	"context"
	"errors"
)

var ErrModelDiscoveryDestination = errors.New("model discovery destination is not allowed")

var ErrModelDiscoveryTransport = errors.New("model discovery endpoint could not be reached")

type ModelLister interface {
	ListModels(ctx context.Context) ([]string, error)
}

type ModelListEntry struct {
	ID             string  `json:"id"`
	InputUSDPer1M  float64 `json:"input_usd_per_1m,omitempty"`
	OutputUSDPer1M float64 `json:"output_usd_per_1m,omitempty"`
	Priced         bool    `json:"priced"`
}

type ModelEntryLister interface {
	ListModelEntries(ctx context.Context) ([]ModelListEntry, error)
}
