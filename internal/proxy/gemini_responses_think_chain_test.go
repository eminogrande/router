package proxy_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

const geminiResponsesTaggedThink = "<think>plan</think><think>literal</think>answer"

func TestGeminiToResponsesChainSplitsLeadingThinkOnce(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "buffered"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			sc := goldenScenario{
				name:      "gemini_to_responses_tagged_think_" + name,
				ingress:   ingressResponses,
				decisions: []router.Decision{goldenGeminiDecision},
				upstreams: map[string][]goldenStep{providers.ProviderGoogle: {geminiOK(stream, geminiResponsesTaggedThink)}},
			}
			h := newGoldenHarness(t, sc)
			trace := h.serve(t, ingressResponses, goldenRequest{body: goldenResponsesBody(stream)})
			require.Nil(t, trace.DispatchError)

			var reasoning, text string
			body := string(h.lastResponseBody)
			if stream {
				for _, line := range strings.Split(body, "\n") {
					payload, ok := strings.CutPrefix(line, "data: ")
					if !ok || !gjson.Valid(payload) {
						continue
					}
					switch gjson.Get(payload, "type").String() {
					case "response.reasoning_summary_text.delta":
						reasoning += gjson.Get(payload, "delta").String()
					case "response.output_text.delta":
						text += gjson.Get(payload, "delta").String()
					}
				}
			} else {
				root := gjson.Parse(body)
				reasoning = root.Get(`output.#(type=="reasoning").summary.0.text`).String()
				text = root.Get(`output.#(type=="message").content.0.text`).String()
			}
			assert.Equal(t, "plan", reasoning)
			assert.Equal(t, "<think>literal</think>answer", text)
		})
	}
}
