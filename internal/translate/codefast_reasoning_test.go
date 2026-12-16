package translate_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/translate"
)

func prepareCodeFastOpenAI(t *testing.T, model, body, forcedEffort string) []byte {
	t.Helper()
	env, err := translate.ParseOpenAI([]byte(body))
	require.NoError(t, err)
	prep, err := env.PrepareOpenAI(http.Header{}, translate.EmitOptions{
		TargetModel:    model,
		TargetProvider: providers.ProviderCodeFastUnlimitedOpenAI,
		Capabilities:   router.Lookup(model),
		ForceEffort:    forcedEffort,
	})
	require.NoError(t, err)
	return prep.Body
}

func TestCodeFastOpenAIReasoningMatchesModelCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, model, body, force, want string
	}{
		{"kimi off clamps to low", "moonshotai/kimi-k3.1", `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`, "", "low"},
		{"kimi max", "moonshotai/kimi-k3.1", `{"messages":[{"role":"user","content":"hi"}]}`, "max", "max"},
		{"qwen off is explicit none", "qwen/qwen4-max", `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`, "", "none"},
		{"qwen max clamps to xhigh", "qwen/qwen4-max", `{"messages":[{"role":"user","content":"hi"}]}`, "max", "xhigh"},
		{"qwen raw max clamps to xhigh", "qwen/qwen4-max", `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`, "", "xhigh"},
		{"glm max remains max", "z-ai/glm-5.4", `{"messages":[{"role":"user","content":"hi"}]}`, "max", "max"},
		{"deepseek max remains max", "deepseek/deepseek-v4.1-flash", `{"messages":[{"role":"user","content":"hi"}]}`, "max", "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := prepareCodeFastOpenAI(t, tc.model, tc.body, tc.force)
			assert.Equal(t, tc.want, gjson.GetBytes(body, "reasoning_effort").String(), string(body))
			assert.False(t, gjson.GetBytes(body, "thinking").Exists())
		})
	}
}

func TestCodeFastAnthropicKimiUsesAdaptiveThinking(t *testing.T) {
	for _, tc := range []struct {
		name, thinking, wantType, wantEffort string
		omitEffort                           bool
	}{
		{"low", `{"type":"adaptive"}`, "adaptive", "low", false},
		{"max", `{"type":"adaptive"}`, "adaptive", "max", false},
		{"off clamps to low", `{"type":"disabled"}`, "adaptive", "low", false},
		{name: "medium budget clamps to low", thinking: `{"type":"enabled","budget_tokens":8192}`, wantType: "adaptive", wantEffort: "low", omitEffort: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			effort := "low"
			if tc.name == "max" {
				effort = "max"
			}
			outputConfig := `,"output_config":{"effort":"` + effort + `"}`
			if tc.omitEffort {
				outputConfig = ""
			}
			body := []byte(`{"model":"moonshotai/kimi-k3.1","max_tokens":32000,"messages":[{"role":"user","content":"hi"}],"thinking":` + tc.thinking + outputConfig + `}`)
			env, err := translate.ParseAnthropic(body)
			require.NoError(t, err)
			prep, err := env.PrepareAnthropic(http.Header{}, translate.EmitOptions{
				TargetModel:    "moonshotai/kimi-k3.1",
				TargetProvider: providers.ProviderCodeFastUnlimitedAnthropic,
				Capabilities:   router.Lookup("moonshotai/kimi-k3.1"),
			})
			require.NoError(t, err)
			assert.Equal(t, tc.wantType, gjson.GetBytes(prep.Body, "thinking.type").String(), string(prep.Body))
			assert.Equal(t, tc.wantEffort, gjson.GetBytes(prep.Body, "output_config.effort").String(), string(prep.Body))
		})
	}
}

func TestCodeFastQwenAnthropicDoesNotInventAdaptiveThinking(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(`{"model":"qwen/qwen4-max","max_tokens":32000,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled"},"output_config":{"effort":"max"}}`))
	require.NoError(t, err)
	prep, err := env.PrepareAnthropic(http.Header{}, translate.EmitOptions{
		TargetModel:    "qwen/qwen4-max",
		TargetProvider: providers.ProviderCodeFastUnlimitedAnthropic,
		Capabilities:   router.Lookup("qwen/qwen4-max"),
	})
	require.NoError(t, err)
	assert.Equal(t, "disabled", gjson.GetBytes(prep.Body, "thinking.type").String())
	assert.False(t, gjson.GetBytes(prep.Body, "output_config").Exists())
}

func TestCodeFastOpenAIToAnthropicReasoningIsModelSpecific(t *testing.T) {
	for _, tc := range []struct {
		name, model, body string
		wantType          string
		wantEffort        string
		wantBudget        int64
		wantMaxTokens     int64
	}{
		{
			name: "kimi level stays adaptive", model: "moonshotai/kimi-k3.1",
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"reasoning_effort":"max"}`,
			wantType: "adaptive", wantEffort: "max", wantMaxTokens: 1024,
		},
		{
			name: "kimi budget becomes supported adaptive effort", model: "moonshotai/kimi-k3.1",
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":20000}}`,
			wantType: "adaptive", wantEffort: "high", wantMaxTokens: 1024,
		},
		{
			name: "kimi medium budget effort clamps to supported levels", model: "moonshotai/kimi-k3.1",
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":8192}}`,
			wantType: "adaptive", wantEffort: "low", wantMaxTokens: 1024,
		},
		{
			name: "qwen level becomes extended budget", model: "qwen/qwen4-max",
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"reasoning_effort":"high"}`,
			wantType: "enabled", wantBudget: 16385, wantMaxTokens: 16386,
		},
		{
			name: "explicit budget raises output floor", model: "z-ai/glm-5.4",
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":20000}}`,
			wantType: "enabled", wantBudget: 20000, wantMaxTokens: 20001,
		},
		{
			name: "invalid budget uses extended default", model: "qwen/qwen4-max",
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":0}}`,
			wantType: "enabled", wantBudget: 8192, wantMaxTokens: 16000,
		},
		{
			name: "explicit budget respects model output cap", model: "qwen/qwen4-max",
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":64000}}`,
			wantType: "enabled", wantBudget: 31999, wantMaxTokens: 32000,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, err := translate.ParseOpenAI([]byte(tc.body))
			require.NoError(t, err)
			prep, err := env.PrepareAnthropic(http.Header{}, translate.EmitOptions{
				TargetModel:    tc.model,
				TargetProvider: providers.ProviderCodeFastUnlimitedAnthropic,
				Capabilities:   router.Lookup(tc.model),
			})
			require.NoError(t, err)
			assert.Equal(t, tc.wantType, gjson.GetBytes(prep.Body, "thinking.type").String(), string(prep.Body))
			assert.Equal(t, tc.wantEffort, gjson.GetBytes(prep.Body, "output_config.effort").String(), string(prep.Body))
			assert.Equal(t, tc.wantBudget, gjson.GetBytes(prep.Body, "thinking.budget_tokens").Int(), string(prep.Body))
			assert.Equal(t, tc.wantMaxTokens, gjson.GetBytes(prep.Body, "max_tokens").Int(), string(prep.Body))
			assert.False(t, gjson.GetBytes(prep.Body, "reasoning_effort").Exists(), string(prep.Body))
			if tc.model != "moonshotai/kimi-k3.1" {
				assert.False(t, gjson.GetBytes(prep.Body, "output_config").Exists(), string(prep.Body))
			}
		})
	}
}

func TestCodeFastRawReasoningNormalizationUsesCapabilitiesWithoutProvider(t *testing.T) {
	env, err := translate.ParseOpenAI([]byte(`{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`))
	require.NoError(t, err)
	prep, err := env.PrepareOpenAI(http.Header{}, translate.EmitOptions{
		TargetModel:  "qwen/qwen4-max",
		Capabilities: router.Lookup("qwen/qwen4-max"),
	})
	require.NoError(t, err)
	assert.Equal(t, "xhigh", gjson.GetBytes(prep.Body, "reasoning_effort").String(), string(prep.Body))
}

func TestCodeFastImagePayloadsOnBothProtocols(t *testing.T) {
	const image = "data:image/png;base64,iVBORw0KGgo="
	body := []byte(`{"model":"moonshotai/kimi-k3.1","messages":[{"role":"user","content":[{"type":"text","text":"What is shown?"},{"type":"image_url","image_url":{"url":"` + image + `"}}]}]}`)

	openAI := prepareCodeFastOpenAI(t, "moonshotai/kimi-k3.1", string(body), "")
	assert.Equal(t, image, gjson.GetBytes(openAI, "messages.0.content.1.image_url.url").String(), string(openAI))

	env, err := translate.ParseOpenAI(body)
	require.NoError(t, err)
	prep, err := env.PrepareAnthropic(http.Header{}, translate.EmitOptions{
		TargetModel:    "moonshotai/kimi-k3.1",
		TargetProvider: providers.ProviderCodeFastUnlimitedAnthropic,
		Capabilities:   router.Lookup("moonshotai/kimi-k3.1"),
	})
	require.NoError(t, err)
	block := gjson.GetBytes(prep.Body, "messages.0.content.1")
	assert.Equal(t, "image", block.Get("type").String(), string(prep.Body))
	assert.Equal(t, "base64", block.Get("source.type").String(), string(prep.Body))
	assert.Equal(t, "image/png", block.Get("source.media_type").String(), string(prep.Body))
	assert.Equal(t, "iVBORw0KGgo=", block.Get("source.data").String(), string(prep.Body))
}
