package catalog

import (
	"testing"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/require"
)

// The four MiniMax-served models that had no catalog row must each resolve a
// native MiniMax binding under the exact upstream name api.minimax.io serves.
func TestMiniMaxNewModelsResolveNativeUpstreamIDs(t *testing.T) {
	for catalogID, upstreamID := range map[string]string{
		"minimax/minimax-m2.5":           "MiniMax-M2.5",
		"minimax/minimax-m2.5-highspeed": "MiniMax-M2.5-highspeed",
		"minimax/minimax-m2.7-highspeed": "MiniMax-M2.7-highspeed",
		"deepseek/deepseek-flash":        "DeepSeek-Flash",
	} {
		t.Run(catalogID, func(t *testing.T) {
			binding, ok := ResolveBinding(catalogID, map[string]struct{}{providers.ProviderMiniMax: {}})
			require.True(t, ok, "%s must resolve a MiniMax binding", catalogID)
			require.Equal(t, providers.ProviderMiniMax, binding.Provider)
			require.Equal(t, upstreamID, binding.UpstreamID)
		})
	}
}
