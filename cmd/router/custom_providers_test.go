package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	providerHTTP "weave-os/router/internal/providers/httputil"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

type endpointTransport func(*http.Request) (*http.Response, error)

func (f endpointTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func endpointCredentials(t *testing.T, protocol, name string) *requestcontext.Credentials {
	t.Helper()
	id, err := providers.NewCustomID(protocol)
	require.NoError(t, err)
	return &requestcontext.Credentials{
		Provider: id, ExternalKeyID: name, Source: requestcontext.SourceBYOK,
		APIKey: []byte(name), BaseURL: "https://" + name + ".example/prefix/v1/",
		ModelAliases:           map[string]string{"local": "remote/" + name},
		ForwardedClientHeaders: []string{"X-Custom"}, BaggageHeader: "X-Baggage",
	}
}

func endpointLister(t *testing.T, c providers.Client) providers.ModelLister {
	t.Helper()
	lister, ok := c.(providers.ModelLister)
	require.True(t, ok)
	return lister
}

func callEndpoint(ctx context.Context, c providers.Client, id string) error {
	inbound := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	for _, key := range []string{"Authorization", "X-Api-Key", "User-Agent", "X-Custom", "X-Baggage", "Cookie"} {
		inbound.Header.Set(key, "inbound")
	}
	prep := providers.PreparedRequest{Body: []byte(`{"model":"local"}`), Headers: inbound.Header.Clone()}
	return c.Proxy(ctx, router.Decision{Provider: id, Model: "local"}, prep, httptest.NewRecorder(), inbound)
}

func TestCustomEndpointsKeepInferenceAndDiscoveryScoped(t *testing.T) {
	for _, tc := range []struct{ protocol, adapter, path string }{
		{"openai", providers.CustomOpenAIAdapter, "chat/completions"},
		{"anthropic", providers.CustomAnthropicAdapter, "messages"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			var name string
			var paths []string
			transport := endpointTransport(func(r *http.Request) (*http.Response, error) {
				paths = append(paths, r.URL.Path)
				require.Equal(t, name+".example", r.URL.Host)
				for _, key := range []string{"X-Baggage", "X-Custom", "User-Agent", "Cookie"} {
					require.Empty(t, r.Header.Get(key))
				}
				if tc.protocol == "anthropic" {
					require.Equal(t, name, r.Header.Get("X-Api-Key"))
					require.Empty(t, r.Header.Get("Authorization"))
					require.NotEmpty(t, r.Header.Get("Anthropic-Version"))
				} else {
					require.Equal(t, "Bearer "+name, r.Header.Get("Authorization"))
					require.Empty(t, r.Header.Get("X-Api-Key"))
				}
				if r.Method == http.MethodPost {
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.Equal(t, "remote/"+name, gjson.GetBytes(body, "model").String())
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"listed"}]}`))}, nil
			})
			clients := make(map[string]providers.Client)
			registerCustomProviders(clients, providerHTTP.NewClient(transport))
			c := clients[tc.adapter]
			require.NotNil(t, c)
			for _, name = range []string{"first", "second"} {
				paths = nil
				creds := endpointCredentials(t, tc.protocol, name)
				ctx := requestcontext.WithCredentials(t.Context(), creds)
				require.NoError(t, callEndpoint(ctx, c, creds.Provider))
				creds.ExternalKeyID, creds.ModelAliases = "", nil
				models, err := endpointLister(t, c).ListModels(ctx)
				require.NoError(t, err)
				require.Equal(t, []string{"listed"}, models)
				require.Equal(t, []string{"/prefix/v1/" + tc.path, "/prefix/v1/models"}, paths)
			}
		})
	}
}

func TestCustomEndpointsRejectMissingOrMismatchedCredentialsBeforeSending(t *testing.T) {
	clients := make(map[string]providers.Client)
	registerCustomProviders(clients, providerHTTP.NewClient(endpointTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected upstream call")
		return nil, nil
	})))
	c := clients[providers.CustomOpenAIAdapter]
	creds := endpointCredentials(t, "openai", "first")
	id := creds.Provider
	ctx := requestcontext.WithCredentials(t.Context(), creds)
	require.Error(t, callEndpoint(t.Context(), c, id))
	require.Error(t, callEndpoint(ctx, c, endpointCredentials(t, "openai", "second").Provider))
	require.Error(t, callEndpoint(ctx, clients[providers.CustomAnthropicAdapter], id))
	require.Error(t, c.Passthrough(ctx, providers.PreparedRequest{}, httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)))
	for _, edit := range []func(*requestcontext.Credentials){
		func(v *requestcontext.Credentials) { v.APIKey = nil },
		func(v *requestcontext.Credentials) { v.BaseURL = "http://example.test" },
		func(v *requestcontext.Credentials) { v.OAuth = true },
		func(v *requestcontext.Credentials) { v.CredentialError = errors.New("inactive") },
		func(v *requestcontext.Credentials) { v.Source = requestcontext.SourceClient },
		func(v *requestcontext.Credentials) { v.Provider = providers.CustomOpenAIAdapter },
	} {
		invalid := *creds
		edit(&invalid)
		invalidCtx := requestcontext.WithCredentials(t.Context(), &invalid)
		require.Error(t, callEndpoint(invalidCtx, c, id))
		_, err := endpointLister(t, c).ListModels(invalidCtx)
		require.Error(t, err)
	}
	creds.ModelAliases = nil
	require.Error(t, callEndpoint(ctx, c, id))
	creds.ModelAliases = map[string]string{"local": "target"}
	creds.ExternalKeyID = ""
	require.Error(t, callEndpoint(ctx, c, id))
}

func TestCustomEndpointsStayOnConfiguredPath(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusTemporaryRedirect} {
		var paths []string
		clients := make(map[string]providers.Client)
		registerCustomProviders(clients, providerHTTP.NewClient(endpointTransport(func(r *http.Request) (*http.Response, error) {
			paths = append(paths, r.URL.Path)
			return &http.Response{
				StatusCode: status, Body: http.NoBody,
				Header: http.Header{"Location": {"https://other.example/redirected"}},
			}, nil
		})))
		messages := endpointCredentials(t, "anthropic", "messages")
		_, err := endpointLister(t, clients[providers.CustomAnthropicAdapter]).ListModels(requestcontext.WithCredentials(t.Context(), messages))
		require.Error(t, err)
		chat := endpointCredentials(t, "openai", "chat")
		client := clients[providers.CustomOpenAIAdapter]
		ctx := requestcontext.WithCredentials(t.Context(), chat)
		_, err = endpointLister(t, client).ListModels(ctx)
		require.Error(t, err)
		chat.BaseURL = "https://chat.example/api"
		require.Error(t, callEndpoint(ctx, client, chat.Provider))
		require.Equal(t, []string{"/prefix/v1/models", "/prefix/v1/models", "/api/chat/completions"}, paths)
	}
}

func TestCustomEndpointsUseOnlyPublicDestinations(t *testing.T) {
	registered := make(map[string]providers.Client)
	clients := inferenceProviders(registered)
	require.Empty(t, registered)
	require.Empty(t, clients.NameSet())
	for _, protocol := range []string{"openai", "anthropic"} {
		creds := endpointCredentials(t, protocol, "first")
		creds.BaseURL = "https://127.0.0.1/v1"
		ctx := requestcontext.WithCredentials(t.Context(), creds)
		c, err := clients.Client(creds.Provider)
		require.NoError(t, err)
		require.ErrorIs(t, callEndpoint(ctx, c, creds.Provider), providers.ErrModelDiscoveryDestination)
		_, err = endpointLister(t, c).ListModels(ctx)
		require.ErrorIs(t, err, providers.ErrModelDiscoveryDestination)
	}
}
