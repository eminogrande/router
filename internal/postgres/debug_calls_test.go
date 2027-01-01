package postgres

import (
	"testing"

	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/stretchr/testify/assert"
)

func TestDebugCallAttemptsDecodesValidPayload(t *testing.T) {
	raw := []byte(`[{"attempt_index":0,"model":"z-ai/glm-5.4","provider":"minimax","outcome":"failed","error_class":"upstream_5xx","failure_reason":"upstream_status","status_code":503,"latency_ms":100},{"attempt_index":1,"model":"qwen/qwen4-max","provider":"minimax","outcome":"served","error_class":"","failure_reason":"","status_code":200,"latency_ms":200}]`)
	got := debugCallAttempts(raw)
	assert.Len(t, got, 2)
	assert.Equal(t, 0, got[0].AttemptIndex)
	assert.Equal(t, "z-ai/glm-5.4", got[0].Model)
	assert.Equal(t, "minimax", got[0].Provider)
	assert.Equal(t, "failed", got[0].Outcome)
	assert.Equal(t, "upstream_5xx", got[0].ErrorClass)
	assert.Equal(t, "upstream_status", got[0].FailureReason)
	assert.Equal(t, 503, got[0].StatusCode)
	assert.EqualValues(t, 100, got[0].LatencyMs)
	assert.Equal(t, "served", got[1].Outcome)
	assert.Equal(t, 200, got[1].StatusCode)
}

func TestDebugCallAttemptsEmptyPayload(t *testing.T) {
	assert.Equal(t, []turnrecord.DebugCallAttempt{}, debugCallAttempts(nil))
	assert.Equal(t, []turnrecord.DebugCallAttempt{}, debugCallAttempts([]byte("[]")))
}

func TestDebugCallAttemptsRejectsCorruptPayload(t *testing.T) {
	assert.Equal(t, []turnrecord.DebugCallAttempt{}, debugCallAttempts([]byte("not json")))
	assert.Equal(t, []turnrecord.DebugCallAttempt{}, debugCallAttempts([]byte(`{"unexpected":"object"}`)))
}
