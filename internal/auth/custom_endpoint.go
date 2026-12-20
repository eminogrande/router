package auth

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

const CustomEndpoint = "custom"

var ErrInvalidEndpoint = errors.New("a custom endpoint needs a name, an HTTPS URL and an API key for a supported protocol")

var endpointModelID = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._:@+~/-]*$`)

func ValidateEndpointAliases(aliases map[string]string) error {
	if len(aliases) > maxModelAliases {
		return ErrInvalidModelAlias
	}
	for model, wire := range aliases {
		for _, id := range []string{model, wire} {
			if len(id) > maxModelAliasLength || !endpointModelID.MatchString(id) || strings.EqualFold(id, router.ModelAutomaticAlias) || router.IsRoutingModel(strings.ToLower(id)) {
				return ErrInvalidModelAlias
			}
		}
	}
	return nil
}

func InCustomEndpointNamespace(id string) bool {
	return strings.HasPrefix(id, CustomEndpoint+"_")
}

func (s *Service) prepareEndpoint(ctx context.Context, installationID string, p *UpsertExternalAPIKeyParams, baseURL *string) (string, error) {
	if p.Provider != CustomEndpoint && !InCustomEndpointNamespace(p.Provider) {
		if p.Protocol != "" {
			return "", ErrInvalidEndpoint
		}
		return "", nil
	}
	if err := p.validateEndpoint(baseURL); err != nil {
		return "", err
	}
	if p.Provider == CustomEndpoint {
		if p.Name == nil {
			return "", ErrInvalidEndpoint
		}
		id, err := providers.NewCustomID(p.Protocol)
		if err != nil {
			return "", ErrInvalidEndpoint
		}
		p.Provider = id
		return "", nil
	}
	protocol := providers.CustomProtocol(p.Provider)
	if protocol == "" || p.Protocol != "" && protocol != p.Protocol {
		return "", ErrInvalidEndpoint
	}
	keys, err := s.ListExternalAPIKeys(ctx, installationID)
	if err != nil {
		return "", err
	}
	for _, key := range keys {
		if key.Provider != p.Provider || key.InstallationID != installationID {
			continue
		}
		if key.BaseURL != *baseURL {
			return "", ErrInvalidEndpoint
		}
		if p.Name == nil {
			p.Name = key.Name
		}
		if p.ModelAliases == nil {
			p.ModelAliases = key.ModelAliases
		}
		return key.ID, nil
	}
	return "", ErrExternalAPIKeyNotFound
}

func (p *UpsertExternalAPIKeyParams) validateEndpoint(baseURL *string) error {
	if baseURL == nil || providers.ValidateCustomBaseURL(*baseURL) != nil || strings.TrimSpace(p.RawKey) == "" ||
		p.AuthType != "" && p.AuthType != AuthTypeBearer || p.IdentityHeader != nil || p.IdentityHeaderFormat != nil || p.BaggageHeader != nil ||
		len(p.ForwardedClientHeaders) != 0 || p.AuthAccount != nil || p.AuthUser != nil || p.FederationConfig != nil {
		return ErrInvalidEndpoint
	}
	if p.Name != nil {
		name := strings.TrimSpace(*p.Name)
		if name == "" || len(name) > 255 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return ErrInvalidEndpoint
		}
		p.Name = &name
	}
	return ValidateEndpointAliases(p.ModelAliases)
}
