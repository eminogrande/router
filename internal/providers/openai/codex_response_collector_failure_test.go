package openai

import (
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/require"
)

// A buffered Codex turn must report the provider's own failure however the
// last event arrives: framed, at EOF, as a raw body or split across reads.
// Ported from weave-os/router#3324 (upstream "fix(openai): preserve buffered
// Codex failures across stream boundaries").
func TestCodexResponseCollector_FailureAtEOF(t *testing.T) {
	const failure = `{"status":"failed","error":{"code":"context_length_exceeded"}}`
	const frame = "event: response.failed\r\ndata: " + `{"type":"response.failed",` + "\r\ndata: " + `"response":` + failure + "}"
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"framed", frame + "\r\n\r\n", 400},
		{"eof", frame, 400},
		{"error", "data: " + `{"type":"error","code":"server_error"}`, 502},
		{"raw", failure, 400},
		{"raw_id_only", `{"id":"synthetic"}`, 0},
		{"raw_empty", "{}", 0},
		{"raw_progress", `{"id":"synthetic","status":"in_progress"}`, 0},
		{"raw_progress_framed", `{"status":"in_progress"}` + "\n\n", 0},
		{"raw_framed_after_created", "data: " + `{"type":"response.created"}` + "\n\n" + failure + "\n\n", 400},
		{"completion_then_failure", "data: " + `{"type":"response.completed","response":{"status":"completed"}}` + "\n\n" + frame, 400},
		{"truncated_framed", frame[:len(frame)-1] + "\r\n\r\n", 0},
		{"raw_after_created", "data: " + `{"type":"response.created"}` + "\n\n" + failure, 400},
		{"failure_then_completion", frame + "\r\n\r\ndata: " + `{"type":"response.completed","response":{"status":"completed"}}` + "\n\n", 400},
		{"truncated", frame[:len(frame)-1], 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for split := 0; split <= len(tc.body); split++ {
				rec := httptest.NewRecorder()
				c := newCodexResponseCollector(rec)
				_, err := c.Write([]byte(tc.body[:split]))
				require.NoError(t, err)
				_, err = c.Write([]byte(tc.body[split:]))
				require.NoError(t, err)
				err = c.finish()
				require.Empty(t, rec.Body.String())
				require.Empty(t, rec.Header())
				if tc.status == 0 {
					require.ErrorIs(t, err, translate.ErrStreamIncomplete)
					continue
				}
				var upstream *providers.UpstreamErrorResponse
				require.ErrorAs(t, err, &upstream, "split %d", split)
				require.Equal(t, tc.status, upstream.Status)
				if tc.status == 400 {
					require.Contains(t, string(upstream.Body), "context_length_exceeded")
				}
			}
		})
	}
}

// A blank line delivers the raw body during Write. Without it, finish receives the body.
func TestCodexResponseCollector_RawAfterKeepalive(t *testing.T) {
	const body = `{"status":"completed","output":[]}`
	for _, end := range []string{"", "\n", "\n\n", "\r\n\r\n"} {
		rec := httptest.NewRecorder()
		c := newCodexResponseCollector(rec)
		_, err := c.Write([]byte(": ping\n\n" + body + end))
		require.NoError(t, err)
		require.NoError(t, c.finish())
		require.JSONEq(t, body, rec.Body.String())
	}
}

// Ignore a malformed duplicate so it cannot erase an earlier valid completion.
// Without a prior completion, the same stream must remain incomplete.
func TestCodexResponseCollector_MalformedTerminalCannotReplaceValidCompletion(t *testing.T) {
	const response = `{"status":"completed","output":[]}`
	const valid = "data: " + `{"type":"response.completed","response":` + response + "}\n\n"
	for _, bad := range []string{
		`{"type":"response.completed"}`,
		`{"type":"response.completed","response":null}`,
		`{"type":"response.incomplete","response":[]}`,
		`{"type":"response.completed","response":"broken"}`,
	} {
		for _, prefix := range []string{"", valid} {
			for _, end := range []string{"", "\n\n"} {
				rec := httptest.NewRecorder()
				c := newCodexResponseCollector(rec)
				_, err := c.Write([]byte(prefix + "data: " + bad + end))
				require.NoError(t, err)
				err = c.finish()
				if prefix == "" {
					require.ErrorIs(t, err, translate.ErrStreamIncomplete, "%s", bad)
					require.Empty(t, rec.Body.String())
					require.Empty(t, rec.Header())
				} else {
					require.NoError(t, err, "%s", bad)
					require.JSONEq(t, response, rec.Body.String())
				}
			}
		}
	}
}
