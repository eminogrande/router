package catalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// syntheticProvider is spelled out so this regression compiles and fails
// before the provider constant exists.
const syntheticProvider = "synthetic"

// syntheticFixedUpstreamIDs are the fixed `hf:` upstream IDs the provider
// lists. The `syn:` aliases resolve to a recommended model per category and
// change over time, and the `infinite:` aliases require streaming, so neither
// may ever be bound.
var syntheticFixedUpstreamIDs = map[string]struct{}{
	"hf:zai-org/GLM-5.3":                      {},
	"hf:deepseek-ai/DeepSeek-V4.1-Flash-1214": {},
	"hf:moonshotai/Kimi-K3.1-Pro":             {},
	"hf:zai-org/GLM-4.7-Flash":                {},
	"hf:Qwen/Qwen3.8-27B":                     {},
	"hf:thinkingmachines/Inkling-2-Mini":      {},
	"hf:Amazon-FMR/Ergo":                      {},
	"hf:openai/gpt-oss-120b":                  {},
	"hf:zai-org/GLM-5.3-Flash":                {},
}

var syntheticCatalogIDs = []string{
	"synthetic/glm-5.3",
	"synthetic/deepseek-v4.1-flash-1214",
	"synthetic/kimi-k3.1-pro",
	"synthetic/glm-4.7-flash",
	"synthetic/qwen3.8-27b",
	"synthetic/inkling-2-mini",
	"synthetic/ergo",
	"synthetic/glm-5.3-flash",
	"synthetic/gpt-oss-120b",
}

func TestSyntheticCatalogBindingsUseFixedUpstreamIDs(t *testing.T) {
	for _, id := range syntheticCatalogIDs {
		binding, ok := BindingFor(id, syntheticProvider)
		require.Truef(t, ok, "catalog ID %q has no synthetic provider binding", id)
		assert.Containsf(t, syntheticFixedUpstreamIDs, binding.UpstreamID,
			"catalog ID %q binds upstream %q, which is not a fixed hf: ID", id, binding.UpstreamID)
	}

	bound := 0
	for _, model := range Models {
		for _, binding := range model.Providers {
			if binding.Provider != syntheticProvider {
				continue
			}
			bound++
			assert.Containsf(t, syntheticFixedUpstreamIDs, binding.UpstreamID,
				"%s binds synthetic upstream %q, which is not a fixed hf: ID", model.ID, binding.UpstreamID)
		}
	}
	require.NotZero(t, bound, "no catalog model binds the synthetic provider")
}
