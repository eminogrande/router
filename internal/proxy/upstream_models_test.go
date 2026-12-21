package proxy_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listerClient is a providers.Client that also lists models, recording the
// credentials it saw so tests can assert they were placed in context.
type listerClient struct {
	models    []string
	seenCreds *requestcontext.Credentials
}

func (c *listerClient) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *listerClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *listerClient) ListModels(ctx context.Context) ([]string, error) {
	c.seenCreds = credentials.CredentialsFromContext(ctx)
	return c.models, nil
}

// nonListerClient has no model-listing surface.
type nonListerClient struct{}

func (nonListerClient) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (nonListerClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

func upstreamModelsService(providerMap map[string]providers.Client) *proxy.Service {
	return proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(providerMap), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts())
}

func TestListUpstreamModels_PassesCredentialsToLister(t *testing.T) {
	lister := &listerClient{models: []string{"cortex-a", "cortex-b"}}
	svc := upstreamModelsService(map[string]providers.Client{providers.ProviderOpenAIGateway: lister})

	creds := &requestcontext.Credentials{APIKey: []byte("byok"), BaseURL: "https://cortex.example/api/v2/cortex/v1"}
	models, err := proxy.DispatchEngine(svc).ListUpstreamModels(context.Background(), providers.ProviderOpenAIGateway, creds)
	require.NoError(t, err)
	assert.Equal(t, []string{"cortex-a", "cortex-b"}, models)
	require.NotNil(t, lister.seenCreds, "the BYOK credentials must reach the adapter via context")
	assert.Equal(t, "byok", string(lister.seenCreds.APIKey))
}

func TestListUpstreamModels_UnsupportedProvider(t *testing.T) {
	svc := upstreamModelsService(map[string]providers.Client{providers.ProviderGoogle: nonListerClient{}})

	_, err := proxy.DispatchEngine(svc).ListUpstreamModels(context.Background(), providers.ProviderGoogle, nil)
	assert.ErrorIs(t, err, dispatch.ErrModelListingUnsupported)
}

func TestListUpstreamModels_UnknownProvider(t *testing.T) {
	svc := upstreamModelsService(nil)

	_, err := proxy.DispatchEngine(svc).ListUpstreamModels(context.Background(), providers.ProviderOpenAIGateway, nil)
	assert.ErrorIs(t, err, proxy.ErrProviderNotConfigured)
}

type entryListerClient struct {
	entries   []providers.ModelListEntry
	seenCreds *requestcontext.Credentials
}

func (c *entryListerClient) Proxy(context.Context, router.Decision, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *entryListerClient) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
func (c *entryListerClient) ListModels(context.Context) ([]string, error) {
	return nil, errors.New("the entry lister must be preferred")
}
func (c *entryListerClient) ListModelEntries(ctx context.Context) ([]providers.ModelListEntry, error) {
	c.seenCreds = credentials.CredentialsFromContext(ctx)
	return c.entries, nil
}

func TestListUpstreamModelEntries_PrefersTheEntryLister(t *testing.T) {
	lister := &entryListerClient{entries: []providers.ModelListEntry{
		{ID: "vendor/priced", InputUSDPer1M: 0.3, OutputUSDPer1M: 1.2, Priced: true},
		{ID: "vendor/unpriced"},
	}}
	svc := upstreamModelsService(map[string]providers.Client{providers.ProviderOpenAIGateway: lister})

	creds := &requestcontext.Credentials{APIKey: []byte("byok"), BaseURL: "https://cortex.example/api/v2/cortex/v1"}
	entries, err := proxy.DispatchEngine(svc).ListUpstreamModelEntries(context.Background(), providers.ProviderOpenAIGateway, creds)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "vendor/priced", entries[0].ID)
	assert.True(t, entries[0].Priced)
	require.NotNil(t, lister.seenCreds, "the BYOK credentials must reach the adapter via context")

	ids, err := proxy.DispatchEngine(svc).ListUpstreamModels(context.Background(), providers.ProviderOpenAIGateway, creds)
	require.NoError(t, err)
	assert.Equal(t, []string{"vendor/priced", "vendor/unpriced"}, ids)
}

func TestListUpstreamModelEntries_FallsBackToTheIDLister(t *testing.T) {
	svc := upstreamModelsService(map[string]providers.Client{providers.ProviderOpenAIGateway: &listerClient{models: []string{"cortex-a", "cortex-b"}}})

	entries, err := proxy.DispatchEngine(svc).ListUpstreamModelEntries(context.Background(), providers.ProviderOpenAIGateway, nil)

	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "cortex-a", entries[0].ID)
	assert.False(t, entries[0].Priced)
}

func TestListUpstreamModelEntries_UnsupportedProvider(t *testing.T) {
	svc := upstreamModelsService(map[string]providers.Client{providers.ProviderGoogle: nonListerClient{}})

	_, err := proxy.DispatchEngine(svc).ListUpstreamModelEntries(context.Background(), providers.ProviderGoogle, nil)
	assert.ErrorIs(t, err, dispatch.ErrModelListingUnsupported)
}

func TestListUpstreamModelEntries_CustomProviderNeedsItsOwnBYOKCredential(t *testing.T) {
	svc := upstreamModelsService(nil)

	_, err := proxy.DispatchEngine(svc).ListUpstreamModelEntries(context.Background(), "custom_oai_0123456789abcdef0123", nil)
	assert.ErrorIs(t, err, dispatch.ErrProviderNotConfigured)
}
