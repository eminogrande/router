package dispatch_test

import (
	"github.com/stretchr/testify/require"
	"testing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
)

func TestOnlyConnectionIDsResolveCustomTransports(t *testing.T) {
	for protocol, adapter := range map[string]string{"openai": providers.CustomOpenAIAdapter, "anthropic": providers.CustomAnthropicAdapter} {
		transport := &struct{ providers.Client }{}
		c := dispatch.NewClients(map[string]providers.Client{adapter: transport})
		id, err := providers.NewCustomID(protocol)
		require.NoError(t, err)
		require.True(t, c.Has(id))
		got, err := c.Client(id)
		require.NoError(t, err)
		require.Same(t, transport, got)
		require.False(t, c.Has(adapter))
		require.False(t, c.Has(id+"x"))
		require.Empty(t, c.Names())
		require.Empty(t, c.NameSet())
		require.Zero(t, c.Len())
		_, err = c.Client(adapter)
		require.ErrorIs(t, err, dispatch.ErrProviderNotConfigured)
	}
}
