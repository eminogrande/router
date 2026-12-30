package custom

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"

	"weave-os/router/internal/jsonpath"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

type adapter interface {
	providers.Client
	providers.ModelLister
}

type Client struct {
	protocol string
	adapter  adapter
}

func New(protocol string, upstream adapter) *Client {
	return &Client{protocol: protocol, adapter: upstream}
}

var errCredentials = errors.New("custom endpoint requires its own saved key, URL and model mapping")

func (c *Client) credentials(ctx context.Context) (*requestcontext.Credentials, error) {
	key := requestcontext.CredentialsFromContext(ctx)
	if key == nil || key.Source != requestcontext.SourceBYOK || key.OAuth || key.CredentialError != nil ||
		key.AuthType != "" && key.AuthType != auth.AuthTypeBearer || len(bytes.TrimSpace(key.APIKey)) == 0 ||
		c.protocol == "" || providers.CustomProtocol(key.Provider) != c.protocol {
		return nil, errCredentials
	}
	if providers.ValidateCustomBaseURL(key.BaseURL) != nil {
		return nil, providers.ErrModelDiscoveryDestination
	}
	base := strings.TrimRight(key.BaseURL, "/")
	if c.protocol == "anthropic" {
		base = strings.TrimSuffix(base, "/v1")
	}
	return &requestcontext.Credentials{
		Provider: key.Provider, ExternalKeyID: key.ExternalKeyID, Source: key.Source,
		APIKey: key.APIKey, BaseURL: base, ModelAliases: key.ModelAliases,
	}, nil
}

func (c *Client) Proxy(ctx context.Context, decision router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	key, err := c.credentials(ctx)
	if err != nil {
		return err
	}
	alias := key.ModelAliases[decision.Model]
	if key.Provider != decision.Provider || key.ExternalKeyID == "" || strings.TrimSpace(alias) == "" ||
		router.IsRoutingModel(alias) || !jsonpath.GetBytes(prep.Body, "model").Exists() {
		return errCredentials
	}
	ctx = requestcontext.WithCredentials(ctx, key)
	prep.Headers = nil
	inbound := r.WithContext(ctx)
	inbound.Header = nil
	return c.adapter.Proxy(ctx, decision, prep, w, inbound)
}

func (c *Client) ListModels(ctx context.Context) ([]string, error) {
	key, err := c.credentials(ctx)
	if err != nil {
		return nil, err
	}
	return c.adapter.ListModels(requestcontext.WithCredentials(ctx, key))
}

func (c *Client) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return errCredentials
}
