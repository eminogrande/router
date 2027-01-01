package translate

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

// Regression (#615): this model declared no catalog output limit, so every
// request without its own ceiling was clamped to the 8192 default and long
// answers were cut short at exactly that many tokens. The catalog now carries
// the provider's documented completion limit, on every binding of the model.
//
// Evidence for 131072: the OpenRouter public model catalog
// (https://openrouter.ai/api/v1/models) reports
// `amazon/ergo-1.0.top_provider.max_completion_tokens = 131072`
// (verified 2027-01-01). The abliterated sibling in
// `internal/router/catalog/allmodels_models.go` declares the same base model
// at 524288, so 131072 is a conservative floor that both bindings can serve.
func TestAnthropicToOpenAIChat_ErgoOutputUsesDocumentedProviderLimit(t *testing.T) {
	const model = "amazon/ergo-1.0"
	const documentedLimit = 131_072

	for _, provider := range []string{providers.ProviderOpenRouter, providers.ProviderSynthetic} {
		t.Run(provider, func(t *testing.T) {
			body := fmt.Appendf(nil, `{"model":"claude-sonnet-4-5","max_tokens":%d,"messages":[{"role":"user","content":"hi"}]}`, documentedLimit)
			env, err := ParseAnthropic(body)
			require.NoError(t, err)
			opts := EmitOptions{
				TargetModel:    model,
				TargetProvider: provider,
				Capabilities:   router.Lookup(model),
			}
			prep, err := env.PrepareOpenAI(http.Header{}, opts)
			require.NoError(t, err)
			var out map[string]any
			require.NoError(t, json.Unmarshal(prep.Body, &out))
			require.EqualValues(t, documentedLimit, out["max_tokens"])
		})
	}

	// A request above the documented limit is clamped to it, not to 8192.
	assert.EqualValues(t, documentedLimit, modelOutputTokenLimit(model))
	_, clamped := uncappedOutputModels[model]
	assert.False(t, clamped, "%s must not fall back to the %d default", model, defaultMaxOutputTokenCap)
}
