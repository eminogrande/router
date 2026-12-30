package main

import (
	"encoding/json"
	"os"
	"sort"

	"weave-os/router/internal/router/catalog"
)

const catalogSchema = "nuri-model-catalog-v1"

type catalogImageCheck struct {
	ImageCount       int `json:"image_count"`
	BlockedModels    int `json:"blocked_models"`
	UnverifiedModels int `json:"unverified_models"`
}

type catalogDocument struct {
	ImageCheck    *catalogImageCheck `json:"image_check,omitempty"`
	SchemaVersion string             `json:"schema_version"`
	Models        []catalogModel     `json:"models"`
}

type catalogModel struct {
	ImageInput string           `json:"image_input,omitempty"`
	ID         string           `json:"id"`
	Tier       string           `json:"tier,omitempty"`
	Bindings   []catalogBinding `json:"bindings"`
}

type catalogBinding struct {
	MaxImagesPerRequest int     `json:"max_images_per_request,omitempty"`
	ImageCheck          string  `json:"image_check,omitempty"`
	Provider            string  `json:"provider"`
	UpstreamID          string  `json:"upstream_id"`
	InputUSDPer1M       float64 `json:"input_usd_per_1m"`
	OutputUSDPer1M      float64 `json:"output_usd_per_1m"`
}

func (c *catalogImageCheck) check(model catalog.Model, entry *catalogModel) {
	entry.ImageInput = "unknown"
	if model.ImageInput == catalog.ImageInputUnsupported {
		entry.ImageInput = "unsupported"
	}
	possible := false
	for i, binding := range model.Providers {
		row := &entry.Bindings[i]
		row.MaxImagesPerRequest = binding.MaxImagesPerRequest
		switch {
		case model.ImageInput == catalog.ImageInputUnsupported:
			row.ImageCheck = "unsupported"
		case !binding.AcceptsImageCount(c.ImageCount):
			row.ImageCheck = "over_limit"
		default:
			row.ImageCheck = "unverified"
			possible = true
		}
	}
	if possible {
		c.UnverifiedModels++
	} else {
		c.BlockedModels++
	}
}

func writeCatalogJSON(path string, imageCount int) error {
	document := catalogDocument{SchemaVersion: catalogSchema, Models: make([]catalogModel, 0, len(catalog.Models))}
	if imageCount > 0 {
		document.ImageCheck = &catalogImageCheck{ImageCount: imageCount}
	}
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
		if document.ImageCheck != nil {
			document.ImageCheck.check(model, &entry)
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
