package turntype_test

import (
	"strings"
	"testing"

	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectFromEnvelope_ThirdPartyHandoffSummary(t *testing.T) {
	handoff := `"system":"You are a coding agent.","messages":[` +
		`{"role":"user","content":"implement the parser"},` +
		`{"role":"assistant","content":"Done, tests pass."},` +
		`{"role":"user","content":"You are about to run out of context. Create a handoff summary of the conversation so far for the agent that will resume the task. Do not call any tools."}]`
	tests := []struct {
		name  string
		parse func([]byte) (*translate.RequestEnvelope, error)
		body  string
		want  turntype.TurnType
	}{
		{
			// A third-party agent pairs its handoff instruction with the
			// tool-suppression clause in the trailing user turn.
			name:  "handoff summary prompt is compaction",
			parse: translate.ParseAnthropic,
			body:  `{"model":"claude-sonnet-4-5",` + handoff + `}`,
			want:  turntype.Compaction,
		},
		{
			name:  "summarize-the-conversation instruction is compaction",
			parse: translate.ParseAnthropic,
			body:  `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"Please summarize the conversation so far into a handoff for the next agent. Do not call any tools."}]}`,
			want:  turntype.Compaction,
		},
		{
			// The summary phrase alone is text a human can type; only the
			// tool-suppression clause marks an agent's compaction instruction.
			name:  "summary phrase without the no-tools clause stays main_loop",
			parse: translate.ParseAnthropic,
			body:  `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"You are about to run out of context. Create a handoff summary of the conversation so far."}]}`,
			want:  turntype.MainLoop,
		},
		{
			// A tool-flow continuation keeps its tool_result classification;
			// switching models mid-batch would orphan the tool_use.
			name:  "handoff phrase beside a tool_result stays tool_result",
			parse: translate.ParseAnthropic,
			body: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":[` +
				`{"type":"tool_result","tool_use_id":"t1","content":"grep output"},` +
				`{"type":"text","text":"Create a handoff summary of the conversation so far. Do not call any tools."}]}]}`,
			want: turntype.ToolResult,
		},
		{
			name:  "handoff phrase beyond the sniff bound does not trigger",
			parse: translate.ParseAnthropic,
			body:  `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"Do not call any tools. ` + strings.Repeat("padding ", 600) + `Create a handoff summary."}]}`,
			want:  turntype.MainLoop,
		},
		{
			// Handoff detection stays gated on the Anthropic wire format, like
			// the Claude Code marker; other formats keep their own markers.
			name:  "handoff prompt in OpenAI body stays main_loop",
			parse: translate.ParseOpenAI,
			body:  `{"model":"gpt-4o","messages":[{"role":"user","content":"You are about to run out of context. Create a handoff summary of the conversation so far. Do not call any tools."}]}`,
			want:  turntype.MainLoop,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, err := tc.parse([]byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, tc.want, turntype.DetectFromEnvelope(env, env.RoutingFeatures(), ""))
		})
	}
}
