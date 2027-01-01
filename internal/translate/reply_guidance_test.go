package translate_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/translate"
)

func replyGuidanceFragments() []string {
	return []string{
		translate.ReplyGuidanceActionFirst,
		translate.ReplyGuidanceTerse,
		translate.ReplyGuidanceMinimalChanges,
	}
}

func TestReplyGuidance_FragmentsCarryPreservationGuardrails(t *testing.T) {
	// Each flag is independent, so every fragment must carry the whole
	// preservation guardrail on its own: any subset can be the only guidance a
	// request receives.
	concepts := map[string][]string{
		"requested language":         {"requested language"},
		"complete answers":           {"complete answer"},
		"explicit task requirements": {"explicit task requirement"},
		"tool calls":                 {"tool call"},
		"safety":                     {"safety"},
	}
	fragments := map[string]string{
		"action_first":    translate.ReplyGuidanceActionFirst,
		"terse":           translate.ReplyGuidanceTerse,
		"minimal_changes": translate.ReplyGuidanceMinimalChanges,
		"combined":        strings.Join(replyGuidanceFragments(), "\n\n"),
	}
	for name, fragment := range fragments {
		lowered := strings.ToLower(fragment)
		for concept, markers := range concepts {
			found := false
			for _, marker := range markers {
				if strings.Contains(lowered, marker) {
					found = true
					break
				}
			}
			assert.True(t, found, "%s fragment must explicitly preserve %s", name, concept)
		}
	}
	// The guardrail is one sentence, not a second prompt.
	for name, fragment := range replyGuidanceFragmentNames() {
		assert.LessOrEqual(t, len(strings.Fields(fragment)), 80, "%s fragment stays short", name)
	}
}

func replyGuidanceFragmentNames() map[string]string {
	return map[string]string{
		"action_first":    translate.ReplyGuidanceActionFirst,
		"terse":           translate.ReplyGuidanceTerse,
		"minimal_changes": translate.ReplyGuidanceMinimalChanges,
	}
}

func TestAppendReplyGuidance_OffLeavesEveryFormatByteIdentical(t *testing.T) {
	bodies := map[translate.Format]string{
		translate.FormatAnthropic:       `{"model":"claude-opus-5","system":"You are Claude Code.","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"Read","description":"r","input_schema":{"type":"object"}}],"max_tokens":256}`,
		translate.FormatOpenAI:          `{"model":"gpt-5.6-luna","messages":[{"role":"system","content":"You are Codex."},{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`,
		translate.FormatOpenAIResponses: `{"model":"gpt-5.6-luna","instructions":"You are Codex.","input":[{"type":"message","role":"user","content":"hi"}]}`,
		translate.FormatGemini:          `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"You are Gemini."}]}}`,
	}
	for format, body := range bodies {
		for _, fragments := range [][]string{nil, {}} {
			out, err := translate.AppendReplyGuidance([]byte(body), format, fragments)
			require.NoError(t, err)
			assert.Equal(t, body, string(out), "format %d fragments %v", format, fragments)
		}
	}
}

func TestAppendReplyGuidance_AnthropicAppendsIntoLastTextBlock(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(claudeCodeCachedSystemBody))
	require.NoError(t, err)
	opts := translate.EmitOptions{TargetModel: "claude-opus-5", TargetProvider: "anthropic", ReplyGuidance: replyGuidanceFragments()}
	prep, err := env.PrepareAnthropic(nil, opts)
	require.NoError(t, err)

	system := gjson.GetBytes(prep.Body, "system").Array()
	require.Len(t, system, 2, "guidance merges into the existing system text instead of adding a block")
	text := system[1].Get("text").String()
	assert.Contains(t, text, "You are a Claude agent")
	for _, fragment := range replyGuidanceFragments() {
		assert.Contains(t, text, fragment)
	}
	assert.Equal(t, "ephemeral", system[1].Get("cache_control.type").String(), "the client cache breakpoint still covers the guidance")
	assert.Len(t, gjson.GetBytes(prep.Body, "tools").Array(), 1)
	assert.Equal(t, "Read", gjson.GetBytes(prep.Body, "tools.0.name").String(), "tool list unchanged")
	assert.Equal(t, "256", gjson.GetBytes(prep.Body, "max_tokens").Raw)
}

func TestAppendReplyGuidance_AnthropicCreatesSystemWhenAbsent(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5","messages":[{"role":"user","content":"hi"}],"max_tokens":64}`)
	out, err := translate.AppendReplyGuidance(body, translate.FormatAnthropic, []string{translate.ReplyGuidanceActionFirst})
	require.NoError(t, err)
	assert.Equal(t, translate.ReplyGuidanceActionFirst, gjson.GetBytes(out, "system").String())
	assert.Equal(t, "hi", gjson.GetBytes(out, "messages.0.content").String())
	assert.Equal(t, "64", gjson.GetBytes(out, "max_tokens").Raw)
}

func TestAppendReplyGuidance_AnthropicStringSystemIsExtended(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5","system":"You are Claude Code.","messages":[{"role":"user","content":"hi"}]}`)
	out, err := translate.AppendReplyGuidance(body, translate.FormatAnthropic, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, "You are Claude Code.\n\n"+translate.ReplyGuidanceTerse, gjson.GetBytes(out, "system").String())
}

func TestAppendReplyGuidance_ChatMergesIntoFirstSystemMessage(t *testing.T) {
	body := []byte(`{"model":"gpt-5.6-luna","messages":[{"role":"system","content":"You are Codex."},{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}],"prompt_cache_key":"wv_keep"}`)
	out, err := translate.AppendReplyGuidance(body, translate.FormatOpenAI, []string{translate.ReplyGuidanceActionFirst})
	require.NoError(t, err)
	messages := gjson.GetBytes(out, "messages").Array()
	require.Len(t, messages, 2)
	assert.Equal(t, "You are Codex.\n\n"+translate.ReplyGuidanceActionFirst, messages[0].Get("content").String())
	assert.Equal(t, "user", messages[1].Get("role").String())
	assert.Equal(t, "hi", messages[1].Get("content").String())
	assert.Equal(t, "wv_keep", gjson.GetBytes(out, "prompt_cache_key").String())
	assert.JSONEq(t, string(gjson.GetBytes(body, "tools").Raw), gjson.GetBytes(out, "tools").Raw)
}

func TestAppendReplyGuidance_ChatPrependsWhenNoSystemMessage(t *testing.T) {
	body := []byte(`{"model":"gpt-5.6-luna","messages":[{"role":"user","content":"hi"}]}`)
	out, err := translate.AppendReplyGuidance(body, translate.FormatOpenAI, []string{translate.ReplyGuidanceMinimalChanges})
	require.NoError(t, err)
	messages := gjson.GetBytes(out, "messages").Array()
	require.Len(t, messages, 2)
	assert.Equal(t, "system", messages[0].Get("role").String())
	assert.Equal(t, translate.ReplyGuidanceMinimalChanges, messages[0].Get("content").String())
	assert.Equal(t, "hi", messages[1].Get("content").String())
}

func TestAppendReplyGuidance_ChatHandlesDeveloperRoleAndPartContent(t *testing.T) {
	developer := []byte(`{"model":"gpt-5.6-luna","messages":[{"role":"developer","content":"rules"},{"role":"user","content":"hi"}]}`)
	out, err := translate.AppendReplyGuidance(developer, translate.FormatOpenAI, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, "rules\n\n"+translate.ReplyGuidanceTerse, gjson.GetBytes(out, "messages.0.content").String())
	require.Len(t, gjson.GetBytes(out, "messages").Array(), 2)

	parts := []byte(`{"model":"gpt-5.6-luna","messages":[{"role":"system","content":[{"type":"text","text":"rules"}]},{"role":"user","content":"hi"}]}`)
	out, err = translate.AppendReplyGuidance(parts, translate.FormatOpenAI, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	content := gjson.GetBytes(out, "messages.0.content").Array()
	require.Len(t, content, 2)
	assert.Equal(t, "rules", content[0].Get("text").String())
	assert.Equal(t, translate.ReplyGuidanceTerse, content[1].Get("text").String())
}

func TestAppendReplyGuidance_ResponsesSetsAndExtendsInstructions(t *testing.T) {
	absent := []byte(`{"model":"gpt-5.6-luna","input":[{"type":"message","role":"user","content":"hi"}],"text":{"format":{"type":"json_schema","name":"x"}}}`)
	out, err := translate.AppendReplyGuidance(absent, translate.FormatOpenAIResponses, []string{translate.ReplyGuidanceActionFirst})
	require.NoError(t, err)
	assert.Equal(t, translate.ReplyGuidanceActionFirst, gjson.GetBytes(out, "instructions").String())
	assert.JSONEq(t, string(gjson.GetBytes(absent, "text").Raw), gjson.GetBytes(out, "text").Raw, "explicit output format is untouched")

	present := []byte(`{"model":"gpt-5.6-luna","instructions":"You are Codex.","input":[{"type":"message","role":"user","content":"hi"}]}`)
	out, err = translate.AppendReplyGuidance(present, translate.FormatOpenAIResponses, []string{translate.ReplyGuidanceActionFirst, translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, "You are Codex.\n\n"+translate.ReplyGuidanceActionFirst+"\n\n"+translate.ReplyGuidanceTerse, gjson.GetBytes(out, "instructions").String())
	assert.JSONEq(t, string(gjson.GetBytes(present, "input").Raw), gjson.GetBytes(out, "input").Raw)

	nullInstructions := []byte(`{"model":"gpt-5.6-luna","instructions":null,"input":"hi"}`)
	out, err = translate.AppendReplyGuidance(nullInstructions, translate.FormatOpenAIResponses, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, translate.ReplyGuidanceTerse, gjson.GetBytes(out, "instructions").String())
}

func TestAppendReplyGuidance_GeminiAppendsSystemPart(t *testing.T) {
	existing := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"You are Gemini."}]}}`)
	out, err := translate.AppendReplyGuidance(existing, translate.FormatGemini, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	parts := gjson.GetBytes(out, "systemInstruction.parts").Array()
	require.Len(t, parts, 2)
	assert.Equal(t, "You are Gemini.", parts[0].Get("text").String())
	assert.Equal(t, translate.ReplyGuidanceTerse, parts[1].Get("text").String())
	assert.JSONEq(t, string(gjson.GetBytes(existing, "contents").Raw), gjson.GetBytes(out, "contents").Raw)

	snake := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"system_instruction":{"parts":[{"text":"You are Gemini."}]}}`)
	out, err = translate.AppendReplyGuidance(snake, translate.FormatGemini, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Len(t, gjson.GetBytes(out, "system_instruction.parts").Array(), 2)

	absent := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	out, err = translate.AppendReplyGuidance(absent, translate.FormatGemini, []string{translate.ReplyGuidanceActionFirst})
	require.NoError(t, err)
	assert.Equal(t, translate.ReplyGuidanceActionFirst, gjson.GetBytes(out, "systemInstruction.parts.0.text").String())
}

func TestAppendReplyGuidance_SkipsFragmentAlreadyPresentAndIsIdempotent(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5","system":"You are Claude Code.\n\n` + translate.ReplyGuidanceTerse + `","messages":[{"role":"user","content":"hi"}]}`)
	out, err := translate.AppendReplyGuidance(body, translate.FormatAnthropic, []string{translate.ReplyGuidanceTerse, translate.ReplyGuidanceActionFirst})
	require.NoError(t, err)
	system := gjson.GetBytes(out, "system").String()
	assert.Equal(t, 1, strings.Count(system, translate.ReplyGuidanceTerse), "duplicate guidance is not stacked")
	assert.Equal(t, 1, strings.Count(system, translate.ReplyGuidanceActionFirst))

	once, err := translate.AppendReplyGuidance([]byte(`{"model":"claude-opus-5","system":"base","messages":[]}`), translate.FormatAnthropic, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	twice, err := translate.AppendReplyGuidance(once, translate.FormatAnthropic, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, string(once), string(twice))
}

func TestAppendReplyGuidance_DeveloperRoleContentIsNotDuplicated(t *testing.T) {
	stringContent := []byte(`{"model":"gpt-5.6-luna","messages":[{"role":"developer","content":"rules\n\n` + translate.ReplyGuidanceTerse + `"},{"role":"user","content":"hi"}]}`)
	out, err := translate.AppendReplyGuidance(stringContent, translate.FormatOpenAI, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, string(stringContent), string(out), "guidance already present in a developer message is not appended again")
	assert.Equal(t, 1, strings.Count(string(out), translate.ReplyGuidanceTerse))

	arrayContent := []byte(`{"model":"gpt-5.6-luna","messages":[{"role":"developer","content":[{"type":"text","text":"rules"},{"type":"text","text":"` + translate.ReplyGuidanceActionFirst + `"}]},{"role":"user","content":"hi"}]}`)
	out, err = translate.AppendReplyGuidance(arrayContent, translate.FormatOpenAI, []string{translate.ReplyGuidanceActionFirst})
	require.NoError(t, err)
	assert.Equal(t, string(arrayContent), string(out), "guidance in developer array content is not appended again")
	assert.Equal(t, 1, strings.Count(string(out), translate.ReplyGuidanceActionFirst))
}

func TestAppendReplyGuidance_GeminiSnakeCaseIsIdempotent(t *testing.T) {
	snake := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"system_instruction":{"parts":[{"text":"You are Gemini."}]}}`)
	once, err := translate.AppendReplyGuidance(snake, translate.FormatGemini, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	twice, err := translate.AppendReplyGuidance(once, translate.FormatGemini, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, string(once), string(twice), "snake_case system_instruction keeps its key across passes and never stacks guidance")
	assert.Equal(t, 1, strings.Count(string(twice), translate.ReplyGuidanceTerse))
}

func TestAppendReplyGuidance_ResponsesInputSystemDeveloperContentIsNotDuplicated(t *testing.T) {
	cases := map[string]string{
		"developer input_text content": `{"model":"m","instructions":"You are Codex.","input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"rules\n\n` + translate.ReplyGuidanceTerse + `"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
		"system string content":        `{"model":"m","input":[{"role":"system","content":"` + translate.ReplyGuidanceActionFirst + `"},{"role":"user","content":"hi"}]}`,
		"developer text part content":  `{"model":"m","instructions":"base","input":[{"type":"message","role":"developer","content":[{"type":"text","text":"` + translate.ReplyGuidanceMinimalChanges + `"}]}]}`,
	}
	fragments := map[string][]string{
		"developer input_text content": {translate.ReplyGuidanceTerse},
		"system string content":        {translate.ReplyGuidanceActionFirst},
		"developer text part content":  {translate.ReplyGuidanceMinimalChanges},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			out, err := translate.AppendReplyGuidance([]byte(body), translate.FormatOpenAIResponses, fragments[name])
			require.NoError(t, err)
			assert.Equal(t, body, string(out), "a fragment already carried by a system/developer input message is not appended again")
		})
	}
}

func TestAppendReplyGuidance_ResponsesPartialDedupKeepsOtherFragments(t *testing.T) {
	body := `{"model":"m","instructions":"base","input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"rules\n\n` + translate.ReplyGuidanceTerse + `"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	out, err := translate.AppendReplyGuidance([]byte(body), translate.FormatOpenAIResponses, []string{translate.ReplyGuidanceTerse, translate.ReplyGuidanceActionFirst})
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(out), translate.ReplyGuidanceTerse), "the present fragment is not duplicated")
	assert.Equal(t, 1, strings.Count(string(out), translate.ReplyGuidanceActionFirst), "the missing fragment is still appended")
	assert.Equal(t, "base\n\n"+translate.ReplyGuidanceActionFirst, gjson.GetBytes(out, "instructions").String())
}

func TestAppendReplyGuidance_ResponsesUserAndToolTextDoesNotSuppressGuidance(t *testing.T) {
	body := `{"model":"m","instructions":"base","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"please\n\n` + translate.ReplyGuidanceTerse + `"}]},{"type":"function_call_output","call_id":"c1","output":"` + translate.ReplyGuidanceTerse + `"}]}`
	out, err := translate.AppendReplyGuidance([]byte(body), translate.FormatOpenAIResponses, []string{translate.ReplyGuidanceTerse})
	require.NoError(t, err)
	assert.Equal(t, "base\n\n"+translate.ReplyGuidanceTerse, gjson.GetBytes(out, "instructions").String(),
		"user and tool text is not system text, so guidance is still appended")
}

func TestAppendReplyGuidance_IncompatibleTargetFieldsLeaveBodyUnchanged(t *testing.T) {
	cases := []struct {
		name   string
		format translate.Format
		body   string
	}{
		{"anthropic object system", translate.FormatAnthropic, `{"model":"m","system":{"type":"text","text":"caller"},"messages":[{"role":"user","content":"hi"}]}`},
		{"anthropic numeric system", translate.FormatAnthropic, `{"model":"m","system":7,"messages":[{"role":"user","content":"hi"}]}`},
		{"chat missing messages", translate.FormatOpenAI, `{"model":"m","input":"hi"}`},
		{"chat object messages", translate.FormatOpenAI, `{"model":"m","messages":{"role":"user","content":"hi"}}`},
		{"chat string messages", translate.FormatOpenAI, `{"model":"m","messages":"hi"}`},
		{"chat incompatible first system content", translate.FormatOpenAI, `{"model":"m","messages":[{"role":"system","content":{"text":"caller"}},{"role":"user","content":"hi"}]}`},
		{"responses object instructions", translate.FormatOpenAIResponses, `{"model":"m","instructions":{"text":"caller"},"input":"hi"}`},
		{"responses array instructions", translate.FormatOpenAIResponses, `{"model":"m","instructions":[{"type":"text","text":"caller"}],"input":"hi"}`},
		{"gemini string system", translate.FormatGemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":"caller"}`},
		{"gemini array system", translate.FormatGemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":[{"text":"caller"}]}`},
		{"gemini string parts", translate.FormatGemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":"caller"}}`},
		{"gemini unknown system object", translate.FormatGemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"role":"system"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := translate.AppendReplyGuidance([]byte(tc.body), tc.format, replyGuidanceFragments())
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(out), "incompatible target shape must return the original bytes")
		})
	}
}

func TestAppendReplyGuidance_TransformationErrorKeepsOriginalBody(t *testing.T) {
	body := []byte(`[]`)
	out, _ := translate.AppendReplyGuidance(body, translate.FormatAnthropic, []string{translate.ReplyGuidanceTerse})
	assert.Equal(t, string(body), string(out), "a guidance-only failure leaves the original body intact")
}

func TestWithReplyGuidance_KeepsOriginalBytesOnFailureAndEmptyInput(t *testing.T) {
	body := []byte(`[]`)
	out := translate.WithReplyGuidance(body, translate.FormatAnthropic, []string{translate.ReplyGuidanceTerse})
	assert.Equal(t, string(body), string(out), "a guidance-only failure returns the original bytes")
	assert.Nil(t, translate.WithReplyGuidance(nil, translate.FormatOpenAIResponses, []string{translate.ReplyGuidanceTerse}),
		"a nil source body stays nil, so native Responses requests without a body are untouched")

	plain := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, string(plain), string(translate.WithReplyGuidance(plain, translate.FormatOpenAI, nil)),
		"no fragments leaves the body unchanged")
}

func TestAppendReplyGuidance_PreservesUnrelatedFieldsOnEveryFormat(t *testing.T) {
	for format, body := range map[translate.Format]string{
		translate.FormatAnthropic:       `{"model":"m","stream":false,"max_tokens":64,"temperature":0.2,"tools":[{"name":"Read","description":"r","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"hi"}]}`,
		translate.FormatOpenAI:          `{"model":"m","stream":false,"max_tokens":64,"temperature":0.2,"tools":[{"type":"function","function":{"name":"read"}}],"messages":[{"role":"user","content":"hi"}]}`,
		translate.FormatOpenAIResponses: `{"model":"m","stream":false,"max_output_tokens":64,"temperature":0.2,"tools":[{"type":"function","name":"read"}],"input":"hi"}`,
	} {
		out, err := translate.AppendReplyGuidance([]byte(body), format, replyGuidanceFragments())
		require.NoError(t, err)
		for _, key := range []string{"model", "stream", "temperature", "tools"} {
			assert.Equal(t, gjson.Get(body, key).Raw, gjson.GetBytes(out, key).Raw, "format %d key %s", format, key)
		}
	}
}
