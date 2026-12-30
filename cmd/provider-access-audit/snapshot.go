package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"
)

const snapshotSchema = "provider-access-snapshot-v1"

const (
	planSubscription = "subscription"
	planPayg         = "payg"
	planUnknown      = "unknown"

	statusAvailable     = "available"
	statusListingFailed = "listing_failed"

	provenanceIncluded     = "included"
	provenancePayg         = "payg"
	provenanceCatalog      = "catalog"
	provenanceExplicitZero = "explicit_zero"
	provenanceEstimated    = "estimated"
	provenanceMissing      = "missing"
)

type snapshot struct {
	SchemaVersion string     `json:"schema_version"`
	CapturedAt    string     `json:"captured_at,omitempty"`
	Endpoints     []endpoint `json:"endpoints"`
	Bindings      []binding  `json:"bindings"`
}

type endpoint struct {
	ID         string `json:"id"`
	Provider   string `json:"provider"`
	Protocol   string `json:"protocol"`
	Plan       string `json:"plan"`
	PlanLimits string `json:"plan_limits,omitempty"`
	Status     string `json:"status"`
}

type binding struct {
	Model                    string `json:"model"`
	Endpoint                 string `json:"endpoint"`
	UpstreamID               string `json:"upstream_id"`
	ForceModelOnly           bool   `json:"force_model_only,omitempty"`
	SubscriptionOverflowOnly bool   `json:"subscription_overflow_only,omitempty"`
	Price                    price  `json:"price"`
}

type price struct {
	Provenance     string   `json:"provenance"`
	InputUSDPer1M  *float64 `json:"input_usd_per_1m,omitempty"`
	OutputUSDPer1M *float64 `json:"output_usd_per_1m,omitempty"`
}

func loadSnapshot(path string) (snapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return snapshot{}, err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return snapshot{}, fmt.Errorf("%s: %w", path, err)
	}
	for _, required := range []string{"endpoints", "bindings"} {
		if value, ok := keys[required]; !ok || string(value) == "null" {
			return snapshot{}, fmt.Errorf("%s: missing %s array", path, required)
		}
	}
	var doc snapshot
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return snapshot{}, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return snapshot{}, fmt.Errorf("%s: trailing data after snapshot", path)
	}
	if doc.Endpoints == nil || doc.Bindings == nil {
		return snapshot{}, fmt.Errorf("%s: endpoints and bindings must be arrays", path)
	}
	if err := doc.validate(); err != nil {
		return snapshot{}, fmt.Errorf("%s: %w", path, err)
	}
	return doc, nil
}

func (s snapshot) validate() error {
	if s.SchemaVersion != snapshotSchema {
		return fmt.Errorf("schema_version %q, want %q", s.SchemaVersion, snapshotSchema)
	}
	endpoints := map[string]bool{}
	for _, ep := range s.Endpoints {
		if ep.ID == "" {
			return fmt.Errorf("endpoint with empty id")
		}
		if endpoints[ep.ID] {
			return fmt.Errorf("duplicate endpoint %q", ep.ID)
		}
		endpoints[ep.ID] = true
		if ep.Provider == "" {
			return fmt.Errorf("endpoint %q: empty provider", ep.ID)
		}
		switch ep.Plan {
		case planSubscription, planPayg, planUnknown:
		default:
			return fmt.Errorf("endpoint %q: unknown plan %q", ep.ID, ep.Plan)
		}
		switch ep.Status {
		case statusAvailable, statusListingFailed:
		default:
			return fmt.Errorf("endpoint %q: unknown status %q", ep.ID, ep.Status)
		}
	}
	seen := map[string]bool{}
	for _, b := range s.Bindings {
		if b.Model == "" {
			return fmt.Errorf("binding with empty model")
		}
		if !endpoints[b.Endpoint] {
			return fmt.Errorf("binding %s: unknown endpoint %q", b.Model, b.Endpoint)
		}
		switch b.Price.Provenance {
		case provenanceIncluded, provenancePayg, provenanceCatalog,
			provenanceExplicitZero, provenanceEstimated, provenanceMissing:
		default:
			return fmt.Errorf("binding %s/%s: unknown price provenance %q", b.Model, b.Endpoint, b.Price.Provenance)
		}
		if err := b.Price.validate(); err != nil {
			return fmt.Errorf("binding %s/%s: %w", b.Model, b.Endpoint, err)
		}
		key := routeKey(b.Model, b.Endpoint)
		if seen[key] {
			return fmt.Errorf("duplicate route %s via %s", b.Model, b.Endpoint)
		}
		seen[key] = true
	}
	return nil
}

func (p price) validate() error {
	for _, rate := range []*float64{p.InputUSDPer1M, p.OutputUSDPer1M} {
		if rate != nil && *rate < 0 {
			return fmt.Errorf("negative rate %v", *rate)
		}
	}
	switch p.Provenance {
	case provenanceExplicitZero:
		for _, rate := range []*float64{p.InputUSDPer1M, p.OutputUSDPer1M} {
			if rate != nil && *rate != 0 {
				return fmt.Errorf("explicit_zero with nonzero rate %v", *rate)
			}
		}
	}
	return nil
}

func routeKey(model, endpointID string) string {
	return model + "\x00" + endpointID
}

func exportCatalogSnapshot(now time.Time) snapshot {
	doc := snapshot{
		SchemaVersion: snapshotSchema,
		CapturedAt:    now.UTC().Format(time.RFC3339),
		Endpoints:     []endpoint{},
		Bindings:      []binding{},
	}
	endpoints := map[string]endpoint{}
	for _, model := range catalog.Models {
		if model.ID == "" {
			continue
		}
		for _, pb := range model.Providers {
			ep, ok := endpoints[pb.Provider]
			if !ok {
				ep = endpoint{
					ID:       pb.Provider,
					Provider: pb.Provider,
					Protocol: endpointProtocol(pb.Provider),
					Plan:     endpointPlan(pb.Provider),
					Status:   statusAvailable,
				}
				endpoints[pb.Provider] = ep
			}
			doc.Bindings = append(doc.Bindings, binding{
				Model:                    model.ID,
				Endpoint:                 pb.Provider,
				UpstreamID:               catalog.UpstreamIDFor(model.ID, pb.UpstreamID),
				ForceModelOnly:           pb.ForceModelOnly,
				SubscriptionOverflowOnly: pb.SubscriptionOverflowOnly,
				Price:                    exportPrice(ep.Plan, pb),
			})
		}
	}
	for _, ep := range endpoints {
		doc.Endpoints = append(doc.Endpoints, ep)
	}
	sort.Slice(doc.Endpoints, func(i, j int) bool { return doc.Endpoints[i].ID < doc.Endpoints[j].ID })
	sort.Slice(doc.Bindings, func(i, j int) bool {
		if doc.Bindings[i].Model != doc.Bindings[j].Model {
			return doc.Bindings[i].Model < doc.Bindings[j].Model
		}
		return doc.Bindings[i].Endpoint < doc.Bindings[j].Endpoint
	})
	return doc
}

func endpointProtocol(provider string) string {
	switch providers.FamilyFor(provider) {
	case providers.FamilyAnthropic:
		return "anthropic"
	case providers.FamilyOpenAICompat:
		return "openai"
	default:
		if protocol := providers.CustomProtocol(provider); protocol != "" {
			return protocol
		}
		return "unknown"
	}
}

func endpointPlan(provider string) string {
	switch providers.CodeFastBillingPool(provider) {
	case providers.CodeFastPoolUnlimited:
		return planSubscription
	case providers.CodeFastPoolPAYG:
		return planPayg
	}
	if providers.IsCodeFastProvider(provider) {
		return planSubscription
	}
	return planUnknown
}

func exportPrice(plan string, pb catalog.ProviderBinding) price {
	if plan == planSubscription && pb.CodeFastIncluded && providers.CodeFastBillingPool(pb.Provider) == providers.CodeFastPoolUnlimited {
		return price{Provenance: provenanceIncluded}
	}
	if providers.CodeFastBillingPool(pb.Provider) == providers.CodeFastPoolPAYG {
		if pb.Price.InputUSDPer1M == 0 && pb.Price.OutputUSDPer1M == 0 {
			return price{Provenance: provenanceMissing}
		}
		return price{
			Provenance:     provenancePayg,
			InputUSDPer1M:  floatPtr(pb.Price.InputUSDPer1M),
			OutputUSDPer1M: floatPtr(pb.Price.OutputUSDPer1M),
		}
	}
	if pb.Price.InputUSDPer1M == 0 && pb.Price.OutputUSDPer1M == 0 {
		return price{Provenance: provenanceMissing}
	}
	return price{
		Provenance:     provenanceCatalog,
		InputUSDPer1M:  floatPtr(pb.Price.InputUSDPer1M),
		OutputUSDPer1M: floatPtr(pb.Price.OutputUSDPer1M),
	}
}

func floatPtr(v float64) *float64 { return &v }
