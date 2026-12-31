package main

import (
	"encoding/json"
	"os"
	"time"

	"weave-os/router/internal/modeldiscovery"
)

type findingsDocument struct {
	SchemaVersion string             `json:"schema_version"`
	GeneratedAt   string             `json:"generated_at"`
	Providers     []findingsProvider `json:"providers"`
}

type findingsProvider struct {
	Provider     string            `json:"provider"`
	Status       string            `json:"status"`
	ErrorClass   string            `json:"error_class,omitempty"`
	StatusCode   int               `json:"status_code,omitempty"`
	UpstreamCode string            `json:"upstream_code,omitempty"`
	Known        []findingsBinding `json:"known,omitempty"`
	Unbound      []findingsUnbound `json:"unbound,omitempty"`
	Dropped      []findingsBinding `json:"dropped,omitempty"`
}

type findingsBinding struct {
	ModelID        string   `json:"model_id"`
	UpstreamID     string   `json:"upstream_id"`
	Tier           string   `json:"tier,omitempty"`
	OtherProviders []string `json:"other_providers,omitempty"`
}

type findingsUnbound struct {
	ID             string  `json:"id"`
	Priced         bool    `json:"priced"`
	InputUSDPer1M  float64 `json:"input_usd_per_1m"`
	OutputUSDPer1M float64 `json:"output_usd_per_1m"`
	NearestModelID string  `json:"nearest_model_id,omitempty"`
	BoundUpstream  string  `json:"bound_upstream_id,omitempty"`
}

func writeFindings(path string, now time.Time, results []providerResult) error {
	if path == "" {
		return nil
	}
	document := findingsDocument{
		SchemaVersion: findingsSchema,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		Providers:     make([]findingsProvider, 0, len(results)),
	}
	for _, result := range results {
		provider := findingsProvider{
			Provider:     result.name,
			Status:       result.outcome.String(),
			ErrorClass:   result.errorClass,
			StatusCode:   result.statusCode,
			UpstreamCode: result.upstreamCode,
		}
		if result.outcome == outcomeListed {
			provider.ErrorClass = ""
			provider.UpstreamCode = ""
			provider.Known = bindingFindings(result.findings.Known)
			provider.Dropped = bindingFindings(result.findings.Dropped)
			for _, unbound := range result.findings.Unbound {
				provider.Unbound = append(provider.Unbound, findingsUnbound{
					ID:             unbound.Offered.ID,
					Priced:         unbound.Offered.Priced,
					InputUSDPer1M:  unbound.Offered.InputUSDPer1M,
					OutputUSDPer1M: unbound.Offered.OutputUSDPer1M,
					NearestModelID: unbound.NearestModelID,
					BoundUpstream:  unbound.BoundUpstreamID,
				})
			}
		}
		document.Providers = append(document.Providers, provider)
	}
	payload, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(payload, '\n'), 0o600)
}

func bindingFindings(bindings []modeldiscovery.Binding) []findingsBinding {
	out := make([]findingsBinding, 0, len(bindings))
	for _, binding := range bindings {
		out = append(out, findingsBinding{
			ModelID:        binding.ModelID,
			UpstreamID:     binding.UpstreamID,
			Tier:           binding.Tier,
			OtherProviders: binding.OtherProviders,
		})
	}
	return out
}
