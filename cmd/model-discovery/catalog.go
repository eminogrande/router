package main

import (
	"encoding/json"
	"os"
	"sort"

	"weave-os/router/internal/router/catalog"
)

const catalogSchema = "nuri-model-catalog-v1"

type catalogDocument struct {
	SchemaVersion string         `json:"schema_version"`
	Models        []catalogModel `json:"models"`
}

type catalogModel struct {
	ID       string           `json:"id"`
	Tier     string           `json:"tier,omitempty"`
	Bindings []catalogBinding `json:"bindings"`
}

type catalogBinding struct {
	Provider       string  `json:"provider"`
	UpstreamID     string  `json:"upstream_id"`
	InputUSDPer1M  float64 `json:"input_usd_per_1m"`
	OutputUSDPer1M float64 `json:"output_usd_per_1m"`
}

func writeCatalogJSON(path string) error {
	document := catalogDocument{SchemaVersion: catalogSchema, Models: make([]catalogModel, 0, len(catalog.Models))}
	for _, model := range catalog.Models {
		if model.ID == "" {
			continue
		}
		entry := catalogModel{ID: model.ID, Tier: model.Tier.String(), Bindings: make([]catalogBinding, 0, len(model.Providers))}
		for _, binding := range model.Providers {
			entry.Bindings = append(entry.Bindings, catalogBinding{
				Provider:       binding.Provider,
				UpstreamID:     catalog.UpstreamIDFor(model.ID, binding.UpstreamID),
				InputUSDPer1M:  binding.Price.InputUSDPer1M,
				OutputUSDPer1M: binding.Price.OutputUSDPer1M,
			})
		}
		document.Models = append(document.Models, entry)
	}
	sort.Slice(document.Models, func(i, j int) bool { return document.Models[i].ID < document.Models[j].ID })
	payload, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(payload, '\n'), 0o600)
}
