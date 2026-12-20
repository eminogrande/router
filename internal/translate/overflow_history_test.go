package translate

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOverflowHistoryOnlySummarizesEarlierDialogue(t *testing.T) {
	for _, tc := range []struct {
		format Format
		body   string
	}{
		{FormatOpenAI, `{"tools":[{"type":"function"}],"messages":[{"role":"system","content":"policy"},{"role":"developer","content":"rules"},{"role":"user","content":"goal"},{"role":"assistant","content":"past"},{"role":"user","content":"latest"},{"role":"assistant","tool_calls":[{"id":"id"}]},{"role":"tool","tool_call_id":"id","content":"result"}]}`},
		{FormatAnthropic, `{"system":"policy","tools":[{"name":"read"}],"messages":[{"role":"user","content":"goal"},{"role":"assistant","content":"past"},{"role":"user","content":"latest"},{"role":"assistant","content":[{"type":"tool_use","id":"id"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"id","content":"result"}]}]}`},
	} {
		original := &RequestEnvelope{body: []byte(tc.body), format: tc.format}
		input, apply := original.OverflowHistory()
		require.NotNil(t, input)
		require.Contains(t, string(input.body), "past")
		require.NotContains(t, string(input.body), "latest")
		input.RewriteForHandover("isolated")
		require.Nil(t, apply("  "))
		compact := apply("saved")
		require.NotNil(t, compact)
		want := `"[handover summary] saved"`
		if tc.format == FormatAnthropic {
			want = `[{"text":"[handover summary] saved","type":"text"}]`
		}
		require.JSONEq(t, strings.Replace(tc.body, `"past"`, want, 1), string(compact.body))
		require.Equal(t, tc.body, string(original.body))
	}
}

func TestOverflowHistoryDoesNotCutThroughTools(t *testing.T) {
	body := `{"messages":[{"role":"user","content":"goal"},{"role":"assistant","tool_calls":[{"id":"id"}]},{"role":"tool","tool_call_id":"id","content":"result"},{"role":"user","content":"latest"}]}`
	env, err := ParseOpenAI([]byte(body))
	require.NoError(t, err)
	input, _ := env.OverflowHistory()
	require.Nil(t, input)
	require.Equal(t, body, string(env.body))
}
