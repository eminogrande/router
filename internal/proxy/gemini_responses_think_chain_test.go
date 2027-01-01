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

const geminiTaggedThink = "<think>plan</think><think>literal</think>answer"

// geminiThinkChainIngress describes one client surface whose Gemini chain must
// split only the leading <think> tag into reasoning and keep later tags literal.
type geminiThinkChainIngress struct {
	name    string
	ingress string
	body    func(stream bool) string
	// buffered pulls the reasoning plan and visible text out of a JSON body;
	// frame pulls them out of one `data:` SSE payload, returning "" when the
	// frame carries neither.
	buffered func(root gjson.Result) (reasoning, text string)
	frame    func(payload gjson.Result) (reasoning, text string)
}

var geminiThinkChainIngresses = []geminiThinkChainIngress{
	{
		name:    "responses",
		ingress: ingressResponses,
		body:    goldenResponsesBody,
		buffered: func(r gjson.Result) (string, string) {
			return r.Get(`output.#(type=="reasoning").summary.0.text`).String(), r.Get(`output.#(type=="message").content.0.text`).String()
		},
		frame: func(p gjson.Result) (string, string) {
			switch p.Get("type").String() {
			case "response.reasoning_summary_text.delta":
				return p.Get("delta").String(), ""
			case "response.output_text.delta":
				return "", p.Get("delta").String()
			}
			return "", ""
		},
	},
	{
		name:    "messages",
		ingress: ingressAnthropic,
		body:    goldenAnthropicBody,
		buffered: func(r gjson.Result) (string, string) {
			return r.Get(`content.#(type=="thinking").thinking`).String(), r.Get(`content.#(type=="text").text`).String()
		},
		frame: func(p gjson.Result) (string, string) {
			if p.Get("type").String() != "content_block_delta" {
				return "", ""
			}
			switch p.Get("delta.type").String() {
			case "thinking_delta":
				return p.Get("delta.thinking").String(), ""
			case "text_delta":
				return "", p.Get("delta.text").String()
			}
			return "", ""
		},
	},
	{
		name:    "chat",
		ingress: ingressOpenAI,
		body:    goldenOpenAIBody,
		buffered: func(r gjson.Result) (string, string) {
			return r.Get("choices.0.message.reasoning_content").String(), r.Get("choices.0.message.content").String()
		},
		frame: func(p gjson.Result) (string, string) {
			return p.Get("choices.0.delta.reasoning_content").String(), p.Get("choices.0.delta.content").String()
		},
	},
}

// TestGeminiChainSplitsLeadingThinkOnce pins the proxy wiring that decides who
// splits Gemini's tagged thinking: the Chat chain lets the Gemini translator
// split, the Responses and Messages chains hand the untouched text to the
// client-format writer, and every surface splits the leading tag exactly once.
func TestGeminiChainSplitsLeadingThinkOnce(t *testing.T) {
	for _, in := range geminiThinkChainIngresses {
		for _, stream := range []bool{false, true} {
			name := in.name + "_" + streamName(stream)
			t.Run(name, func(t *testing.T) {
				sc := goldenScenario{
					name:      "gemini_tagged_think_" + name,
					ingress:   in.ingress,
					decisions: []router.Decision{goldenGeminiDecision},
					upstreams: map[string][]goldenStep{providers.ProviderGoogle: {geminiOK(stream, geminiTaggedThink)}},
				}
				h := newGoldenHarness(t, sc)
				trace := h.serve(t, in.ingress, goldenRequest{body: in.body(stream)})
				require.Nil(t, trace.DispatchError)

				body := string(h.lastResponseBody)
				var reasoning, text string
				if !stream {
					reasoning, text = in.buffered(gjson.Parse(body))
				} else {
					for _, line := range strings.Split(body, "\n") {
						payload, ok := strings.CutPrefix(line, "data: ")
						if !ok || !gjson.Valid(payload) {
							continue
						}
						r, tx := in.frame(gjson.Parse(payload))
						reasoning, text = reasoning+r, text+tx
					}
				}
				assert.Equal(t, "plan", reasoning, body)
				assert.Equal(t, "<think>literal</think>answer", text, body)
			})
		}
	}
}
