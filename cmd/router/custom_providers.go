package main

import (
	"maps"
	"net/http"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/custom"
	providerHTTP "weave-os/router/internal/providers/httputil"
	"weave-os/router/internal/providers/openaicompat"
)

func inferenceProviders(registered map[string]providers.Client) *dispatch.Clients {
	all := maps.Clone(registered)
	registerCustomProviders(all, providerHTTP.NewDefaultModelDiscoveryClient())
	return dispatch.NewClients(all)
}

func registerCustomProviders(clients map[string]providers.Client, client *http.Client) {
	clients[providers.CustomOpenAIAdapter] = custom.New("openai", openaicompat.NewCustomClient(client))
	clients[providers.CustomAnthropicAdapter] = custom.New("anthropic", anthropic.NewCustomClient(client))
}
