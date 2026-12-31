package translate

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const toolChoiceTools = `"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object"}}]`

func envelopeWith(format Format, body string) *RequestEnvelope {
	return &RequestEnvelope{body: []byte(body), format: format}
}

func TestToolCallRequirementAnthropic(t *testing.T) {
	tests := []struct {
		name string
		body string
		want ToolCallRequirement
	}{
		{"any demands a tool", `{` + toolChoiceTools + `,"tool_choice":{"type":"any"}}`, ToolCallRequired},
		{"named tool demands that tool", `{` + toolChoiceTools + `,"tool_choice":{"type":"tool","name":"Bash"}}`, ToolCallNamed},
		{"auto allows text", `{` + toolChoiceTools + `,"tool_choice":{"type":"auto"}}`, ToolCallOptional},
		{"none forbids tools", `{` + toolChoiceTools + `,"tool_choice":{"type":"none"}}`, ToolCallForbidden},
		{"absent says nothing", `{` + toolChoiceTools + `}`, ToolCallUnspecified},
		{"tool without a name is not a demand", `{` + toolChoiceTools + `,"tool_choice":{"type":"tool"}}`, ToolCallUnspecified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, envelopeWith(FormatAnthropic, tt.body).ToolCallRequirement())
		})
	}
}

func TestToolCallRequirementOpenAIChat(t *testing.T) {
	tests := []struct {
		name string
		body string
		want ToolCallRequirement
	}{
		{"required demands a tool", `{` + toolChoiceTools + `,"tool_choice":"required"}`, ToolCallRequired},
		{"function demands that tool", `{` + toolChoiceTools + `,"tool_choice":{"type":"function","function":{"name":"Bash"}}}`, ToolCallNamed},
		{"auto allows text", `{` + toolChoiceTools + `,"tool_choice":"auto"}`, ToolCallOptional},
		{"none forbids tools", `{` + toolChoiceTools + `,"tool_choice":"none"}`, ToolCallForbidden},
		{"absent says nothing", `{` + toolChoiceTools + `}`, ToolCallUnspecified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, envelopeWith(FormatOpenAI, tt.body).ToolCallRequirement())
		})
	}
}

func TestToolCallRequirementOpenAIResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
		want ToolCallRequirement
	}{
		{"required demands a tool", `{` + toolChoiceTools + `,"tool_choice":"required"}`, ToolCallRequired},
		{"function demands that tool", `{` + toolChoiceTools + `,"tool_choice":{"type":"function","name":"Bash"}}`, ToolCallNamed},
		{"auto allows text", `{` + toolChoiceTools + `,"tool_choice":"auto"}`, ToolCallOptional},
		{"none forbids tools", `{` + toolChoiceTools + `,"tool_choice":"none"}`, ToolCallForbidden},
		{"absent says nothing", `{` + toolChoiceTools + `}`, ToolCallUnspecified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, envelopeWith(FormatOpenAIResponses, tt.body).ToolCallRequirement())
		})
	}
}

func TestRequiresToolCallNeedsToolsInTheRequest(t *testing.T) {
	// A demand with tools is a demand.
	assert.True(t, envelopeWith(FormatAnthropic, `{`+toolChoiceTools+`,"tool_choice":{"type":"any"}}`).RequiresToolCall())
	assert.True(t, envelopeWith(FormatAnthropic, `{`+toolChoiceTools+`,"tool_choice":{"type":"tool","name":"Bash"}}`).RequiresToolCall())
	// A demand without tools has nothing to call.
	assert.False(t, envelopeWith(FormatAnthropic, `{"tool_choice":{"type":"any"}}`).RequiresToolCall())
	// Optional, forbidden and absent never demand a tool call.
	assert.False(t, envelopeWith(FormatAnthropic, `{`+toolChoiceTools+`,"tool_choice":{"type":"auto"}}`).RequiresToolCall())
	assert.False(t, envelopeWith(FormatAnthropic, `{`+toolChoiceTools+`,"tool_choice":{"type":"none"}}`).RequiresToolCall())
	assert.False(t, envelopeWith(FormatAnthropic, `{`+toolChoiceTools+`}`).RequiresToolCall())
	// A nil envelope says nothing.
	var nilEnv *RequestEnvelope
	assert.False(t, nilEnv.RequiresToolCall())
}
