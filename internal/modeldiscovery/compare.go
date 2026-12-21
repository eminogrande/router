package modeldiscovery

import (
	"sort"

	"weave-os/router/internal/router/catalog"
)

type Offered struct {
	ID             string
	InputUSDPer1M  float64
	OutputUSDPer1M float64
	Priced         bool
}

type Binding struct {
	ModelID        string
	Provider       string
	UpstreamID     string
	Tier           string
	OtherProviders []string
}

type Unbound struct {
	Offered         Offered
	NearestModelID  string
	BoundUpstreamID string
}

type Findings struct {
	Provider   string
	Advertised int
	Known      []Binding
	Unbound    []Unbound
	Dropped    []Binding
}

func CatalogBindings(provider string) []Binding {
	bindings := make([]Binding, 0, 8)
	for _, model := range catalog.Models {
		if model.ID == "" {
			continue
		}
		others := otherProviders(model, provider)
		for _, binding := range model.Providers {
			if binding.Provider != provider {
				continue
			}
			bindings = append(bindings, Binding{
				ModelID:        model.ID,
				Provider:       provider,
				UpstreamID:     catalog.UpstreamIDFor(model.ID, binding.UpstreamID),
				Tier:           model.Tier.String(),
				OtherProviders: others,
			})
		}
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].ModelID != bindings[j].ModelID {
			return bindings[i].ModelID < bindings[j].ModelID
		}
		return bindings[i].UpstreamID < bindings[j].UpstreamID
	})
	return bindings
}

func otherProviders(model catalog.Model, provider string) []string {
	others := make([]string, 0, len(model.Providers))
	for _, binding := range model.Providers {
		if binding.Provider != provider {
			others = append(others, binding.Provider)
		}
	}
	return others
}

func Compare(provider string, offered []Offered, bindings []Binding) Findings {
	advertised := dedupeOffered(offered)
	offeredIDs := make(map[string]struct{}, len(advertised))
	for _, model := range advertised {
		offeredIDs[model.ID] = struct{}{}
	}
	bound := make(map[string]struct{}, len(bindings))
	for _, binding := range bindings {
		bound[binding.UpstreamID] = struct{}{}
	}
	findings := Findings{Provider: provider, Advertised: len(advertised)}
	for _, binding := range bindings {
		if _, ok := offeredIDs[binding.UpstreamID]; ok {
			findings.Known = append(findings.Known, binding)
			continue
		}
		findings.Dropped = append(findings.Dropped, binding)
	}
	for _, model := range advertised {
		if _, ok := bound[model.ID]; ok {
			continue
		}
		nearest, upstream := nearestCatalogBinding(provider, model.ID)
		findings.Unbound = append(findings.Unbound, Unbound{
			Offered:         model,
			NearestModelID:  nearest,
			BoundUpstreamID: upstream,
		})
	}
	sort.Slice(findings.Unbound, func(i, j int) bool {
		return findings.Unbound[i].Offered.ID < findings.Unbound[j].Offered.ID
	})
	return findings
}

func dedupeOffered(offered []Offered) []Offered {
	seen := make(map[string]struct{}, len(offered))
	out := make([]Offered, 0, len(offered))
	for _, model := range offered {
		if model.ID == "" {
			continue
		}
		if _, dup := seen[model.ID]; dup {
			continue
		}
		seen[model.ID] = struct{}{}
		out = append(out, model)
	}
	return out
}

func nearestCatalogBinding(provider, advertisedID string) (string, string) {
	if model, ok := catalog.ByID(advertisedID); ok {
		return model.ID, boundUpstreamID(model, provider)
	}
	for _, model := range catalog.Models {
		for _, binding := range model.Providers {
			if catalog.UpstreamIDFor(model.ID, binding.UpstreamID) == advertisedID {
				return model.ID, boundUpstreamID(model, provider)
			}
		}
	}
	return "", ""
}

func boundUpstreamID(model catalog.Model, provider string) string {
	for _, binding := range model.Providers {
		if binding.Provider == provider {
			return catalog.UpstreamIDFor(model.ID, binding.UpstreamID)
		}
	}
	return ""
}
