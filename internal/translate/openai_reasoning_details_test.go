package translate_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"
)

func TestPrepareOpenAIVerbatimStripsOnlyAssistantReasoningDetails(t *testing.T) {
	for _, reasoningDetails := range []string{`{"type":"reasoning.text","text":"private"}`, `null`} {
		t.Run(reasoningDetails, func(t *testing.T) {
			body := `{"model":"gpt-4.1","messages":[{"role":"user","content":"keep","reasoning_details":{"type":"reasoning.text","text":"keep"}},{"role":"assistant","content":"answer","reasoning_details":` + reasoningDetails + `}]}`
			env, err := translate.ParseOpenAI([]byte(body))
			require.NoError(t, err)

			prepared, ok := env.PrepareOpenAIVerbatim(translate.EmitOptions{TargetModel: "gpt-4.1"})
			require.True(t, ok)
			assert.False(t, gjson.GetBytes(prepared.Body, "messages.1.reasoning_details").Exists())
			assert.Equal(t, `{"type":"reasoning.text","text":"keep"}`, gjson.GetBytes(prepared.Body, "messages.0.reasoning_details").Raw)
		})
	}
}

func TestPrepareOpenAIStripsAssistantReasoningDetails(t *testing.T) {
	tests := []struct {
		name             string
		reasoningDetails string
		provider         string
	}{
		{name: "array", reasoningDetails: `[{"type":"reasoning.text","text":"private","signature":"sig"}]`, provider: providers.ProviderOpenAI},
		{name: "object", reasoningDetails: `{"type":"reasoning.text","text":"private"}`, provider: providers.ProviderOpenRouter},
		{name: "string", reasoningDetails: `"private"`, provider: providers.ProviderXAI},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assistant := `{"role":"assistant","content":[{"type":"text","text":"answer"}],"reasoning_details":` + tt.reasoningDetails + `,"name":"helper","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"city\":\"Paris\"}"}}],"function_call":{"name":"legacy_lookup","arguments":"{}"},"refusal":null}`
			env, err := translate.ParseOpenAI([]byte(`{"model":"gpt-4.1","messages":[{"role":"user","content":"hi"},` + assistant + `]}`))
			require.NoError(t, err)

			prepared, err := env.PrepareOpenAI(nil, translate.EmitOptions{TargetModel: "gpt-4.1", TargetProvider: tt.provider})
			require.NoError(t, err)

			want := `{"role":"assistant","content":[{"type":"text","text":"answer"}],"name":"helper","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"city\":\"Paris\"}"}}],"function_call":{"name":"legacy_lookup","arguments":"{}"},"refusal":null}`
			assert.Equal(t, want, gjson.GetBytes(prepared.Body, "messages.1").Raw)
			assert.False(t, gjson.GetBytes(prepared.Body, "messages.1.reasoning_details").Exists())
		})
	}
}
